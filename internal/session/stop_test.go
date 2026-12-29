//go:build !windows

package session

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"platypus/internal/types"
)

// alive reports whether pid exists and is not a zombie.
func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	return i >= 0 && i+2 < len(s) && s[i+2] != 'Z' && s[i+2] != 'X'
}

func waitDead(t *testing.T, pid int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if !alive(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid %d is still alive", pid)
}

// stubbornScript is a launcher that spawns a child; both ignore SIGTERM. The
// child's pid is written to pidFile.
func stubbornScript(t *testing.T) (script, pidFile string) {
	t.Helper()
	dir := t.TempDir()
	pidFile = filepath.Join(dir, "child.pid")
	script = filepath.Join(dir, "game.sh")
	body := "#!/bin/sh\ntrap '' TERM\n(trap '' TERM; echo $$ > " + pidFile + "; while :; do sleep 0.1; done) &\nwhile :; do sleep 0.1; done\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, pidFile
}

func readPid(t *testing.T, file string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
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

func TestStopNotRunning(t *testing.T) {
	tr := NewTracker(func(types.SessionEvent) {})
	tr.SetLogDir(t.TempDir())
	err := tr.Stop("nope", false)
	if !errors.Is(err, ErrNotRunning) {
		t.Fatalf("want ErrNotRunning, got %v", err)
	}
}

// A well-behaved game exits on SIGTERM. Even though it dies within quickExit
// with a signal error, that is a stop by the user, not a failed launch.
func TestStopGracefulReportsStopped(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(t.TempDir())
	pid, err := tr.StartDirect("g1", exec.Command("sleep", "30"), "sleep 30", nil)
	if err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "running", 5*time.Second)

	if err := tr.Stop("g1", false); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	rec.waitState(t, "stopping", 5*time.Second)
	ev := rec.waitState(t, "stopped", 5*time.Second)
	if ev.GameID != "g1" || ev.Message == "" {
		t.Fatalf("stopped event should say it was stopped by the user: %+v", ev)
	}
	waitDead(t, pid, 2*time.Second)
	if tr.Running("g1") {
		t.Fatal("still tracked after stop")
	}
}

// The launcher and its child both ignore SIGTERM: after the grace period the
// whole process group gets SIGKILL.
func TestStopEscalatesToSIGKILLAndKillsTheGroup(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(t.TempDir())
	tr.grace = time.Second
	script, pidFile := stubbornScript(t)
	// Forcing is offered half way through the grace period, not with the request.
	offered := func(want bool) {
		t.Helper()
		if ev := rec.waitState(t, "stopping", 5*time.Second); ev.CanForce != want {
			t.Fatalf("stopping = %+v, want can_force %v", ev, want)
		}
	}

	pid, err := tr.StartDirect("g2", exec.Command("/bin/sh", script), "game.sh", nil)
	if err != nil {
		t.Fatal(err)
	}
	child := readPid(t, pidFile)
	rec.waitState(t, "running", 5*time.Second)

	started := time.Now()
	if err := tr.Stop("g2", false); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	// Idempotent: a second graceful request while stopping is a no-op.
	if err := tr.Stop("g2", false); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	// SIGTERM alone must not have been enough.
	time.Sleep(100 * time.Millisecond)
	if !alive(pid) || !alive(child) {
		t.Fatal("test script should survive SIGTERM")
	}
	offered(false)
	offered(true)
	if took := time.Since(started); took < tr.grace/2 || took >= tr.grace {
		t.Errorf("forcing was offered %v after the stop, want half the grace period (%v)", took, tr.grace)
	}
	rec.waitState(t, "stopped", 5*time.Second)
	if time.Since(started) < tr.grace {
		t.Fatalf("SIGKILL fired before the grace period (%v)", time.Since(started))
	}
	waitDead(t, pid, 2*time.Second)
	waitDead(t, child, 2*time.Second)
}

// A stop hook that takes its time, as wineserver -k does, holds back neither
// the offer to force the stop nor the kill: both count from the stop.
func TestStopKeepsItsTimesWithASlowHook(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(t.TempDir())
	tr.grace = time.Second
	script, pidFile := stubbornScript(t)
	hook := func(force bool) {
		if !force {
			time.Sleep(1500 * time.Millisecond)
		}
	}
	if _, err := tr.StartDirect("slow", exec.Command("/bin/sh", script), "game.sh", nil, WithStopHook(hook)); err != nil {
		t.Fatal(err)
	}
	readPid(t, pidFile)
	began := time.Now()
	if err := tr.Stop("slow", false); err != nil {
		t.Fatal(err)
	}
	for !rec.waitState(t, "stopping", 5*time.Second).CanForce {
	}
	if took := time.Since(began); took < tr.grace/2 || took >= tr.grace {
		t.Errorf("forcing was offered %v after the stop, want half the grace period (%v)", took, tr.grace)
	}
	rec.waitState(t, "stopped", 5*time.Second)
	if took := time.Since(began); took < tr.grace || took >= 1500*time.Millisecond {
		t.Errorf("the game was killed %v after the stop, want %v", took, tr.grace)
	}
}

// A game that exits after forcing was offered ends the session, and the offer
// with it: nothing comes after "stopped".
func TestStopOfferEndsWithADirectGame(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(t.TempDir())
	tr.grace = time.Second
	ready := filepath.Join(t.TempDir(), "ready.pid")
	script := "trap 'sleep 0.6; exit 0' TERM; echo $$ > " + ready + "; while :; do sleep 0.05; done"
	if _, err := tr.StartDirect("late", exec.Command("/bin/sh", "-c", script), "game", nil); err != nil {
		t.Fatal(err)
	}
	readPid(t, ready)
	began := time.Now()
	if err := tr.Stop("late", false); err != nil {
		t.Fatal(err)
	}
	for !rec.waitState(t, "stopping", 5*time.Second).CanForce {
	}
	if ev := <-rec.ch; ev.State != "stopped" || ev.CanForce || time.Since(began) >= tr.grace {
		t.Errorf("after the offer: %+v, %v after the stop, want stopped before the kill", ev, time.Since(began))
	}
	if live := tr.Snapshot(); len(live) != 0 {
		t.Errorf("snapshot = %+v, want no session", live)
	}
	time.Sleep(tr.grace)
	if len(rec.ch) != 0 {
		t.Errorf("%+v came after stopped", <-rec.ch)
	}
}

func TestForceStopKillsImmediately(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(t.TempDir())
	tr.grace = time.Hour
	script, pidFile := stubbornScript(t)

	pid, err := tr.StartDirect("g3", exec.Command("/bin/sh", script), "game.sh", nil)
	if err != nil {
		t.Fatal(err)
	}
	child := readPid(t, pidFile)
	rec.waitState(t, "running", 5*time.Second)

	if err := tr.Stop("g3", false); err != nil {
		t.Fatal(err)
	}
	if err := tr.Stop("g3", true); err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "stopped", 5*time.Second)
	waitDead(t, pid, 2*time.Second)
	waitDead(t, child, 2*time.Second)
}

// Wine's wineserver daemonizes into its own session, outside the game's
// process group. The per-launch environment token still finds it on force.
func TestForceStopKillsDaemonizedDescendant(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not available")
	}
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(t.TempDir())
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "daemon.pid")
	script := filepath.Join(dir, "game.sh")
	body := "#!/bin/sh\nsetsid sh -c 'echo $$ > " + pidFile + "; while :; do sleep 0.1; done' >/dev/null 2>&1 &\nwhile :; do sleep 0.1; done\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	pid, err := tr.StartDirect("g4", exec.Command("/bin/sh", script), "game.sh", nil)
	if err != nil {
		t.Fatal(err)
	}
	daemon := readPid(t, pidFile)
	rec.waitState(t, "running", 5*time.Second)
	if pg, _ := syscall.Getpgid(daemon); pg == pid {
		t.Fatal("test daemon should live outside the game's process group")
	}

	if err := tr.Stop("g4", true); err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "stopped", 5*time.Second)
	waitDead(t, daemon, 2*time.Second)
}

func TestStopRunsTheStopHook(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(t.TempDir())
	var graceful, forced atomic.Int32
	hook := func(force bool) {
		if force {
			forced.Add(1)
		} else {
			graceful.Add(1)
		}
	}
	if _, err := tr.StartDirect("g5", exec.Command("sleep", "30"), "sleep", nil, WithStopHook(hook)); err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "running", 5*time.Second)
	if err := tr.Stop("g5", false); err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "stopped", 5*time.Second)
	// The hook runs after the SIGTERM, off the caller's goroutine, so "stopped"
	// can come first: wait for it.
	deadline := time.Now().Add(5 * time.Second)
	for graceful.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if graceful.Load() != 1 || forced.Load() != 0 {
		t.Fatalf("hook calls: graceful=%d forced=%d", graceful.Load(), forced.Load())
	}
}

// Client launches: the watched game process (and what it spawned) is stopped,
// the process that started it (the client) is never touched.
func TestStopClientGameLeavesTheClientAlone(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(t.TempDir())
	tr.grace = 300 * time.Millisecond

	client := exec.Command("sleep", "30")
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = client.Wait() }()
	defer func() { _ = client.Process.Kill() }()

	// The "game" ignores SIGTERM and has its own child.
	script, pidFile := stubbornScript(t)
	game := exec.Command("/bin/sh", script)
	game.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := game.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = game.Wait() }()
	gamePid := game.Process.Pid
	child := readPid(t, pidFile)

	find := func() int {
		if alive(gamePid) {
			return gamePid
		}
		return 0
	}
	if !tr.WatchClient("g6", "Steam", find, time.Minute) {
		t.Fatal("WatchClient refused")
	}
	rec.waitState(t, "running", 5*time.Second)

	if err := tr.Stop("g6", false); err != nil {
		t.Fatal(err)
	}
	ev := rec.waitState(t, "stopped", 10*time.Second)
	if ev.Message == "" {
		t.Fatalf("stopped event should carry the reason: %+v", ev)
	}
	waitDead(t, gamePid, 2*time.Second)
	waitDead(t, child, 2*time.Second)
	if !alive(client.Process.Pid) {
		t.Fatal("the client process must not be killed")
	}
}

// A stop requested while the client is still starting the game is delivered as
// soon as the game appears, which then gets its whole grace period: forcing is
// offered half way through it, and the kill comes at its end. Before the game
// appears, forcing is only offered where it can do something: to a launch tied
// to a client run, which it ends. The game's appearance doesn't take it back.
func TestStopWhileClientStillStarting(t *testing.T) {
	for _, tc := range []struct {
		name    string
		appears time.Duration
		offers  []bool        // can_force of each "stopping" event
		offered time.Duration // when the first offer comes
		opts    []StartOption
	}{
		{"a store client", 400 * time.Millisecond, []bool{false, false, true}, 1400 * time.Millisecond, nil},
		{"a client run", 1400 * time.Millisecond, []bool{false, true, true}, time.Second,
			[]StartOption{WithClientRun(make(chan struct{}), func(bool) {}, func() {})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := newRecorder()
			tr := NewTracker(rec.emit)
			tr.SetLogDir(t.TempDir())
			tr.grace = 2 * time.Second

			script, pidFile := stubbornScript(t)
			game := exec.Command("/bin/sh", script)
			game.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := game.Start(); err != nil {
				t.Fatal(err)
			}
			go func() { _ = game.Wait() }()
			t.Cleanup(func() { _ = syscall.Kill(-game.Process.Pid, syscall.SIGKILL) })
			readPid(t, pidFile)

			var gamePid atomic.Int32
			find := func() int {
				if pid := int(gamePid.Load()); alive(pid) {
					return pid
				}
				return 0
			}
			if !tr.WatchClient("g7", "Steam", find, time.Minute, tc.opts...) {
				t.Fatal("WatchClient refused")
			}
			rec.waitState(t, "starting", 5*time.Second)
			began := time.Now()
			if err := tr.Stop("g7", false); err != nil {
				t.Fatal(err)
			}
			time.AfterFunc(tc.appears, func() { gamePid.Store(int32(game.Process.Pid)) })

			offered := false
			for i, want := range tc.offers {
				ev := rec.waitState(t, "stopping", 5*time.Second)
				if ev.CanForce != want {
					t.Fatalf("stopping %d = %+v, want can_force %v", i, ev, want)
				}
				if took := time.Since(began); want && !offered && (took < tc.offered || took >= tc.offered+time.Second) {
					t.Errorf("forcing was offered %v after the stop, want %v", took, tc.offered)
				}
				offered = want
			}
			rec.waitState(t, "stopped", 10*time.Second)
			if took, want := time.Since(began), tc.appears+tr.grace; took < want || took >= want+time.Second {
				t.Errorf("the game was killed %v after the stop, want %v", took, want)
			}
			waitDead(t, game.Process.Pid, 2*time.Second)
		})
	}
}

// A game that only appears once the grace period is over, its client having
// updated say, is asked to close like any other, and has the time to save.
func TestStopLetsALateGameSave(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.grace = time.Second
	script, ready, saved := savingScript(t)
	var gamePid atomic.Int32
	find := func() int {
		if pid := int(gamePid.Load()); alive(pid) {
			return pid
		}
		return 0
	}
	if !tr.WatchClient("late", "Steam", find, time.Minute) {
		t.Fatal("WatchClient refused")
	}
	if err := tr.Stop("late", false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	game := exec.Command("/bin/sh", script)
	game.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := game.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = game.Wait() }()
	t.Cleanup(func() { _ = syscall.Kill(-game.Process.Pid, syscall.SIGKILL) })
	readPid(t, ready)
	gamePid.Store(int32(game.Process.Pid))
	for ev := range rec.ch {
		if ev.CanForce {
			t.Errorf("%+v offers to force a game that was only just asked to close", ev)
		}
		if ev.State == "stopped" {
			if ev.Message != stoppedByUserMsg {
				t.Errorf("stopped = %+v, want stopped by the user", ev)
			}
			break
		}
	}
	if _, err := os.Stat(saved); err != nil {
		t.Errorf("the game was killed before it saved: %v", err)
	}
}

// The same for the game of a client run.
func TestStopLetsALateClientGameSave(t *testing.T) {
	r := startClientGameRun(t, "trap 'sleep 0.3; echo y > $SAVED; exit 0' TERM", 0)
	r.quits, r.appears = true, 1500*time.Millisecond
	stopping, asked, _ := stopClientGameRun(t, r, time.Second, 10*time.Second)
	if len(asked) != 1 || len(stopping) != 2 || stopping[1].CanForce {
		t.Errorf("stopping = %+v, asked %v to close; want the stop, the game's appearance, and one close", stopping, asked)
	}
	if _, err := os.Stat(r.saved); err != nil {
		t.Errorf("the game was killed before it saved: %v", err)
	}
}

// Nothing can be forced before a store client started its game: it isn't
// offered.
func TestStopOffersNoForceWithoutAnythingToForce(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.grace = 200 * time.Millisecond
	if !tr.WatchClient("nothing", "Steam", func() int { return 0 }, 700*time.Millisecond) {
		t.Fatal("WatchClient refused")
	}
	if err := tr.Stop("nothing", false); err != nil {
		t.Fatal(err)
	}
	for ev := range rec.ch {
		if ev.CanForce {
			t.Errorf("%+v offers to force a stop that has nothing to force", ev)
		}
		if ev.State == "stopped" {
			break
		}
	}
}

// A client run that exits before forcing would be offered ends the session at
// once.
func TestStopSeesTheClientRunExit(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.grace = 2 * time.Second
	exited := make(chan struct{})
	stop := func(bool) { time.AfterFunc(400*time.Millisecond, func() { close(exited) }) }
	if !tr.WatchClient("exits", "Ubisoft Connect", func() int { return 0 }, time.Hour, WithClientRun(exited, stop, func() {})) {
		t.Fatal("WatchClient refused")
	}
	began := time.Now()
	if err := tr.Stop("exits", false); err != nil {
		t.Fatal(err)
	}
	for ev := range rec.ch {
		if ev.CanForce {
			t.Errorf("%+v, %v after the stop, offers to force what is over", ev, time.Since(began))
		}
		if ev.State == "stopped" {
			break
		}
	}
	if took := time.Since(began); took >= tr.grace/2 {
		t.Errorf("the session ended %v after the stop, want it with the run, after 400ms", took)
	}
}

// What the client does while its launch is being stopped is kept, but doesn't
// take the session back to "starting".
func TestStopHidesTheClientStatus(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.grace, tr.pollEvery = 200*time.Millisecond, 5*time.Millisecond
	var percent atomic.Int32
	status := func(time.Time) (*types.ClientStatus, error) {
		progress := float64(percent.Load()) / 100
		return &types.ClientStatus{State: "downloading", Progress: &progress}, nil
	}
	exited := make(chan struct{})
	if !tr.WatchClient("busy", "Ubisoft Connect", func() int { return 0 }, time.Hour,
		WithClientStatus(status), WithClientRun(exited, func(bool) {}, func() {})) {
		t.Fatal("WatchClient refused")
	}
	for rec.waitState(t, "starting", 5*time.Second).ClientStatus == nil {
	}
	if err := tr.Stop("busy", false); err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "stopping", 5*time.Second)
	percent.Store(50)
	time.Sleep(500 * time.Millisecond)
	live := tr.Snapshot()
	if len(live) != 1 || live[0].State != "stopping" || !live[0].CanForce || live[0].ClientStatus == nil || *live[0].ClientStatus.Progress != 0.5 {
		t.Errorf("snapshot = %+v, want a stop on offer to be forced, and the client's progress", live)
	}
	close(exited)
	for ev := range rec.ch {
		if ev.State == "stopped" {
			break
		}
		if ev.State != "stopping" {
			t.Errorf("%+v came during the stop", ev)
		}
	}
}

// A launch tied to its client run (an isolated client, protocol 1.26): a
// stop before the game appeared ends the run, and the run's exit ends the
// launch at once; a run that exits on its own fails the launch with the
// client's last word.
func TestStopClientRunBeforeTheGame(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	exited := make(chan struct{})
	stops := make(chan bool, 2)
	if !tr.WatchClient("g8", "Ubisoft Connect", func() int { return 0 }, time.Hour,
		WithClientRun(exited, func(force bool) { stops <- force; close(exited) }, func() { t.Error("a stop by the user gave up on the run") })) {
		t.Fatal("WatchClient refused")
	}
	rec.waitState(t, "starting", 5*time.Second)
	if err := tr.Stop("g8", false); err != nil {
		t.Fatal(err)
	}
	select {
	case force := <-stops:
		if force {
			t.Fatal("a plain stop ended the run by force")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stop didn't reach the client run")
	}
	if ev := rec.waitState(t, "stopped", 10*time.Second); ev.Message != stoppedByUserMsg {
		t.Fatalf("stopped = %+v, want stopped by the user", ev)
	}

	// A second plain stop doesn't end the run again; a forced one does,
	// by force.
	held := make(chan struct{})
	again := make(chan bool, 4)
	tr = NewTracker(rec.emit)
	tr.grace = 200 * time.Millisecond
	if !tr.WatchClient("g10", "Ubisoft Connect", func() int { return 0 }, time.Hour,
		WithClientRun(held, func(force bool) { again <- force }, func() {})) {
		t.Fatal("WatchClient refused")
	}
	for _, force := range []bool{false, false, true} {
		if err := tr.Stop("g10", force); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[bool]bool{}
	for range 2 {
		select {
		case force := <-again:
			seen[force] = true
		case <-time.After(5 * time.Second):
			t.Fatal("a stop didn't reach the client run")
		}
	}
	if !seen[false] || !seen[true] {
		t.Fatalf("run stops = %v, want one plain and one forced", seen)
	}
	select {
	case <-again:
		t.Fatal("the second plain stop ended the run again")
	case <-time.After(200 * time.Millisecond):
	}
	// The run doesn't end when asked: forcing is offered, to a window
	// opened since too.
	for !rec.waitState(t, "stopping", 5*time.Second).CanForce {
	}
	if live := tr.Snapshot(); len(live) != 1 || !live[0].CanForce {
		t.Fatalf("snapshot = %+v, want a forced stop on offer", live)
	}
	close(held)

	gone := make(chan struct{})
	status := func(time.Time) (*types.ClientStatus, error) {
		return &types.ClientStatus{State: "idle", Label: "Ubisoft Connect needs you to sign in again."}, nil
	}
	if !tr.WatchClient("g9", "Ubisoft Connect", func() int { return 0 }, time.Hour,
		WithClientStatus(status), WithClientRun(gone, func(bool) {}, func() {})) {
		t.Fatal("WatchClient refused")
	}
	close(gone)
	if ev := rec.waitState(t, "failed", 10*time.Second); ev.Message != "Ubisoft Connect needs you to sign in again." {
		t.Fatalf("failed = %+v, want the client's last status as the reason", ev)
	}
}

// A stop looks at a busy client often, which gives its launch no more time than
// the client was busy.
func TestStopKeepsTheStartTimeout(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	began := time.Now()
	status := func(time.Time) (*types.ClientStatus, error) {
		if time.Since(began) < time.Second {
			return &types.ClientStatus{State: "downloading"}, nil
		}
		return &types.ClientStatus{State: "launching"}, nil
	}
	if !tr.WatchClient("timeout", "Steam", func() int { return 0 }, time.Second, WithClientStatus(status)) {
		t.Fatal("WatchClient refused")
	}
	if err := tr.Stop("timeout", false); err != nil {
		t.Fatal(err)
	}
	// The first look counts for a whole poll: the stop cut it short.
	rec.waitState(t, "stopped", 30*time.Second)
	if took := time.Since(began); took > 2*time.Second+tr.pollEvery+time.Second {
		t.Errorf("the launch was given up %v after its start, want its 1s of time and the 1s the client was busy", took)
	}
}

// A client that is busy during a stop keeps its launch for as long as it is,
// however long each look takes.
func TestStopWaitsForABusyClient(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.pollEvery = stopPoll
	began := time.Now()
	status := func(time.Time) (*types.ClientStatus, error) {
		time.Sleep(stopPoll)
		if time.Since(began) < 3*time.Second {
			return &types.ClientStatus{State: "downloading"}, nil
		}
		return &types.ClientStatus{State: "launching"}, nil
	}
	if !tr.WatchClient("update", "Steam", func() int { return 0 }, time.Second, WithClientStatus(status)) {
		t.Fatal("WatchClient refused")
	}
	if err := tr.Stop("update", false); err != nil {
		t.Fatal(err)
	}
	rec.waitState(t, "stopped", 30*time.Second)
	if took := time.Since(began); took < 3500*time.Millisecond || took > 6*time.Second {
		t.Errorf("the launch was given up %v after its start, want its 1s of time and the 3s the client was busy", took)
	}
}

// A stop that lands while a launch says it starts comes after it.
func TestStopFollowsTheFirstStarting(t *testing.T) {
	starting, stopping := make(chan struct{}), make(chan struct{})
	events := make(chan string, 8)
	tr := NewTracker(func(e types.SessionEvent) {
		switch e.State {
		case "starting":
			close(starting)
			select {
			case <-stopping: // overtaken
			case <-time.After(200 * time.Millisecond):
			}
		case "stopping":
			defer close(stopping)
		}
		events <- e.State
	})
	go func() {
		<-starting
		_ = tr.Stop("first", false)
	}()
	if !tr.WatchClient("first", "Steam", func() int { return 0 }, 100*time.Millisecond) {
		t.Fatal("WatchClient refused")
	}
	for _, want := range []string{"starting", "stopping", "stopped"} {
		if got := <-events; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

// Once a launch is no longer tracked, its last event is all that comes: an
// offer due at the same moment is dropped.
func TestNoOfferOnceTheLaunchIsCleared(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	e := tr.tryClaim("over", nil)
	tr.clearEntry("over", e)
	tr.offerForce(e, 0, true, types.Notice{})
	if len(rec.ch) != 0 {
		t.Errorf("%+v came after the end", <-rec.ch)
	}
}

// clientGameRun starts a stand-in for an isolated client run: a root process
// (the namespace's), a client, and the game, started by the root like Wine's
// orphans are by the namespace's init. The programs are copies of the shell
// named like Windows ones, so they show in /proc as Wine's do. The client says
// the game ended (find's status) that long after it is gone, or never, then syncs. The
// root takes everything down with it on SIGTERM, like the namespace. A
// game that saves does it on SIGTERM, which stands in for WM_CLOSE here.
type clientGameRun struct {
	root, client, game int
	launcher           int    // the game's other program
	dir, games         string // the client's folder, and the game's in it
	saved, synced      string // files the game and the client write
	find               func() int
	unfollowed         func() bool   // the plugin that reports for the client is gone
	plays              time.Duration // how long the session runs before the stop
	forced             bool          // a forced stop follows the plain one
	quits              bool          // the game's other program quits with it
	closing            time.Duration // how long asking the game to close takes
	appears            time.Duration // how long after the stop the game is seen; 0 is before it
}

// never is a client that doesn't report its game's end.
const never = -1

func startClientGameRun(t *testing.T, gameScript string, reports time.Duration) clientGameRun {
	t.Helper()
	sh, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	shell, err := os.ReadFile(sh)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := clientGameRun{dir: filepath.Join(dir, "client"), games: filepath.Join(dir, "client", "games", "My Game"),
		saved: filepath.Join(dir, "saved"), synced: filepath.Join(dir, "synced")}
	if err := os.MkdirAll(r.games, 0o755); err != nil {
		t.Fatal(err)
	}
	upc := filepath.Join(dir, "client", "upc.exe")
	helper := filepath.Join(dir, "client", "Helper.exe")
	program := filepath.Join(r.games, "Game.exe")
	theirName := filepath.Join(r.games, "helper.exe")         // the client has one too
	outside := filepath.Join(dir, "Common Files", "Game.exe") // the game's, elsewhere
	if err := os.MkdirAll(filepath.Dir(outside), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, exe := range []string{upc, helper, program, theirName, outside} {
		if err := os.WriteFile(exe, shell, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ended := filepath.Join(dir, "ended")
	wait := "while :; do sleep 0.05; done"
	watch := "while kill -0 $(cat " + dir + "/game.pid) 2>/dev/null; do sleep 0.05; done; sleep " + fmt.Sprint(reports.Seconds()) + "; echo y > " + ended + "; sleep 0.3; echo y > " + r.synced + "; "
	if reports == never {
		watch = ""
	}
	script := filepath.Join(dir, "run.sh")
	body := "'" + program + "' -c \"echo \\$\\$ > " + dir + "/game.pid; " + strings.ReplaceAll(gameScript, "$SAVED", r.saved) + "; " + wait + "\" &\n" +
		"'" + theirName + "' -c 'echo $$ > " + dir + "/launcher.pid; trap \"exit 0\" TERM; " + wait + "' &\n" +
		"'" + helper + "' -c '" + wait + "' &\n" +
		"'" + outside + "' -c '" + wait + "' &\n" +
		"while [ ! -s " + dir + "/game.pid ]; do sleep 0.01; done\n" +
		"'" + upc + "' -c 'echo $$ > " + dir + "/client.pid; " + watch + wait + "' &\n" +
		"wait\n"
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntrap 'kill -9 0' TERM\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r.root = cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() { _ = syscall.Kill(-r.root, syscall.SIGKILL) })
	r.game, r.client = readPid(t, filepath.Join(dir, "game.pid")), readPid(t, filepath.Join(dir, "client.pid"))
	r.launcher = readPid(t, filepath.Join(dir, "launcher.pid"))
	r.find = func() int {
		if _, err := os.Stat(ended); err == nil || !alive(r.root) {
			return 0
		}
		return r.root
	}
	return r
}

// told is a "stopping" event, how long after the stop it came, and what a
// window opened then is told.
type told struct {
	types.SessionEvent
	after time.Duration
	live  []types.SessionEvent
}

// wantOffer checks that a stop first said nothing but that it is at it, then
// offered to force it half way through the grace period, with the note on the
// client, and withdrew both.
func wantOffer(t *testing.T, stopping []told, grace time.Duration) {
	t.Helper()
	if len(stopping) != 3 {
		t.Fatalf("stopping = %+v, want the stop, the offer to force it, and its end", stopping)
	}
	for i, offered := range []bool{false, true, false} {
		if ev := stopping[i]; ev.CanForce != offered || (ev.Code == "session.clientFinishing") != offered {
			t.Errorf("stopping %d = %+v, want the offer and its note: %v", i, ev, offered)
		}
		if live := stopping[i].live; len(live) != 1 || live[0].State != "stopping" || live[0].CanForce != offered {
			t.Errorf("snapshot %d = %+v, want can_force %v", i, live, offered)
		}
	}
	if offer := stopping[1]; offer.after < grace/2 || offer.after >= grace || offer.Params["client"] != "Ubisoft Connect" {
		t.Errorf("offer = %+v, want it to name the client, half the grace period (%v) after the stop", offer, grace)
	}
}

// stopClientGameRun plays, then stops, the run's game, and returns the
// "stopping" events, the names each close asked for, and how long the session
// took to end.
func stopClientGameRun(t *testing.T, r clientGameRun, grace, clientEnd time.Duration) (stopping []told, asked [][]string, took time.Duration) {
	t.Helper()
	rec := newRecorder()
	var mu sync.Mutex
	var began time.Time
	var tr *Tracker
	tr = NewTracker(func(e types.SessionEvent) {
		if e.State == "stopping" {
			mu.Lock()
			stopping = append(stopping, told{e, time.Since(began), tr.Snapshot()})
			mu.Unlock()
		}
		rec.emit(e)
	})
	tr.SetLogDir(t.TempDir())
	tr.grace, tr.clientEnd = grace, clientEnd
	closes := make(chan []string, 4)
	var seen atomic.Bool
	seen.Store(r.appears == 0)
	find := func() int {
		if !seen.Load() {
			return 0
		}
		return r.find()
	}
	if !tr.WatchClient("cg", "Ubisoft Connect", find, time.Minute, WithClientGame(ClientGame{Dir: r.games, ClientDir: r.dir, Client: "Ubisoft Connect", Close: func(programs []string) {
		closes <- programs
		_ = syscall.Kill(r.game, syscall.SIGTERM)
		if r.quits {
			_ = syscall.Kill(r.launcher, syscall.SIGTERM)
		}
		time.Sleep(r.closing)
	}, Unfollowed: func() bool { return r.unfollowed != nil && r.unfollowed() }})) {
		t.Fatal("WatchClient refused")
	}
	if r.appears == 0 {
		rec.waitState(t, "running", 5*time.Second)
	}
	time.Sleep(r.plays)
	time.AfterFunc(r.appears, func() { seen.Store(true) })
	began = time.Now()
	if err := tr.Stop("cg", false); err != nil {
		t.Fatal(err)
	}
	if r.forced {
		select {
		case programs := <-closes: // the plain stop is at it
			asked = append(asked, programs)
		case <-time.After(time.Second): // it finds no game to close
		}
		if err := tr.Stop("cg", true); err != nil {
			t.Fatal(err)
		}
		waitDead(t, r.root, time.Second)
	}
	if ev := rec.waitState(t, "stopped", 15*time.Second); ev.Message != stoppedByUserMsg {
		t.Fatalf("stopped = %+v, want stopped by the user", ev)
	}
	took = time.Since(began)
	for len(closes) > 0 {
		asked = append(asked, <-closes)
	}
	mu.Lock()
	defer mu.Unlock()
	return stopping, asked, took
}

// Stopping the game of a client run closes the game, which saves, and leaves
// the client up to sync (#195). The client is asked nothing, not even by a
// program name the game shares with it; a name it shares with a helper of its
// own in another folder doesn't keep the game from being asked.
func TestStopClosesTheGameNotItsClientRun(t *testing.T) {
	// The client reports the end long after the grace period: the game closed
	// at once, so nothing is left to force (#229).
	r := startClientGameRun(t, "trap 'echo y > $SAVED; exit 0' TERM", 2*time.Second)
	r.quits = true
	stopping, asked, _ := stopClientGameRun(t, r, time.Second, 10*time.Second)
	if len(stopping) != 1 || stopping[0].CanForce || stopping[0].Code != "" {
		t.Errorf("stopping = %+v, want no word of forcing the stop", stopping)
	}
	if len(asked) != 1 || !slices.Equal(asked[0], []string{"Game.exe"}) {
		t.Errorf("asked %v to close, want Game.exe, once", asked)
	}
	if _, err := os.Stat(r.saved); err != nil {
		t.Errorf("the game was killed before it saved: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, err := os.Stat(r.synced); err != nil; _, err = os.Stat(r.synced) {
		if time.Now().After(deadline) {
			t.Fatal("the client never got to sync")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !alive(r.client) || !alive(r.root) {
		t.Fatal("the stop ended the client with the game")
	}
}

func TestClientOrWine(t *testing.T) {
	const client = "/p/drive_c/Program Files (x86)/Ubisoft/Ubisoft Game Launcher"
	for exe, want := range map[string]bool{
		client + "/upc.exe":                                         true,
		client + "/cef/UplayWebCore.exe":                            true,
		"/p/drive_c/windows/system32/services.exe":                  true,
		"/p/drive_c/Windows/explorer.exe":                           true,
		"/opt/GE-Proton/files/lib/wine/x86_64-windows/explorer.exe": true,
		client + " Extras/Game.exe":                                 false,
		"/p/drive_c/Program Files (x86)/Common Files/Anti/Game.exe": false,
		"/mnt/games/Other/Game.exe":                                 false,
	} {
		if got := clientOrWine(exe, client); got != want {
			t.Errorf("clientOrWine(%q) = %v, want %v", exe, got, want)
		}
	}
}

// A game that takes its time to save may be forced meanwhile, until it is
// gone: it isn't killed, and its client reports the end later.
func TestStopOffersToForceAGameSlowToClose(t *testing.T) {
	r := startClientGameRun(t, "trap 'sleep 1.4; echo y > $SAVED; exit 0' TERM", time.Second)
	r.quits = true
	stopping, _, took := stopClientGameRun(t, r, 2*time.Second, 10*time.Second)
	wantOffer(t, stopping, 2*time.Second)
	if gone := stopping[2].after; gone >= 2*time.Second || took-gone < 500*time.Millisecond {
		t.Errorf("the offer ended %v after the stop, the session after %v: want it to end with the game", gone, took)
	}
	if _, err := os.Stat(r.saved); err != nil {
		t.Errorf("the game was killed before it saved: %v", err)
	}
}

// A game that ignores the request is killed after the grace period, alone.
// Forcing the stop is on offer until it is gone, not until its client says so.
func TestStopKillsOnlyTheGameThatStays(t *testing.T) {
	r := startClientGameRun(t, "trap '' TERM", 2*time.Second)
	stopping, _, took := stopClientGameRun(t, r, time.Second, 10*time.Second)
	wantOffer(t, stopping, time.Second)
	if gone := stopping[2].after; gone < time.Second || took-gone < time.Second {
		t.Errorf("the offer ended %v after the stop, the session after %v: want it to end with the game", gone, took)
	}
	waitDead(t, r.game, 2*time.Second)
	if !alive(r.client) || !alive(r.root) {
		t.Fatal("the stop ended the client with the game")
	}
}

// Asking the game's windows to close can take seconds: the offer, its end and
// the kill don't wait for it.
func TestStopKeepsItsTimesWhileTheGameIsAsked(t *testing.T) {
	r := startClientGameRun(t, "trap '' TERM", time.Second)
	r.closing = 1700 * time.Millisecond
	stopping, _, _ := stopClientGameRun(t, r, time.Second, 10*time.Second)
	wantOffer(t, stopping, time.Second)
	if gone := stopping[2].after; gone < time.Second || gone >= r.closing {
		t.Errorf("the game was killed %v after the stop, want 1s", gone)
	}
}

// Once the plugin that follows the client is gone, the run ends with the game:
// the note on offer no longer says that the client goes on.
func TestStopDropsTheNoteOfAnUnfollowedClient(t *testing.T) {
	r := startClientGameRun(t, "trap '' TERM", never)
	var gone atomic.Bool
	r.unfollowed = gone.Load
	time.AfterFunc(1500*time.Millisecond, func() { gone.Store(true) })
	stopping, _, _ := stopClientGameRun(t, r, 2*time.Second, time.Hour)
	if len(stopping) != 4 {
		t.Fatalf("stopping = %+v, want the stop, the offer, the offer without its note, and its end", stopping)
	}
	if with, without := stopping[1], stopping[2]; with.Code != "session.clientFinishing" || !without.CanForce || without.Code != "" || without.Message != "" {
		t.Errorf("offers = %+v, then %+v, want the note gone from the second", with, without)
	}
}

// A game the user quit before pressing Stop has no process left, and its
// client is about to say so: the stop waits for that and touches nothing. The
// client says it 3 s after the stop, between two of the session's usual looks:
// the last one before the stop gives up is 2.5 s after it.
func TestStopWaitsForTheEndOfAGameAlreadyGone(t *testing.T) {
	r := startClientGameRun(t, ":", 4500*time.Millisecond)
	r.plays = 1500 * time.Millisecond
	for _, pid := range []int{r.game, r.launcher} {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		waitDead(t, pid, 2*time.Second)
	}
	stopping, asked, _ := stopClientGameRun(t, r, 300*time.Millisecond, time.Hour)
	if len(asked) != 0 || len(stopping) != 1 || stopping[0].CanForce {
		t.Errorf("stopping = %+v, asked %v to close; want nothing to close", stopping, asked)
	}
	if !alive(r.client) || !alive(r.root) {
		t.Fatal("the stop ended the client that was syncing the saves")
	}
}

// A client that doesn't report its game's end is ended with its run once it had
// the time to, and so is a run where no process is the game's: nothing else
// would stop the game.
func TestStopEndsTheRunOfADeafClient(t *testing.T) {
	r := startClientGameRun(t, "trap '' TERM", never)
	// Longer than the tracker takes to see the run gone.
	stopping, asked, took := stopClientGameRun(t, r, time.Second, 3*time.Second)
	if len(asked) != 1 || !slices.Equal(asked[0], []string{"Game.exe"}) {
		t.Errorf("asked %v to close; want Game.exe, once", asked)
	}
	wantOffer(t, stopping, time.Second)
	if took < 4*time.Second {
		t.Errorf("the run was ended %v after the stop, before the client had its time to report", took)
	}
	waitDead(t, r.client, 2*time.Second)
	waitDead(t, r.root, 2*time.Second)

	r = startClientGameRun(t, "trap '' TERM", never)
	r.games = t.TempDir()
	stopping, asked, took = stopClientGameRun(t, r, 300*time.Millisecond, time.Hour)
	if len(asked) != 0 || len(stopping) != 2 || !stopping[1].CanForce || stopping[1].Code != "" {
		t.Errorf("stopping = %+v, asked %v to close; want a plain stop of the run, that may be forced", stopping, asked)
	}
	if took < noGameWait {
		t.Errorf("the run was ended %v after the stop, want %v for the client to report", took, noGameWait)
	}
	waitDead(t, r.game, 2*time.Second)
	waitDead(t, r.client, 2*time.Second)
}

// A forced stop ends the run at once, whatever the plain one waits for: the
// game to close, or the client's report of a game with no process.
func TestForcedStopCutsThroughTheGameStop(t *testing.T) {
	for _, playing := range []bool{true, false} {
		r := startClientGameRun(t, "trap '' TERM", never)
		r.forced = true
		if !playing {
			r.games = t.TempDir()
		}
		_, asked, took := stopClientGameRun(t, r, time.Hour, time.Hour)
		closedGame := len(asked) == 1 && slices.Equal(asked[0], []string{"Game.exe"})
		if closedGame != playing || (!playing && len(asked) > 0) || took >= noGameWait {
			t.Errorf("game running %v: asked %v to close, ended after %v", playing, asked, took)
		}
		waitDead(t, r.client, time.Second)
	}
}

// Nobody would report the end of a game whose plugin is gone: once the stop
// closed the game, the run ends without waiting for a report, and the user
// isn't told that the client goes on.
func TestStopEndsAnUnfollowedRunOnceTheGameClosed(t *testing.T) {
	r := startClientGameRun(t, "trap 'echo y > $SAVED; exit 0' TERM", never)
	r.unfollowed, r.quits = func() bool { return true }, true
	stopping, asked, _ := stopClientGameRun(t, r, time.Second, time.Hour)
	if len(asked) != 1 || len(stopping) != 1 || stopping[0].Code != "" {
		t.Errorf("stopping = %+v, asked %v to close; want one close and no word of the client", stopping, asked)
	}
	if _, err := os.Stat(r.saved); err != nil {
		t.Errorf("the game was killed before it saved: %v", err)
	}
	waitDead(t, r.root, 2*time.Second)
}

// A launch the tracker gives up on takes its client run with it: at the
// start timeout, and once the client went idle without starting the game,
// whose last word is then the reason.
func TestGivingUpEndsTheClientRun(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		timeout    time.Duration
		states     []types.ClientStatus
	}{
		{"start timeout", "never started the game", 50 * time.Millisecond, []types.ClientStatus{{State: "launching"}}},
		{"idle", "The game didn't start", time.Hour,
			[]types.ClientStatus{{State: "updating"}, {State: "idle", Label: "The game didn't start"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := newRecorder()
			tr := NewTracker(rec.emit)
			tr.pollEvery, tr.idleGrace = 10*time.Millisecond, 50*time.Millisecond
			polls := 0
			status := func(time.Time) (*types.ClientStatus, error) {
				st := tc.states[min(polls, len(tc.states)-1)]
				polls++
				return &st, nil
			}
			gaveUp := make(chan struct{}, 4)
			if !tr.WatchClient("g11", "Ubisoft Connect", func() int { return 0 }, tc.timeout, WithClientStatus(status),
				WithClientRun(make(chan struct{}), func(bool) { t.Error("the run was ended like a stop by the user") }, func() { gaveUp <- struct{}{} })) {
				t.Fatal("WatchClient refused")
			}
			if ev := rec.waitState(t, "failed", 5*time.Second); !strings.Contains(ev.Message, tc.want) {
				t.Fatalf("failed = %+v, want %q", ev, tc.want)
			}
			select {
			case <-gaveUp:
			case <-time.After(5 * time.Second):
				t.Fatal("the tracker gave up and left the client run alive")
			}
		})
	}
}

func TestWatchClientIdleWithoutWorkUsesOriginalTimeout(t *testing.T) {
	events := make(chan types.SessionEvent, 8)
	tr := NewTracker(func(e types.SessionEvent) { events <- e })
	status := func(time.Time) (*types.ClientStatus, error) { return &types.ClientStatus{State: "idle"}, nil }
	if !tr.WatchClient("g-idle", "Steam", func() int { return 0 }, 100*time.Millisecond, WithClientStatus(status)) {
		t.Fatal("WatchClient refused")
	}
	for {
		select {
		case e := <-events:
			if e.State == "failed" {
				if !strings.Contains(e.Message, "never started the game") {
					t.Fatalf("failure message = %q", e.Message)
				}
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatal("idle client status did not fail promptly")
		}
	}
}

func TestWatchClientBusyStatusExtendsStartTimeout(t *testing.T) {
	events := make(chan types.SessionEvent, 8)
	tr := NewTracker(func(e types.SessionEvent) { events <- e })
	foundAt := time.Now().Add(time.Second)
	found := false
	status := func(time.Time) (*types.ClientStatus, error) { return &types.ClientStatus{State: "updating"}, nil }
	if !tr.WatchClient("g-busy", "Steam", func() int {
		if found {
			found = false
			return 0
		}
		if time.Now().After(foundAt) {
			found = true
			return 42
		}
		return 0
	}, 100*time.Millisecond, WithClientStatus(status)) {
		t.Fatal("WatchClient refused")
	}
	for {
		select {
		case e := <-events:
			if e.State == "failed" {
				t.Fatalf("busy launch timed out: %s", e.Message)
			}
			if e.State == "running" {
				return
			}
		case <-time.After(4 * time.Second):
			t.Fatal("busy launch did not reach running")
		}
	}
}

// savingScript is a game that saves for a moment when asked to quit. ready
// appears once it handles SIGTERM, saved once it has finished.
func savingScript(t *testing.T) (script, ready, saved string) {
	t.Helper()
	dir := t.TempDir()
	script, ready, saved = filepath.Join(dir, "game.sh"), filepath.Join(dir, "ready.pid"), filepath.Join(dir, "saved")
	body := "#!/bin/sh\ntrap 'sleep 0.2; echo ok > " + saved + "; exit 0' TERM\necho $$ > " + ready + "\nwhile :; do sleep 0.1; done\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, ready, saved
}

// Quitting Platypus gives every game the same chance to save as Stop, all at
// once: SIGTERM, the grace period, then SIGKILL for those that remain.
func TestStopAllLetsGamesSaveThenKills(t *testing.T) {
	tr := NewTracker(func(types.SessionEvent) {})
	tr.SetLogDir(t.TempDir())
	tr.grace = 1500 * time.Millisecond

	var pids []int
	start := func(id, script, pidFile string, opts ...StartOption) {
		t.Helper()
		pid, err := tr.StartDirect(id, exec.Command("/bin/sh", script), "game.sh", nil, opts...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tr.Stop(id, true) })
		pids = append(pids, pid, readPid(t, pidFile))
	}
	script, ready, saved := savingScript(t)
	start("saves", script, ready)
	for _, id := range []string{"stubborn1", "stubborn2"} {
		script, pidFile := stubbornScript(t)
		// A stop hook that hangs must not hold the SIGKILL back.
		start(id, script, pidFile, WithStopHook(func(force bool) {
			if !force {
				time.Sleep(10 * time.Second)
			}
		}))
	}

	began := time.Now()
	tr.StopAll()
	took := time.Since(began)
	if _, err := os.Stat(saved); err != nil {
		t.Errorf("the game was killed before it could save: %v", err)
	}
	if took < tr.grace || took > 2*tr.grace {
		t.Errorf("StopAll took %v, want one grace period (%v) for all games together", took, tr.grace)
	}
	for _, pid := range pids {
		if alive(pid) {
			t.Errorf("pid %d outlived StopAll", pid)
		}
	}
}

// Nothing waits once the games are gone, and a game its store client owns
// keeps running.
func TestStopAllReturnsEarlyAndLeavesClientGames(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.SetLogDir(t.TempDir())
	tr.grace = 20 * time.Second

	game := exec.Command("sleep", "30")
	if err := game.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = game.Wait() }()
	defer func() { _ = game.Process.Kill() }()
	pid := game.Process.Pid
	if !tr.WatchClient("client", "Steam", func() int {
		if alive(pid) {
			return pid
		}
		return 0
	}, time.Minute) {
		t.Fatal("WatchClient refused")
	}
	rec.waitState(t, "running", 5*time.Second)

	script, ready, saved := savingScript(t)
	if _, err := tr.StartDirect("saves", exec.Command("/bin/sh", script), "game.sh", nil); err != nil {
		t.Fatal(err)
	}
	readPid(t, ready)

	began := time.Now()
	tr.StopAll()
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("StopAll took %v with every game already gone", took)
	}
	if _, err := os.Stat(saved); err != nil {
		t.Errorf("the game was killed before it could save: %v", err)
	}
	if !alive(pid) || !tr.Running("client") {
		t.Error("the store client's game must keep running")
	}
}
