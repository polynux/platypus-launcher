//go:build windows

package session

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// The Windows tree tests drive the test binary itself as the game: a helper
// mode (parent) spawns a second copy (child) and both block until killed,
// which proves a stop reaches the whole job-object tree. An orphan mode is a
// stub launcher that exits while its child survives, proving the session end
// doesn't kill the real game. A mark mode prints one line and exits, proving
// the game inherits the stdio pipes the tracker set up.
func TestMain(m *testing.M) {
	switch os.Getenv("PLATYPUS_SESSION_HELPER") {
	case "child":
		swallowCtrlBreak()
		writeHelperPid()
		select {} // killed by the job terminate or TerminateProcess
	case "parent":
		swallowCtrlBreak()
		writeHelperPid()
		runHelperChild()
		select {} // killed by the job terminate or TerminateProcess
	case "window":
		writeHelperPid()
		runHelperWindow()
		os.Exit(0)
	case "window-parent":
		// A launcher that waits for the game it started.
		writeHelperPid()
		_ = startHelperChild("window").Wait()
		os.Exit(0)
	case "launcher":
		// A launcher, or a store client, with a window of its own beside the
		// game it started.
		writeHelperPid()
		startHelperChild("window",
			"PLATYPUS_SESSION_SAVEFILE="+os.Getenv("PLATYPUS_SESSION_CHILD_SAVEFILE"),
			"PLATYPUS_SESSION_OPENFILE="+os.Getenv("PLATYPUS_SESSION_CHILD_OPENFILE"),
			"PLATYPUS_SESSION_STUBBORN="+os.Getenv("PLATYPUS_SESSION_CHILD_STUBBORN"))
		runHelperWindow()
		os.Exit(0)
	case "orphan":
		// A stub launcher: spawns a child that outlives it, then exits.
		// The child must survive the session end (game jobs have no
		// KILL_ON_JOB_CLOSE), so the test reaps it explicitly.
		writeHelperPid()
		runHelperChild()
		os.Exit(0)
	case "mark":
		fmt.Println("platypus-windows-stdio-mark")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// swallowCtrlBreak ignores console CTRL_BREAK in the helper modes, so the
// escalation test below is valid on a console CI too: without this, a
// delivered CTRL_BREAK could end the helpers during the "graceful" phase and
// the stop would never need to escalate.
func swallowCtrlBreak() {
	signal.Notify(make(chan os.Signal, 1), os.Interrupt)
}

func writeHelperPid() {
	path := os.Getenv("PLATYPUS_SESSION_PIDFILE")
	if path == "" {
		os.Exit(2)
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		os.Exit(2)
	}
}

func runHelperChild() { startHelperChild("child") }

func startHelperChild(mode string, env ...string) *exec.Cmd {
	child := exec.Command(os.Args[0])
	child.Env = append(append(os.Environ(),
		"PLATYPUS_SESSION_HELPER="+mode,
		"PLATYPUS_SESSION_PIDFILE="+os.Getenv("PLATYPUS_SESSION_CHILD_PIDFILE")), env...)
	if err := child.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "helper child:", err)
		os.Exit(1)
	}
	return child
}

var procGetExitCode = kernel32.NewProc("GetExitCodeProcess")

const (
	testQueryAccess = 0x1000
	testStillActive = 259
)

// windowsAlive reports whether pid is a running process.
func windowsAlive(pid int) bool {
	h, _, _ := procOpenProcess.Call(uintptr(testQueryAccess), 0, uintptr(pid))
	if h == 0 {
		return false
	}
	defer procCloseHandle.Call(h)
	var code uint32
	if ok, _, _ := procGetExitCode.Call(h, uintptr(unsafe.Pointer(&code))); ok == 0 {
		return false
	}
	return code == testStillActive
}

func readHelperPid(t *testing.T, file string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(file); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid file %s never appeared", file)
	return 0
}

func waitWindowsDead(t *testing.T, pid int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if !windowsAlive(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid %d is still alive", pid)
}

func startHelperGame(t *testing.T, gameID, dir string) (tr *Tracker, rec *recorder, parent, child int) {
	t.Helper()
	rec = newRecorder()
	tr = NewTracker(rec.emit)
	tr.SetLogDir(dir)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(),
		"PLATYPUS_SESSION_HELPER=parent",
		"PLATYPUS_SESSION_PIDFILE="+filepath.Join(dir, gameID+".parent.pid"),
		"PLATYPUS_SESSION_CHILD_PIDFILE="+filepath.Join(dir, gameID+".child.pid"))
	pid, err := tr.StartDirect(gameID, cmd, "helper parent", nil)
	if err != nil {
		t.Fatal(err)
	}
	parent = readHelperPid(t, filepath.Join(dir, gameID+".parent.pid"))
	if parent != pid {
		t.Fatalf("parent pid file = %d, StartDirect returned %d", parent, pid)
	}
	child = readHelperPid(t, filepath.Join(dir, gameID+".child.pid"))
	rec.waitState(t, "running", 10*time.Second)
	return tr, rec, parent, child
}

func gameJobsEmpty() bool {
	gameJobs.Lock()
	defer gameJobs.Unlock()
	return len(gameJobs.m) == 0
}

// A game's processes are those in its job, also when they are more than the
// first try has room for.
func TestWindowsJobListsTheGamesProcesses(t *testing.T) {
	tr, rec, parent, child := startHelperGame(t, "gjob", t.TempDir())
	gameJobs.Lock()
	job := gameJobs.m[parent].job
	gameJobs.Unlock()
	for _, room := range []int{64, 1} {
		pids, _ := jobPids(job, room)
		slices.Sort(pids)
		want := []int{parent, child}
		slices.Sort(want)
		if !slices.Equal(pids, want) {
			t.Errorf("with room for %d: %v, want %v", room, pids, want)
		}
	}
	if err := tr.Stop("gjob", true); err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "stopped", 10*time.Second)
}

// A forced stop terminates the leader and the child it spawned (the job
// object closes), never the launcher itself.
func TestWindowsStopForceKillsTree(t *testing.T) {
	dir := t.TempDir()
	tr, rec, parent, child := startHelperGame(t, "g1", dir)
	if err := tr.Stop("g1", true); err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "stopped", 10*time.Second)
	waitWindowsDead(t, parent, 10*time.Second)
	waitWindowsDead(t, child, 10*time.Second)
	if !gameJobsEmpty() {
		t.Fatal("the game's job handle leaked")
	}
}

// A graceful stop escalates after the grace period: the helpers have no
// window and ignore CTRL_BREAK, so the job close ends
// them, mirroring the Unix SIGTERM-then-SIGKILL escalation.
func TestWindowsStopGracefulEscalatesToJobKill(t *testing.T) {
	dir := t.TempDir()
	tr, rec, parent, child := startHelperGame(t, "g2", dir)
	tr.grace = 500 * time.Millisecond
	started := time.Now()
	if err := tr.Stop("g2", false); err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "stopping", 10*time.Second)
	rec.waitState(t, "stopped", 15*time.Second)
	if time.Since(started) < 400*time.Millisecond {
		t.Fatal("the stop escalated before the grace period")
	}
	waitWindowsDead(t, parent, 10*time.Second)
	waitWindowsDead(t, child, 10*time.Second)
	if !gameJobsEmpty() {
		t.Fatal("the game's job handle leaked")
	}
}

// The game's stdout reaches its session log: the game inherits the stdio
// pipes the tracker set up.
func TestWindowsGameStdioReachesLog(t *testing.T) {
	logDir := t.TempDir()
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(logDir)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "PLATYPUS_SESSION_HELPER=mark")
	if _, err := tr.StartDirect("gmark", cmd, "helper mark", nil); err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "running", 10*time.Second)
	rec.waitState(t, "stopped", 10*time.Second)
	raw, err := os.ReadFile(filepath.Join(logDir, "gmark.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "platypus-windows-stdio-mark") {
		t.Fatalf("session log lacks the game's stdout: %q", raw)
	}
}

// A stub launcher that exits must not take its surviving child with it: game
// jobs have no KILL_ON_JOB_CLOSE, so ending the session only drops the job
// handle. The test reaps the orphaned helper explicitly.
func TestWindowsStubExitLeavesChildRunning(t *testing.T) {
	dir := t.TempDir()
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(dir)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(),
		"PLATYPUS_SESSION_HELPER=orphan",
		"PLATYPUS_SESSION_PIDFILE="+filepath.Join(dir, "stub.pid"),
		"PLATYPUS_SESSION_CHILD_PIDFILE="+filepath.Join(dir, "real.pid"))
	if _, err := tr.StartDirect("gstub", cmd, "helper stub", nil); err != nil {
		t.Fatal(err)
	}
	stub := readHelperPid(t, filepath.Join(dir, "stub.pid"))
	real := readHelperPid(t, filepath.Join(dir, "real.pid"))
	rec.waitState(t, "running", 10*time.Second)
	rec.waitState(t, "stopped", 10*time.Second)
	if !windowsAlive(real) {
		t.Fatal("the surviving child died with the stub launcher's session")
	}
	if !gameJobsEmpty() {
		t.Fatal("the game's job handle leaked")
	}
	terminatePid(real)
	waitWindowsDead(t, stub, 10*time.Second)
	waitWindowsDead(t, real, 10*time.Second)
}
