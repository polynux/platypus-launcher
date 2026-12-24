package clientns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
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

// unshareFlags make the namespaces a run lives in: a user namespace with
// the current uid mapped to itself, a network namespace for pasta, and a
// PID namespace whose PID 1 is the helper (forked by unshare, which waits
// for it, passes its exit code on and ignores SIGTERM meanwhile). When the
// helper exits, the kernel kills everything left in the namespace; when
// unshare dies (the core died: PDEATHSIG), the helper gets SIGTERM. The
// mount namespace only carries a /proc of the PID namespace: Wine's server
// opens /proc/<pid> with the pids its processes report, which must be the
// namespace's own. Mounts made on the host later still show up inside.
var unshareFlags = []string{"--user", "--map-current-user", "--net",
	"--pid", "--fork", "--kill-child=SIGTERM", "--mount-proc", "--propagation", "slave"}

// Check reports whether an isolated run can start here: unshare and pasta
// on PATH, and unprivileged user namespaces allowed (a throwaway unshare
// with the run's flags proves it; a success is remembered for the
// process's life). Ubuntu 23.10 and later block them by default through
// AppArmor (kernel.apparmor_restrict_unprivileged_userns). The error is an
// *Unavailable.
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
	out, err := exec.CommandContext(ctx, unshare, append(slices.Clone(unshareFlags), "--", "true")...).CombinedOutput()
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
// Stdout its log). The returned Box's Cmd is the started unshare, whose
// child, the helper, is PID 1 of fresh user, network, PID and mount
// namespaces (see unshareFlags); pasta gives the network namespace
// outbound network with no inbound forwards and only DNS to the host's
// loopback (see dnsForward). Start returns once the client runs inside, or
// an error with nothing left running.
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
	argv := []string{helper, HelperArg}
	var pastaPath string
	pastaArgs := []string{"-f", "-q", "--config-net", "-t", "none", "-u", "none", "-T", "53", "-U", "53", "--no-map-gw"}
	if !o.noNamespace {
		unshare, err := exec.LookPath("unshare")
		if err != nil {
			return nil, &Unavailable{Tool: "unshare"}
		}
		if pastaPath, err = exec.LookPath("pasta"); err != nil {
			return nil, &Unavailable{Tool: "pasta"}
		}
		flags := slices.Clone(unshareFlags)
		resolvConf, err := writeStubResolvConf()
		if err != nil {
			return nil, fmt.Errorf("isolated client's DNS: %w", err)
		}
		if resolvConf != "" {
			// In place by the time Start returns: a mount keeps the file.
			defer os.Remove(resolvConf)
			flags = append(flags, "--keep-caps")
			argv = append(argv, resolvConfArg, resolvConf)
			pastaArgs = append(pastaArgs, "--dns-forward", dnsForward)
		}
		argv = append(append(append([]string{unshare}, flags...), "--"), argv...)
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
	// Own process group (a stop's SIGTERM reaches the helper, which stops
	// the client); SIGKILL to unshare when the core dies, which hands the
	// helper SIGTERM (unshare ignores SIGTERM itself). The helper's stdin
	// closing stops the run too.
	h.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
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
		case "exited":
			if o.OnExited != nil {
				o.OnExited()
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
		// unshare made the namespaces before it forked the helper: join
		// pasta to them through unshare's own links, so pasta quits once
		// unshare (which outlives the helper) is gone.
		pid := h.Process.Pid
		p := exec.Command(pastaPath, append(pastaArgs,
			"--userns", fmt.Sprintf("/proc/%d/ns/user", pid), "--netns", fmt.Sprintf("/proc/%d/ns/net", pid))...)
		p.Stdout, p.Stderr = logw, logw
		p.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
		if err := p.Start(); err != nil {
			b.abort()
			return nil, fmt.Errorf("pasta: %w", err)
		}
		b.pasta, b.pastaW = p, make(chan struct{})
		go func() {
			err := p.Wait()
			close(b.pastaW)
			// It normally quits with the namespace.
			select {
			case <-b.conn.Done():
			case <-time.After(2 * time.Second):
				if logw != nil {
					fmt.Fprintf(logw, "isolation: pasta ended during the run (%v): the client has no network any more\n", err)
				}
			}
		}()
	}
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	if err := b.conn.Call(ctx, "start", startParams{Path: cmd.Path, Args: cmd.Args, Bridge: o.Bridge, Stop: o.Stop,
		NoNetworkWait: o.noNamespace, LeftoverMs: o.leftovers.Milliseconds()}, nil); err != nil {
		b.abort()
		return nil, fmt.Errorf("isolated client: %w", err)
	}
	go b.watch()
	return b, nil
}

// watch ends the run once the helper's pipe closes (the helper exited, and
// the kernel took the rest of the namespace down).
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

// abort undoes a Start that failed half-way: the helper stops (and the
// namespace with it), pasta stops, and unshare is reaped.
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
