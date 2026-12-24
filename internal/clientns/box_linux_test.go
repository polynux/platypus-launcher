package clientns

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"platypus/internal/jsonrpc"
	"platypus/internal/testenv"
)

const (
	fakeClientArg = "__fake-cdp-client"
	fakeCoreArg   = "__fake-core"
	// secret marks payloads: it must never reach a log.
	secret = "SECRET-TICKET-0123"
)

func init() {
	subcommands[fakeClientArg] = fakeClientMain
	subcommands[fakeCoreArg] = fakeCoreMain
}

// fakeClientMain is a client with DevTools on 127.0.0.1:<port>: one page
// under the target. Page functions: "echo" returns its args, "emit" sends
// n page events first, "exitNow" exits mid-call with code 3, "pids"
// returns its pid and what /proc/self names (Wine's server relies on the
// two agreeing), "dns" asks the run's resolver. With a third argument "orphan" it first leaves a detached
// process behind (its own session, no parent-death signal), like
// wineserver: only the namespace's end can stop it. Any other third
// argument is a shell script to leave behind the same way.
func fakeClientMain(args []string) int {
	port, _ := strconv.Atoi(args[0])
	if len(args) > 2 {
		o := exec.Command("sleep", "600")
		if args[2] != "orphan" {
			o = exec.Command("sh", "-c", args[2])
		}
		o.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := o.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "fake client:", err)
			return 2
		}
		_ = o.Process.Release()
	}
	f, err := newFakeCDP(port, args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake client:", err)
		return 2
	}
	f.onCall = func(t *fakeTarget, fn string, a []json.RawMessage) (any, string, bool) {
		switch fn {
		case "exitNow":
			os.Exit(3)
		case "pids":
			self, _ := os.Readlink("/proc/self")
			return map[string]any{"pid": strconv.Itoa(os.Getpid()), "procSelf": self}, "", false
		case "dns":
			return askDNS(), "", false
		case "emit":
			n, _ := strconv.Atoi(string(a[0]))
			for i := 1; i <= n; i++ {
				f.binding(t, Binding, fmt.Sprintf(`{"n":%d,"ticket":%q}`, i, secret))
			}
			return n, "", false
		}
		return map[string]any{"fn": fn, "args": a}, "", false
	}
	select {}
}

// fakeCoreMain starts an isolated fake client like the core would, prints
// the pids involved (as the core sees them) as one JSON line, then waits to
// be killed.
func fakeCoreMain(args []string) int {
	port, _ := strconv.Atoi(args[0])
	cmd := exec.Command(os.Args[0], fakeClientArg, args[0], testShell, "orphan")
	cmd.Stderr = os.Stderr
	attached := make(chan struct{})
	var once sync.Once
	b, err := Start(cmd, Options{
		Bridge:     &Bridge{Port: port, Target: testTarget},
		OnAttached: func() { once.Do(func() { close(attached) }) },
		helper:     os.Args[0],
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake core:", err)
		return 2
	}
	<-attached
	ns, _ := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", b.Cmd.Process.Pid))
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"helper": b.Cmd.Process.Pid, "pasta": b.pasta.Process.Pid, "netns": ns,
	})
	select {}
}

// syncBuffer is a log the helper and the test write concurrently.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// exitedMidCall says err is how a call ends when the client exits under
// it: the helper's retryable answer (its DevTools link dropped first) or
// the closed pipe (the helper itself was gone first).
func exitedMidCall(err error) bool {
	var re *jsonrpc.Error
	return errors.Is(err, jsonrpc.ErrClosed) || (errors.As(err, &re) && re.Code == -32002)
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// boxRun is an isolated fake client and what its run relayed.
type boxRun struct {
	b        *Box
	log      *syncBuffer
	mu       sync.Mutex
	events   []string
	attached chan struct{}
	exited   chan struct{} // the client exited by itself
	closed   chan struct{}
	waited   chan error
}

func startFakeClient(t *testing.T, port int, page *Page, noNamespace bool) *boxRun {
	t.Helper()
	return startFakeClientLeaving(t, port, page, noNamespace, "orphan", 0)
}

// startFakeClientLeaving is startFakeClient with what the client leaves
// behind in its namespace, the leftover bound (0: the default) and the
// stop command, if any.
func startFakeClientLeaving(t *testing.T, port int, page *Page, noNamespace bool, leaves string, leftovers time.Duration, stop ...string) *boxRun {
	t.Helper()
	r := &boxRun{log: &syncBuffer{}, attached: make(chan struct{}), exited: make(chan struct{}), closed: make(chan struct{}), waited: make(chan error, 1)}
	cmd := exec.Command(os.Args[0], fakeClientArg, strconv.Itoa(port), testShell)
	if !noNamespace {
		// Outside a namespace nothing would stop the orphan.
		cmd.Args = append(cmd.Args, leaves)
	}
	cmd.Stdout, cmd.Stderr = r.log, r.log
	var once sync.Once
	b, err := Start(cmd, Options{
		Bridge: &Bridge{Port: port, Target: testTarget, Observer: "window.__seen = 1;", Page: page},
		OnEvent: func(data string) {
			r.mu.Lock()
			r.events = append(r.events, data)
			r.mu.Unlock()
		},
		OnAttached:  func() { once.Do(func() { close(r.attached) }) },
		OnExited:    func() { close(r.exited) },
		OnClosed:    func() { close(r.closed) },
		Stop:        stop,
		helper:      os.Args[0],
		noNamespace: noNamespace,
		leftovers:   leftovers,
	})
	if err != nil {
		t.Fatalf("start: %v\nlog:\n%s", err, r.log)
	}
	r.b = b
	go func() { r.waited <- b.Cmd.Wait() }()
	t.Cleanup(func() {
		select {
		case <-r.closed:
		default:
			_ = syscall.Kill(-b.Cmd.Process.Pid, syscall.SIGTERM)
			<-r.closed
		}
	})
	select {
	case <-r.attached:
	case <-time.After(10 * time.Second):
		t.Fatalf("never attached\nlog:\n%s", r.log)
	}
	return r
}

func TestBoxRelaysThroughTheHelper(t *testing.T) {
	page := &Page{URL: testPage, HTML: "<p>" + secret + "</p>"}
	r := startFakeClient(t, freePort(t), page, true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Events the page sent while answering arrive before the answer, in
	// order.
	v, err := r.b.Call(ctx, "emit", []json.RawMessage{json.RawMessage("3")}, 5*time.Second)
	if err != nil || string(v) != "3" {
		t.Fatalf("emit: %s, %v", v, err)
	}
	r.mu.Lock()
	events := slices.Clone(r.events)
	r.mu.Unlock()
	if len(events) != 3 || !strings.Contains(events[0], `"n":1`) || !strings.Contains(events[2], `"n":3`) {
		t.Fatalf("events %v", events)
	}
	arg, _ := json.Marshal(map[string]string{"ticket": secret})
	if v, err := r.b.Call(ctx, "echo", []json.RawMessage{arg}, 5*time.Second); err != nil || !strings.Contains(string(v), secret) {
		t.Fatalf("echo: %s, %v", v, err)
	}
	if err := r.b.Swap(ctx, 5*time.Second); err != nil {
		t.Fatalf("swap: %v", err)
	}

	// The client exits during a call: the call fails, then the run closes
	// and the helper exits with the client's code.
	if _, err := r.b.Call(ctx, "exitNow", nil, 5*time.Second); !exitedMidCall(err) {
		t.Fatalf("exit mid-call: %v", err)
	}
	select {
	case <-r.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the run never closed")
	}
	var ee *exec.ExitError
	if err := <-r.waited; !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Fatalf("helper exit: %v", err)
	}
	if _, err := r.b.Call(ctx, "echo", nil, time.Second); !errors.Is(err, jsonrpc.ErrClosed) {
		t.Fatalf("call after close: %v", err)
	}
	// Payloads (tickets) never reach the client log.
	if log := r.log.String(); strings.Contains(log, secret) {
		t.Fatalf("a payload reached the log:\n%s", log)
	}
}

func TestBoxCallTimesOutBeforeAttach(t *testing.T) {
	// Nothing serves DevTools on this port: the run starts, the call waits
	// for an attach that never comes and fails retryable.
	log := &syncBuffer{}
	cmd := exec.Command("sleep", "30")
	cmd.Stderr = log
	b, err := Start(cmd, Options{Bridge: &Bridge{Port: freePort(t), Target: testTarget}, helper: os.Args[0], noNamespace: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-b.Cmd.Process.Pid, syscall.SIGTERM)
		_ = b.Cmd.Wait()
		<-b.Done()
	})
	_, err = b.Call(context.Background(), "pbSend", nil, 300*time.Millisecond)
	var re *jsonrpc.Error
	if !errors.As(err, &re) || re.Code != -32002 {
		t.Fatalf("want -32002, got %v", err)
	}
}

func TestCheckNamesTheMissingTool(t *testing.T) {
	look := func(missing string) func(string) (string, error) {
		return func(name string) (string, error) {
			if name == missing {
				return "", exec.ErrNotFound
			}
			return "/usr/bin/" + name, nil
		}
	}
	probe := func(string) error { return nil }
	for _, tool := range []string{"unshare", "pasta"} {
		var u *Unavailable
		if err := check(look(tool), probe); !errors.As(err, &u) || u.Tool != tool {
			t.Fatalf("missing %s: %v", tool, err)
		}
	}
	blocked := func(string) error { return &Unavailable{Detail: "write failed /proc/self/uid_map"} }
	var u *Unavailable
	if err := check(look(""), blocked); !errors.As(err, &u) || u.Tool != "" {
		t.Fatalf("blocked user namespaces: %v", err)
	}
	if err := check(look(""), probe); err != nil {
		t.Fatal(err)
	}
}

// requireIsolation skips where the real namespace can't be made.
func requireIsolation(t *testing.T) {
	t.Helper()
	testenv.RequireSlow(t)
	if err := Check(); err != nil {
		t.Skipf("isolated runs aren't possible here: %v", err)
	}
	if !hasDefaultRoute() {
		t.Skip("pasta needs a default route to copy (docs/testing.md has the sandbox)")
	}
}

// netnsMembers lists the live processes in the network namespace ns.
func netnsMembers(ns string) []int {
	var out []int
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if got, err := os.Readlink("/proc/" + e.Name() + "/ns/net"); err == nil && got == ns {
			out = append(out, pid)
		}
	}
	return out
}

// alive says whether pid is a live (non-zombie) process.
func alive(pid int) bool {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	s := string(raw)
	i := strings.LastIndexByte(s, ')')
	return i < 0 || i+2 >= len(s) || s[i+2] != 'Z'
}

// childOf is pid's only child, as /proc/<pid>/task/<pid>/children lists it
// (0 if it has none).
func childOf(t *testing.T, pid int) int {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", pid, pid))
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(raw))
	if len(f) != 1 {
		t.Fatalf("pid %d has children %v, want one", pid, f)
	}
	child, _ := strconv.Atoi(f[0])
	return child
}

// nsPid is pid's number in its innermost PID namespace (the last NSpid).
func nsPid(t *testing.T, pid int) string {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "NSpid:" {
			return f[len(f)-1]
		}
	}
	t.Fatalf("no NSpid for %d", pid)
	return ""
}

func waitGone(t *testing.T, what string, ns string, pids ...int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		left := netnsMembers(ns)
		for _, p := range pids {
			if alive(p) {
				left = append(left, p)
			}
		}
		if len(left) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s: still alive: namespace members %v, pids %v", what, netnsMembers(ns), slices.DeleteFunc(slices.Clone(pids), func(p int) bool { return !alive(p) }))
}

func TestIsolatedClientIsConfinedAndDiesWithIt(t *testing.T) {
	requireIsolation(t)
	port := freePort(t)
	r := startFakeClient(t, port, nil, false)

	// The helper inside reached the client's DevTools (it attached); the
	// host can't reach the same port.
	if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
		c.Close()
		t.Fatalf("the host reached the client's DevTools on 127.0.0.1:%d", port)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := r.b.Call(ctx, "echo", nil, 5*time.Second); err != nil {
		t.Fatalf("call through the namespace: %v", err)
	}
	unshare, pasta := r.b.Cmd.Process.Pid, r.b.pasta.Process.Pid
	helper := childOf(t, unshare)
	ns, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", helper))
	if err != nil {
		t.Fatal(err)
	}
	if host, _ := os.Readlink("/proc/self/ns/net"); host == ns {
		t.Fatal("the helper shares the host's network namespace")
	}
	if members := netnsMembers(ns); !slices.Contains(members, helper) || len(members) < 4 {
		t.Fatalf("want unshare, the helper, the client and its orphan in %s, got %v", ns, members)
	}
	// The helper is PID 1 of its own PID namespace, and the client's /proc
	// is that namespace's: /proc/self names its own pid.
	if got := nsPid(t, helper); got != "1" {
		t.Fatalf("the helper is pid %s in its namespace, want 1", got)
	}
	v, err := r.b.Call(ctx, "pids", nil, 5*time.Second)
	var pids struct{ Pid, ProcSelf string }
	if err != nil || json.Unmarshal(v, &pids) != nil || pids.Pid == "" || pids.Pid != pids.ProcSelf {
		t.Fatalf("pids inside: %s, %v: want /proc/self to name the client's own pid", v, err)
	}

	// The client exits by itself: what it left keeps running, until a stop
	// ends the helper, pasta and the namespace, soon.
	if _, err := r.b.Call(ctx, "exitNow", nil, 5*time.Second); !exitedMidCall(err) {
		t.Fatalf("exit mid-call: %v", err)
	}
	select {
	case <-r.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the core never heard the client exit")
	}
	select {
	case <-r.closed:
		t.Fatal("the run closed over what the client left running")
	case <-time.After(time.Second):
	}
	stopped := time.Now()
	_ = syscall.Kill(-unshare, syscall.SIGTERM)
	<-r.closed
	if d := time.Since(stopped); d > stopGrace+2*time.Second {
		t.Errorf("the stop took %v", d)
	}
	if err := <-r.waited; err == nil {
		t.Fatal("the helper didn't report the client's exit")
	}
	waitGone(t, "after the stop", ns, unshare, helper, pasta)
}

// A client the core stopped didn't exit by itself.
func TestIsolatedClientStoppedIsNoExit(t *testing.T) {
	requireIsolation(t)
	r := startFakeClient(t, freePort(t), nil, false)
	_ = syscall.Kill(-r.b.Cmd.Process.Pid, syscall.SIGTERM)
	<-r.closed
	select {
	case <-r.exited:
		t.Fatal("a stopped client was reported as exiting by itself")
	default:
	}
}

// On a stop, what the client left (Wine's server) is asked to quit by the
// core's stop command, and gets to save first: nothing is left for the
// kernel to kill, and the stop doesn't wait for its grace to run out. That
// holds with the client still running, and once it left by itself.
func TestIsolatedClientStopLetsTheServerSave(t *testing.T) {
	requireIsolation(t)
	for _, clientGone := range []bool{false, true} {
		dir := t.TempDir()
		saved, pid := filepath.Join(dir, "saved"), filepath.Join(dir, "pid")
		server := fmt.Sprintf("trap '' TERM; trap 'sleep 0.5; echo done > \"%s\"; exit 0' USR1; echo $$ > '%s'; while :; do sleep 0.1; done", saved, pid)
		r := startFakeClientLeaving(t, freePort(t), nil, false, server, 0, "sh", "-c", fmt.Sprintf("kill -USR1 $(cat '%s')", pid))
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if raw, _ := os.ReadFile(pid); len(raw) > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the server never started\nlog:\n%s", r.log)
			}
		}
		if clientGone {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if _, err := r.b.Call(ctx, "exitNow", nil, 5*time.Second); !exitedMidCall(err) {
				t.Fatalf("exit mid-call: %v", err)
			}
			cancel()
			<-r.exited
		}
		at := time.Now()
		_ = syscall.Kill(-r.b.Cmd.Process.Pid, syscall.SIGTERM)
		<-r.closed
		if d := time.Since(at); d >= stopGrace {
			t.Errorf("client gone %v: the stop took %v, its whole grace", clientGone, d)
		}
		if _, err := os.Stat(saved); err != nil {
			t.Errorf("client gone %v: the server was killed before it saved: %v\nlog:\n%s", clientGone, err, r.log)
		}
	}
}

// A client that exits to hand over to its updater doesn't take it down:
// the namespace lasts until the updater is done, past the grace a stop
// gives. One that never ends goes at the bound.
func TestIsolatedClientLeavesItsUpdaterTime(t *testing.T) {
	requireIsolation(t)
	exit := func(r *boxRun) time.Duration {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := r.b.Call(ctx, "exitNow", nil, 5*time.Second); !exitedMidCall(err) {
			t.Fatalf("exit mid-call: %v", err)
		}
		at := time.Now()
		<-r.closed
		return time.Since(at)
	}
	copied := filepath.Join(t.TempDir(), "copied")
	updater := fmt.Sprintf("sleep %d; echo done > '%s'", int(stopGrace/time.Second)+2, copied)
	exit(startFakeClientLeaving(t, freePort(t), nil, false, updater, 0))
	if _, err := os.Stat(copied); err != nil {
		t.Errorf("the updater was killed before it finished: %v", err)
	}
	if d := exit(startFakeClientLeaving(t, freePort(t), nil, false, "orphan", time.Second)); d < time.Second || d > time.Second+stopGrace+2*time.Second {
		t.Errorf("a leftover that never ends went after %v, want the 1s bound and the stop grace", d)
	}
}

// pasta dying under a running client is said in the client's log.
func TestIsolatedClientLogsALostNetwork(t *testing.T) {
	requireIsolation(t)
	r := startFakeClient(t, freePort(t), nil, false)
	_ = r.b.pasta.Process.Kill()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(r.log.String(), "no network any more") {
		if time.Now().After(deadline) {
			t.Fatalf("the log doesn't say pasta ended:\n%s", r.log)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestIsolatedClientDiesWithTheCore(t *testing.T) {
	requireIsolation(t)
	core := exec.Command(os.Args[0], fakeCoreArg, strconv.Itoa(freePort(t)))
	out, err := core.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	log := &syncBuffer{}
	core.Stderr = log
	if err := core.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Process.Kill() })
	line := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		if sc.Scan() {
			line <- sc.Text()
		}
		close(line)
	}()
	var pids struct {
		Helper, Pasta int
		Netns         string
	}
	select {
	case l, ok := <-line:
		if !ok || json.Unmarshal([]byte(l), &pids) != nil || pids.Netns == "" {
			t.Fatalf("fake core said %q\nlog:\n%s", l, log)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("fake core never started its client\nlog:\n%s", log)
	}
	if !alive(pids.Helper) || !alive(pids.Pasta) || len(netnsMembers(pids.Netns)) < 4 {
		t.Fatalf("not running before the kill: %+v, namespace members %v", pids, netnsMembers(pids.Netns))
	}
	// The core dies without cleaning up anything.
	_ = core.Process.Kill()
	_ = core.Wait()
	waitGone(t, "after the core died", pids.Netns, pids.Helper, pids.Pasta)
}
