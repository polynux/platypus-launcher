package clientns

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"platypus/internal/jsonrpc"
)

// networkTimeout bounds waiting for pasta to bring the namespace's network
// up before the client starts. stopGrace bounds the helper's exit on a
// stop: what the client left (Wine's server saving the prefix, asked to by
// Options.Stop) gets that long to finish before the kernel kills it. leftoverGrace is
// that bound when the client exited by itself: it may have handed over to
// its updater, which must not be killed in the middle of a copy.
const (
	networkTimeout = 10 * time.Second
	stopGrace      = 5 * time.Second
	leftoverGrace  = 5 * time.Minute
)

// HelperMain runs the namespace helper: PID 1 of the private user, network
// and PID namespaces (cmd/platypus-core dispatches to it on HelperArg). It
// speaks JSON-RPC with the core over its stdin and stdout, starts the
// client inside with its stderr as the client's output (the core's session
// log), attaches to the client's DevTools from inside, and exits when the
// client and what it left behind are gone, on SIGTERM, or when the core
// goes away (its stdin closes). When it exits, the kernel kills every
// process left in the namespace. It never signals a process it didn't
// start: on a stop it sends SIGTERM to the client's own process group and
// runs the core's stop command, if any, then waits at most stopGrace for the
// namespace to empty; once the client
// exited by itself it waits up to leftoverGrace, or for a stop. It returns
// the client's exit code.
// With resolvConfArg it first mounts the run's resolv.conf (see
// mountResolvConf).
func HelperMain(args []string) int {
	h := &helper{
		out:  os.Stdout,
		logf: func(format string, args ...any) { fmt.Fprintf(os.Stderr, "isolation: "+format+"\n", args...) },
	}
	if len(args) == 2 && args[0] == resolvConfArg {
		h.logf("the client's DNS: %v", mountResolvConf(args[1], h.logf))
		return 1
	}
	return h.run(os.Stdin)
}

type rpcMsg struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  any              `json:"result,omitempty"`
	Error   *jsonrpc.Error   `json:"error,omitempty"`
}

type helper struct {
	out  io.Writer
	logf func(format string, args ...any)

	writeMu sync.Mutex
	ctx     context.Context

	mu      sync.Mutex
	started bool
	client  int           // the client's pid until the helper reaps it, then 0
	empty   chan struct{} // closed once the helper has no child left; nil before the client starts
	driver  *driver
	ready   chan struct{} // closed and replaced whenever the driver changes
	exit    chan int      // the client's exit code
	stop    []string      // Options.Stop

	leftovers time.Duration // leftoverGrace, unless the start says otherwise (tests)
}

func (h *helper) run(in io.Reader) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.ctx = ctx
	h.ready = make(chan struct{})
	h.exit = make(chan int, 1)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	eof := make(chan struct{})
	go func() {
		h.serve(in)
		close(eof)
	}()
	h.notify("hello", nil)
	code, stopped := 0, true
	select {
	case code = <-h.exit:
		stopped = false
	case s := <-sig:
		h.logf("stopping on %v", s)
		code = 128 + int(s.(syscall.Signal))
		h.stopClient()
	case <-eof:
		h.logf("the core went away; stopping")
		code = 1
		h.stopClient()
	}
	cancel()
	h.mu.Lock()
	d, empty, leftovers := h.driver, h.empty, h.leftovers
	h.mu.Unlock()
	if empty != nil && !stopped {
		h.notify("exited", nil)
	}
	if d != nil {
		d.Close()
	}
	if empty != nil && !stopped {
		select {
		case <-empty:
		case s := <-sig:
			h.logf("stopping on %v", s)
			h.stopRest()
		case <-eof:
			h.logf("the core went away; stopping")
			h.stopRest()
		case <-time.After(leftovers):
			h.logf("what the client left still runs after %v", leftovers)
			h.stopRest()
		}
	}
	if empty != nil {
		select {
		case <-empty:
		case <-time.After(stopGrace):
			h.logf("the namespace didn't empty in %v; the kernel stops the rest", stopGrace)
		}
	}
	return code
}

// stopClient sends SIGTERM to the client's process group while the client
// runs, then stops what it leaves. The client leads its own session (see start), so the group holds
// the client and what it started in it, all inside the namespace: no
// process outside can join it. h.mu orders this with the reaper, so the
// pid is never signaled once reaped.
func (h *helper) stopClient() {
	h.mu.Lock()
	if h.client != 0 {
		_ = syscall.Kill(-h.client, syscall.SIGTERM)
	}
	h.mu.Unlock()
	h.stopRest()
}

// stopRest runs the core's stop command for what the client left. It ends
// with the namespace like everything in it; the reaper collects it.
func (h *helper) stopRest() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.stop) == 0 || h.empty == nil {
		return
	}
	select {
	case <-h.empty:
		return // nothing is left
	default:
	}
	cmd := exec.Command(h.stop[0], h.stop[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		h.logf("the stop command didn't start: %v", err)
	}
}

// reap waits for the helper's children: the client, and every process
// orphaned in the namespace (the kernel makes PID 1 their parent). It
// sends the client's exit code on h.exit and closes h.empty once no child
// is left, which means nothing else runs in the namespace.
func (h *helper) reap(chld <-chan os.Signal) {
	for {
		code, client, none := h.reapExited()
		if client {
			h.logf("client exited (%d)", code)
			h.exit <- code
		}
		if none {
			close(h.empty)
			return
		}
		<-chld
	}
}

// reapExited reaps every child that exited, under h.mu (see stopClient).
// client says the client was one of them, with its exit code; none says
// no child is left.
func (h *helper) reapExited() (code int, client, none bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return code, client, true // ECHILD
		}
		if pid == 0 {
			return code, client, false
		}
		if pid == h.client {
			h.client, client, code = 0, true, 1
			if ws.Exited() {
				code = ws.ExitStatus()
			}
		}
	}
}

// serve reads the core's requests until stdin closes. start runs inline
// (nothing else makes sense before it); calls run concurrently.
func (h *helper) serve(in io.Reader) {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), jsonrpc.MaxMessage)
	for sc.Scan() {
		var m rpcMsg
		if json.Unmarshal(sc.Bytes(), &m) != nil || m.ID == nil || m.Method == "" {
			continue
		}
		switch m.Method {
		case "start":
			res, err, fatal := h.start(m.Params)
			h.reply(m.ID, res, err)
			if fatal {
				// Answered first: the core reads why before the helper exits.
				h.exit <- 1
			}
		case "call", "swap":
			go func(m rpcMsg) {
				res, err := h.bridgeCall(m.Method, m.Params)
				h.reply(m.ID, res, err)
			}(m)
		default:
			h.reply(m.ID, nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "unknown method " + m.Method})
		}
	}
}

// start waits for the namespace's network, then starts the client. fatal
// says the helper has nothing left to do (no client will run).
func (h *helper) start(raw json.RawMessage) (_ any, _ error, fatal bool) {
	var p startParams
	if err := json.Unmarshal(raw, &p); err != nil || p.Path == "" {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "start needs a command"}, true
	}
	h.mu.Lock()
	again := h.started
	h.started = true
	h.stop = p.Stop
	h.leftovers = leftoverGrace
	if p.LeftoverMs > 0 {
		h.leftovers = time.Duration(p.LeftoverMs) * time.Millisecond
	}
	h.mu.Unlock()
	if again {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: "the client already started"}, false
	}
	if !p.NoNetworkWait {
		if err := waitNetwork(h.ctx, networkTimeout); err != nil {
			return nil, err, true
		}
		h.logf("private network ready")
		go h.watchDNS()
	}
	cmd := exec.Command(p.Path)
	cmd.Args = p.Args
	if len(cmd.Args) == 0 {
		cmd.Args = []string{p.Path}
	}
	// The client gets the helper's env and working dir, its stderr for
	// both streams (never the core's protocol pipe), its own session (so
	// its process group is its own, see stopClient), and dies with the
	// helper even when the helper is killed outright. The reaper, not
	// cmd.Wait, collects it.
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGKILL}
	chld := make(chan os.Signal, 1)
	signal.Notify(chld, syscall.SIGCHLD)
	h.mu.Lock()
	err := cmd.Start()
	if err == nil {
		h.client, h.empty = cmd.Process.Pid, make(chan struct{})
	}
	h.mu.Unlock()
	if err != nil {
		signal.Stop(chld)
		return nil, fmt.Errorf("client: %w", err), true
	}
	h.logf("client started in a private namespace (pid %d inside)", cmd.Process.Pid)
	go h.reap(chld)
	if p.Bridge != nil {
		go h.attach(*p.Bridge)
	}
	return map[string]any{}, nil, false
}

// attach keeps a DevTools link to the client while it runs: when the link
// drops (the client restarted its browser), it dials again.
func (h *helper) attach(b Bridge) {
	for h.ctx.Err() == nil {
		d, err := dialDriver(h.ctx, b,
			func(data string) { h.notify("event", map[string]any{"data": data}) },
			func() {
				h.logf("bridge: attached to DevTools on port %d", b.Port)
				h.notify("attached", nil)
			},
			h.logf)
		if err != nil {
			if h.ctx.Err() == nil {
				h.logf("bridge: %v", err)
			}
		} else {
			h.setDriver(d)
			select {
			case <-d.done:
			case <-h.ctx.Done():
			}
			h.setDriver(nil)
		}
		select {
		case <-h.ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (h *helper) setDriver(d *driver) {
	h.mu.Lock()
	h.driver = d
	close(h.ready)
	h.ready = make(chan struct{})
	h.mu.Unlock()
}

// waitDriver waits for a live DevTools link, or ctx.
func (h *helper) waitDriver(ctx context.Context) (*driver, error) {
	for {
		h.mu.Lock()
		d, ready := h.driver, h.ready
		h.mu.Unlock()
		if d != nil {
			return d, nil
		}
		select {
		case <-ready:
		case <-ctx.Done():
			return nil, errors.New("the client's DevTools aren't attached")
		}
	}
}

func (h *helper) bridgeCall(method string, raw json.RawMessage) (any, error) {
	var p callParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid params"}
	}
	timeout := time.Duration(p.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(h.ctx, timeout)
	defer cancel()
	d, err := h.waitDriver(ctx)
	if err != nil {
		return nil, unavailable(err)
	}
	if method == "swap" {
		if err := d.Swap(ctx); err != nil {
			return nil, unavailable(err)
		}
		return map[string]any{}, nil
	}
	v, err := d.Call(ctx, p.Function, p.Args)
	if err != nil {
		var pe *PageError
		if errors.As(err, &pe) {
			return nil, &jsonrpc.Error{Code: -32000, Message: pe.Message}
		}
		h.logf("bridge: call %s failed", p.Function)
		return nil, unavailable(err)
	}
	return map[string]any{"value": v}, nil
}

// unavailable is a bridge failure the plugin may retry: -32002.
func unavailable(err error) error {
	return &jsonrpc.Error{Code: -32002, Message: err.Error()}
}

func (h *helper) reply(id *json.RawMessage, result any, err error) {
	m := rpcMsg{JSONRPC: "2.0", ID: id}
	if err != nil {
		var re *jsonrpc.Error
		if !errors.As(err, &re) {
			re = &jsonrpc.Error{Code: -32000, Message: err.Error()}
		}
		m.Error = re
	} else {
		if result == nil {
			result = map[string]any{}
		}
		m.Result = result
	}
	h.write(m)
}

func (h *helper) notify(method string, params any) {
	m := rpcMsg{JSONRPC: "2.0", Method: method}
	if params != nil {
		p, _ := json.Marshal(params)
		m.Params = p
	}
	h.write(m)
}

func (h *helper) write(m rpcMsg) {
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	_, _ = h.out.Write(append(data, '\n'))
}

// waitNetwork waits until pasta gave the namespace a default route.
func waitNetwork(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for !hasDefaultRoute() {
		select {
		case <-ctx.Done():
			return errors.New("the client's private network didn't come up")
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

// hasDefaultRoute reads this network namespace's routing tables.
func hasDefaultRoute() bool {
	if raw, err := os.ReadFile("/proc/net/route"); err == nil {
		for _, line := range strings.Split(string(raw), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) >= 4 && f[1] == "00000000" {
				if flags, err := strconv.ParseUint(f[3], 16, 32); err == nil && flags&1 != 0 {
					return true
				}
			}
		}
	}
	if raw, err := os.ReadFile("/proc/net/ipv6_route"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.Fields(line)
			if len(f) >= 10 && f[0] == strings.Repeat("0", 32) && f[1] == "00" && f[9] != "lo" {
				return true
			}
		}
	}
	return false
}
