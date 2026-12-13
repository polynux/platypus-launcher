package clientns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"platypus/internal/jsonrpc"
)

// helloTimeout bounds the helper getting into its namespace; startTimeout
// bounds the network coming up and the client starting.
const (
	helloTimeout = 10 * time.Second
	startTimeout = networkTimeout + 10*time.Second
)

var (
	probeMu sync.Mutex
	probeOK bool
)

// Check reports whether an isolated run can start here: unshare and pasta
// on PATH, and unprivileged user namespaces allowed (a throwaway unshare
// proves it; a success is remembered for the process's life). The error is
// an *Unavailable.
func Check() error { return check(exec.LookPath, probeUserns) }

func check(lookPath func(string) (string, error), probe func(unshare string) error) error {
	unshare, err := lookPath("unshare")
	if err != nil {
		return &Unavailable{Tool: "unshare"}
	}
	if _, err := lookPath("pasta"); err != nil {
		return &Unavailable{Tool: "pasta"}
	}
	return probe(unshare)
}

func probeUserns(unshare string) error {
	probeMu.Lock()
	defer probeMu.Unlock()
	if probeOK {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, unshare, "--user", "--map-current-user", "--net", "--", "true").CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			detail = err.Error()
		}
		return &Unavailable{Detail: clip(detail, 300)}
	}
	probeOK = true
	return nil
}

// Start runs cmd isolated: cmd is unstarted and keeps its meaning (Path and
// Args are the client command, Env and Dir its environment, Stderr or
// Stdout its log). The returned Box's Cmd is the started helper, inside a
// fresh user and network namespace (`unshare --user --map-current-user
// --net`); pasta gives that namespace outbound network with no inbound
// forwards and only DNS to the host's loopback. Start returns once the
// client runs inside, or an error with nothing left running.
func Start(cmd *exec.Cmd, o Options) (*Box, error) {
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	helper := o.helper
	if helper == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("isolation helper: %w", err)
		}
		helper = exe
	}
	logw := cmd.Stderr
	if logw == nil {
		logw = cmd.Stdout
	}
	// The helper compares its namespaces with ours before any teardown.
	coreNet, _ := os.Readlink("/proc/self/ns/net")
	coreUser, _ := os.Readlink("/proc/self/ns/user")
	argv := []string{helper, HelperArg, coreNet, coreUser}
	var pastaPath string
	if !o.noNamespace {
		unshare, err := exec.LookPath("unshare")
		if err != nil {
			return nil, &Unavailable{Tool: "unshare"}
		}
		if pastaPath, err = exec.LookPath("pasta"); err != nil {
			return nil, &Unavailable{Tool: "pasta"}
		}
		argv = append([]string{unshare, "--user", "--map-current-user", "--net", "--"}, argv...)
	}
	// Plain pipes rather than StdinPipe/StdoutPipe: Wait must not close
	// our ends under the reader, and the client never sees them.
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, err
	}
	h := exec.Command(argv[0], argv[1:]...)
	h.Env, h.Dir = cmd.Env, cmd.Dir
	h.Stdin, h.Stdout, h.Stderr = inR, outW, logw
	// Own process group (a stop reaches the client too); SIGTERM when the
	// core dies, which the helper turns into a namespace teardown (so does
	// its stdin closing).
	h.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	b := &Box{Cmd: h, o: o, in: inW, out: outR, closed: make(chan struct{})}
	hello := make(chan struct{})
	var helloOnce sync.Once
	notify := func(method string, params json.RawMessage) {
		switch method {
		case "hello":
			helloOnce.Do(func() { close(hello) })
		case "attached":
			if o.OnAttached != nil {
				o.OnAttached()
			}
		case "event":
			var p struct {
				Data string `json:"data"`
			}
			if json.Unmarshal(params, &p) == nil && o.OnEvent != nil {
				o.OnEvent(p.Data)
			}
		}
	}
	err = h.Start()
	inR.Close()
	outW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		return nil, fmt.Errorf("isolation helper: %w", err)
	}
	b.conn = jsonrpc.NewConn(outR, inW, notify)
	select {
	case <-hello:
	case <-b.conn.Done():
		b.abort()
		return nil, errors.New("the isolated client's helper exited before starting (see the client log)")
	case <-time.After(helloTimeout):
		b.abort()
		return nil, errors.New("the isolated client's helper didn't start")
	}
	if !o.noNamespace {
		// The helper is inside its namespaces now: join pasta to them by
		// path, so pasta also quits when the namespace is gone.
		pid := h.Process.Pid
		p := exec.Command(pastaPath, "-f", "-q", "--config-net",
			"-t", "none", "-u", "none", "-T", "53", "-U", "53", "--no-map-gw",
			"--userns", fmt.Sprintf("/proc/%d/ns/user", pid), "--netns", fmt.Sprintf("/proc/%d/ns/net", pid))
		p.Stdout, p.Stderr = logw, logw
		p.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
		if err := p.Start(); err != nil {
			b.abort()
			return nil, fmt.Errorf("pasta: %w", err)
		}
		b.pasta, b.pastaW = p, make(chan struct{})
		go func() {
			_ = p.Wait()
			close(b.pastaW)
		}()
	}
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	var res struct {
		Pid int `json:"pid"`
	}
	if err := b.conn.Call(ctx, "start", startParams{Path: cmd.Path, Args: cmd.Args, Bridge: o.Bridge, NoNetworkWait: o.noNamespace}, &res); err != nil {
		b.abort()
		return nil, fmt.Errorf("isolated client: %w", err)
	}
	b.pid = res.Pid
	go b.watch()
	return b, nil
}

// watch ends the run once the helper's pipe closes (the helper exited
// after taking the namespace down).
func (b *Box) watch() {
	<-b.conn.Done()
	b.stopPasta()
	_ = b.in.Close()
	_ = b.out.Close()
	if b.o.OnClosed != nil {
		b.o.OnClosed()
	}
	close(b.closed)
}

// abort undoes a Start that failed half-way: the helper (and anything it
// started) and pasta stop, and the helper is reaped.
func (b *Box) abort() {
	pid := b.Cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	waited := make(chan struct{})
	go func() {
		_ = b.Cmd.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-waited
	}
	b.conn.Close()
	b.stopPasta()
	_ = b.in.Close()
	_ = b.out.Close()
}

// stopPasta stops pasta if it still runs (it normally quits with the
// namespace) and waits for it.
func (b *Box) stopPasta() {
	if b.pasta == nil {
		return
	}
	select {
	case <-b.pastaW:
		return
	default:
	}
	_ = b.pasta.Process.Signal(syscall.SIGTERM)
	select {
	case <-b.pastaW:
	case <-time.After(2 * time.Second):
		_ = b.pasta.Process.Kill()
		<-b.pastaW
	}
}
