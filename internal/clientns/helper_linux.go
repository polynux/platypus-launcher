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
// up before the client starts.
const networkTimeout = 10 * time.Second

// HelperMain runs the namespace helper: the first process inside the
// private user and network namespace (cmd/platypus-core dispatches to it on
// HelperArg). It speaks JSON-RPC with the core over its stdin and stdout,
// starts the client inside the namespace with its stderr as the client's
// output (the core's session log), attaches to the client's DevTools from
// inside, and takes everything in the namespace down when the client exits,
// on SIGTERM, or when the core goes away (its stdin closes). args are the
// core's own network and user namespace ids (/proc/self/ns/net and user,
// as the core read them): the teardown only runs when the helper's
// namespaces differ from both. It returns the client's exit code.
func HelperMain(args []string) int {
	h := &helper{
		out:  os.Stdout,
		logf: func(format string, args ...any) { fmt.Fprintf(os.Stderr, "isolation: "+format+"\n", args...) },
		ns:   readPrivateNS(args),
	}
	if !h.ns.ok {
		h.logf("not in a private namespace: the teardown leaves other processes alone")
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
	ns   privateNS

	writeMu sync.Mutex
	ctx     context.Context

	mu      sync.Mutex
	started bool
	driver  *driver
	ready   chan struct{} // closed and replaced whenever the driver changes
	exit    chan int      // the client's exit code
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
	code := 0
	select {
	case code = <-h.exit:
	case s := <-sig:
		h.logf("stopping on %v", s)
		code = 128 + int(s.(syscall.Signal))
	case <-eof:
		h.logf("the core went away; stopping")
		code = 1
	}
	cancel()
	h.mu.Lock()
	d := h.driver
	h.mu.Unlock()
	if d != nil {
		d.Close()
	}
	killNamespace(h.ns)
	return code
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
	h.mu.Unlock()
	if again {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: "the client already started"}, false
	}
	if !p.NoNetworkWait {
		if err := waitNetwork(h.ctx, networkTimeout); err != nil {
			return nil, err, true
		}
		h.logf("private network ready")
	}
	cmd := exec.Command(p.Path)
	cmd.Args = p.Args
	if len(cmd.Args) == 0 {
		cmd.Args = []string{p.Path}
	}
	// The client gets the helper's env and working dir, its stderr for
	// both streams (never the core's protocol pipe), and dies with the
	// helper even when the helper is killed outright.
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("client: %w", err), true
	}
	h.logf("client started in a private network namespace (pid %d)", cmd.Process.Pid)
	go func() {
		err := cmd.Wait()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
			if code < 0 {
				code = 1
			}
		}
		h.logf("client exited (%d); stopping the namespace", code)
		h.exit <- code
	}()
	if p.Bridge != nil {
		go h.attach(*p.Bridge)
	}
	return map[string]any{"pid": cmd.Process.Pid}, nil, false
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

// privateNS is the namespace pair the helper may clear on teardown. ok is
// true only when both its network and its user namespace differ from the
// core's: a helper that shares either with the core (run without unshare)
// is on the host, and its teardown must touch nothing but its own client.
// The core passes its ids in: from inside a child user namespace the
// kernel won't let the helper read them itself.
type privateNS struct {
	net, user string
	ok        bool
}

// readPrivateNS reads the helper's own namespaces and compares them with
// the core's ids from args. Anything missing or unreadable counts as
// shared.
func readPrivateNS(args []string) privateNS {
	var coreNet, coreUser string
	if len(args) >= 2 {
		coreNet, coreUser = args[0], args[1]
	}
	net, _ := os.Readlink("/proc/self/ns/net")
	user, _ := os.Readlink("/proc/self/ns/user")
	return decidePrivate(net, user, coreNet, coreUser)
}

func decidePrivate(net, user, coreNet, coreUser string) privateNS {
	ok := net != "" && user != "" && coreNet != "" && coreUser != "" &&
		net != coreNet && user != coreUser
	return privateNS{net: net, user: user, ok: ok}
}

// namespaceMembers lists the other processes in both of ns's namespaces.
func namespaceMembers(ns privateNS) []int {
	if !ns.ok {
		return nil
	}
	me := os.Getpid()
	var out []int
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == me {
			continue
		}
		if n, err := os.Readlink("/proc/" + e.Name() + "/ns/net"); err != nil || n != ns.net {
			continue
		}
		if u, err := os.Readlink("/proc/" + e.Name() + "/ns/user"); err != nil || u != ns.user {
			continue
		}
		out = append(out, pid)
	}
	return out
}

// killNamespace stops every other process in the helper's private network
// and user namespaces: what the client left behind (wineserver, its browser
// processes, a game). Once they are gone the namespace goes with the
// helper, and pasta (watching the namespace) quits. Outside a private
// namespace it does nothing at all.
func killNamespace(ns privateNS) {
	if !ns.ok {
		return
	}
	sweep := func(sig syscall.Signal) int {
		pids := namespaceMembers(ns)
		for _, pid := range pids {
			_ = syscall.Kill(pid, sig)
		}
		return len(pids)
	}
	if sweep(syscall.SIGTERM) == 0 {
		return
	}
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		if sweep(0) == 0 {
			return
		}
	}
	for i := 0; i < 40 && sweep(syscall.SIGKILL) > 0; i++ {
		time.Sleep(25 * time.Millisecond)
	}
}
