//go:build windows

package session

// The clean stop of games with a window (issue #190). The test binary opens a
// real window, so these need a desktop: on Linux, run them under Wine with a
// virtual display (docs/testing.md).

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

var (
	procRegisterClassExW = user32.NewProc("RegisterClassExW")
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDefWindowProcW   = user32.NewProc("DefWindowProcW")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procPostQuitMessage  = user32.NewProc("PostQuitMessage")
	procGetMessageW      = user32.NewProc("GetMessageW")
	procDispatchMessageW = user32.NewProc("DispatchMessageW")
)

type wndClassEx struct {
	size, style                        uint32
	wndProc                            uintptr
	clsExtra, wndExtra                 int32
	instance, icon, cursor, background uintptr
	menuName, className                *uint16
	iconSm                             uintptr
}

// runHelperWindow is a game with a window. Asked to close, it notes that in
// PLATYPUS_SESSION_SAVEFILE, as a game saves, and ends; with
// PLATYPUS_SESSION_STUBBORN it stays. PLATYPUS_SESSION_OPENFILE appears once
// the window is open. With PLATYPUS_SESSION_CONSOLE it has a console window
// too: closing that is noted in the file named there and ends the program at
// once, as it does by default. PLATYPUS_SESSION_CONSOLE_ONLY leaves the game's
// own window out.
func runHelperWindow() {
	runtime.LockOSThread()
	console := os.Getenv("PLATYPUS_SESSION_CONSOLE")
	if console != "" {
		openHelperWindow(consoleClass, func(hwnd, msg, wParam, lParam uintptr) uintptr {
			if msg == wmClose {
				_ = os.WriteFile(console, nil, 0o644)
				os.Exit(4)
			}
			r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
			return r
		})
	}
	if os.Getenv("PLATYPUS_SESSION_CONSOLE_ONLY") == "" {
		openHelperWindow("platypus-test-game", func(hwnd, msg, wParam, lParam uintptr) uintptr {
			const wmDestroy = 0x0002
			switch msg {
			case wmClose:
				_ = os.WriteFile(os.Getenv("PLATYPUS_SESSION_SAVEFILE"), []byte("saved"), 0o644)
				if os.Getenv("PLATYPUS_SESSION_STUBBORN") == "" {
					procDestroyWindow.Call(hwnd)
				}
				return 0
			case wmDestroy:
				procPostQuitMessage.Call(0)
				return 0
			}
			r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
			return r
		})
	}
	_ = os.WriteFile(os.Getenv("PLATYPUS_SESSION_OPENFILE"), []byte("open"), 0o644)
	var msg [8]uintptr // larger than MSG
	for {
		if r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); int32(r) <= 0 {
			return
		}
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func openHelperWindow(name string, wndProc func(hwnd, msg, wParam, lParam uintptr) uintptr) {
	class, _ := syscall.UTF16PtrFromString(name)
	wc := wndClassEx{className: class, wndProc: syscall.NewCallback(wndProc)}
	wc.size = uint32(unsafe.Sizeof(wc))
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	const overlappedVisible = 0x10CF0000
	hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(class)),
		overlappedVisible, 0, 0, 200, 100, 0, 0, 0, 0)
	if hwnd == 0 {
		_ = os.WriteFile(os.Getenv("PLATYPUS_SESSION_OPENFILE"), []byte("no window: "+err.Error()), 0o644)
		os.Exit(3)
	}
}

// windowGame is a helper with a window of its own, or of its child.
type windowGame struct {
	cmd      *exec.Cmd
	dir      string
	save     string
	open     string
	launched *windowGame // what a "launcher" starts
}

func newWindowGame(t *testing.T, mode string, env ...string) windowGame {
	t.Helper()
	dir := t.TempDir()
	g := windowGame{cmd: exec.Command(os.Args[0]), dir: dir, save: filepath.Join(dir, "save"), open: filepath.Join(dir, "open"),
		launched: &windowGame{save: filepath.Join(dir, "child.save"), open: filepath.Join(dir, "child.open")}}
	g.cmd.Env = append(append(os.Environ(),
		"PLATYPUS_SESSION_HELPER="+mode,
		"PLATYPUS_SESSION_PIDFILE="+filepath.Join(dir, "pid"),
		"PLATYPUS_SESSION_CHILD_PIDFILE="+filepath.Join(dir, "child.pid"),
		"PLATYPUS_SESSION_SAVEFILE="+g.save,
		"PLATYPUS_SESSION_OPENFILE="+g.open,
		"PLATYPUS_SESSION_CHILD_SAVEFILE="+g.launched.save,
		"PLATYPUS_SESSION_CHILD_OPENFILE="+g.launched.open), env...)
	return g
}

func (g windowGame) waitOpen(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if raw, err := os.ReadFile(g.open); err == nil && len(raw) > 0 {
			if string(raw) != "open" {
				t.Fatalf("the helper has no window (is there a display?): %s", raw)
			}
			return
		}
	}
	t.Fatal("the helper's window never opened")
}

func (g windowGame) saved() bool {
	_, err := os.Stat(g.save)
	return err == nil
}

// start runs the helper outside a session, as another program or as a game
// its store client started.
func (g windowGame) start(t *testing.T) int {
	t.Helper()
	if err := g.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := g.cmd.Process.Pid
	exited := make(chan struct{})
	go func() { _ = g.cmd.Wait(); close(exited) }()
	t.Cleanup(func() { terminatePid(pid); <-exited })
	g.waitOpen(t)
	return pid
}

// A game with a window is asked to close it, so it can save, whether the
// window is its own or that of a program it started. Another program's window
// isn't touched.
func TestWindowsStopClosesTheGamesWindow(t *testing.T) {
	other := newWindowGame(t, "window")
	otherPid := other.start(t)
	for _, mode := range []string{"window", "window-parent"} {
		t.Run(mode, func(t *testing.T) {
			g := newWindowGame(t, mode)
			rec := newRecorder()
			tr := NewTracker(rec.emit)
			tr.SetLogDir(t.TempDir())
			tr.grace = time.Minute
			pid, err := tr.StartDirect("g", g.cmd, mode, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { killProcesses(pid, true, "", true) })
			rec.waitState(t, "running", 10*time.Second)
			g.waitOpen(t)
			if err := tr.Stop("g", false); err != nil {
				t.Fatal(err)
			}
			rec.waitState(t, "stopped", 20*time.Second)
			if !g.saved() {
				t.Fatal("the game ended without being asked to close")
			}
		})
	}
	if other.saved() || !windowsAlive(otherPid) {
		t.Fatal("another program's window was asked to close")
	}
}

// A game that doesn't close when asked is ended after the grace period.
func TestWindowsStopEndsAGameThatStaysOpen(t *testing.T) {
	g := newWindowGame(t, "window", "PLATYPUS_SESSION_STUBBORN=1")
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(t.TempDir())
	tr.grace = time.Second
	pid, err := tr.StartDirect("g", g.cmd, "window", nil)
	if err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "running", 10*time.Second)
	g.waitOpen(t)
	started := time.Now()
	if err := tr.Stop("g", false); err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "stopped", 20*time.Second)
	if time.Since(started) < tr.grace {
		t.Fatal("the game was ended before its grace period")
	}
	if !g.saved() {
		t.Fatal("the game was never asked to close")
	}
	waitWindowsDead(t, pid, 10*time.Second)
}

// A launcher that closes at once doesn't end the stop: the game it started is
// still asked, waited for and then ended.
func TestWindowsStopOutlastsTheLauncher(t *testing.T) {
	for name, stubborn := range map[string]string{"the game closes": "", "the game stays open": "1"} {
		t.Run(name, func(t *testing.T) {
			g := newWindowGame(t, "launcher", "PLATYPUS_SESSION_CHILD_STUBBORN="+stubborn)
			rec := newRecorder()
			tr := NewTracker(rec.emit)
			tr.SetLogDir(t.TempDir())
			tr.grace = 5 * time.Second
			launcher, err := tr.StartDirect("g", g.cmd, "launcher", nil)
			if err != nil {
				t.Fatal(err)
			}
			game := readHelperPid(t, filepath.Join(g.dir, "child.pid"))
			t.Cleanup(func() { terminatePid(game) })
			rec.waitState(t, "running", 10*time.Second)
			g.waitOpen(t)
			g.launched.waitOpen(t)
			started := time.Now()
			if err := tr.Stop("g", false); err != nil {
				t.Fatal(err)
			}
			if stubborn != "" {
				// Windows must not give the launcher's pid to another game
				// while the stop still goes by it.
				waitWindowsDead(t, launcher, 4*time.Second)
				time.Sleep(500 * time.Millisecond) // until its exit was noticed
				h, _, _ := procOpenProcess.Call(testQueryAccess, 0, uintptr(launcher))
				if h == 0 {
					t.Error("the launcher's pid is free while its game is being stopped")
				}
				procCloseHandle.Call(h)
			}
			rec.waitState(t, "stopped", 20*time.Second)
			if ended := time.Since(started); (ended >= tr.grace) != (stubborn != "") {
				t.Errorf("stopped after %s, with a grace period of %s", ended, tr.grace)
			}
			if !g.launched.saved() {
				t.Error("the game was never asked to close")
			}
			waitWindowsDead(t, game, 2*time.Second)
			if !gameJobsEmpty() {
				t.Error("the game's job handle leaked")
			}
		})
	}
}

// Closing a console window ends its program at once, before it could save, so
// it is only for a game with nothing else on screen.
func TestWindowsStopAndConsoleWindows(t *testing.T) {
	for _, only := range []string{"", "1"} {
		console := filepath.Join(t.TempDir(), "console")
		g := newWindowGame(t, "window", "PLATYPUS_SESSION_CONSOLE="+console, "PLATYPUS_SESSION_CONSOLE_ONLY="+only)
		pid := g.start(t)
		killProcesses(pid, true, "", false)
		waitWindowsDead(t, pid, 20*time.Second)
		_, err := os.Stat(console)
		if closed := err == nil; closed != (only != "") || g.saved() == closed {
			t.Errorf("console only %q: console closed %v, game's window closed %v", only, closed, g.saved())
		}
	}
}

// A game its store client started has no job: its windows are found through
// the parent links, downwards only, so the client's own window stays.
func TestWindowsStopClosesAClientGamesWindow(t *testing.T) {
	client := newWindowGame(t, "launcher")
	clientPid := client.start(t)
	client.launched.waitOpen(t)
	game := readHelperPid(t, filepath.Join(client.dir, "child.pid"))
	killProcesses(game, false, "", false)
	waitWindowsDead(t, game, 20*time.Second)
	if !client.launched.saved() {
		t.Error("the game ended without being asked to close")
	}
	if client.saved() || !windowsAlive(clientPid) {
		t.Error("the store client's window was asked to close")
	}

	parent := newWindowGame(t, "window-parent")
	pid := parent.start(t)
	killProcesses(pid, false, "", false)
	waitWindowsDead(t, pid, 20*time.Second)
	if !parent.saved() {
		t.Error("the window of a program the game started was never asked to close")
	}
}
