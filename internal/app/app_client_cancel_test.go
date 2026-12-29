//go:build !windows

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/clientns"
	"platypus/internal/jobs"
	"platypus/internal/stores"
	"platypus/internal/types"
)

// Client-run checks and the order of a cancel (protocol 1.29), with echo as
// the plugin and a shell script as its client.

// wineClientVerifyManifest is wineClientIsolationManifest speaking protocol
// 1.29, with the verify capability.
var wineClientVerifyManifest = strings.NewReplacer(
	`"1.26"`, `"1.26","1.27","1.28","1.29"`, `"discard"`, `"discard","verify"`).Replace(wineClientIsolationManifest)

// quittingClient is an isolated client that quits, a moment after it is asked
// to, only when its plugin asks (echo writes the file quit on job.cancel): it
// writes saved then. One that is stopped writes killed.
type quittingClient struct{ quit, saved, killed string }

func newQuittingClient(t *testing.T) quittingClient {
	dir := t.TempDir()
	return quittingClient{filepath.Join(dir, "quit"), filepath.Join(dir, "saved"), filepath.Join(dir, "killed")}
}

func (c quittingClient) script() string {
	return "trap 'echo y > " + c.killed + "; exit 143' TERM; until [ -e " + c.quit + " ]; do sleep 0.02; done; " +
		"rm " + c.quit + "; sleep 0.4; echo y > " + c.saved
}

func (c quittingClient) ended() string {
	out := ""
	for name, file := range map[string]string{"saved": c.saved, "killed": c.killed} {
		if _, err := os.Stat(file); err == nil {
			out += name
		}
		_ = os.Remove(file)
	}
	return out
}

func quittingEnv(t *testing.T, manifest, isolation string, c quittingClient) *fixturesEnv {
	t.Helper()
	var checks atomic.Int32
	return isolationEnv(t, manifest, map[string]string{"ECHO_ISOLATION": isolation, "ECHO_CLIENT_RUN": "1",
		"ECHO_CLIENT_RUN_HOLD": "1", "ECHO_CLIENT_RUN_QUIT": c.quit}, nil, &checks)
}

// pausedRun starts a client run for an install and pauses the job once the run
// is up.
func pausedRun(t *testing.T, e *fixturesEnv, runs <-chan *exec.Cmd) (types.Job, *exec.Cmd) {
	t.Helper()
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	run := <-runs
	time.Sleep(200 * time.Millisecond) // the shell sets its trap
	// Before the pause already: a job that gets its turn between the pause and
	// the plugin hearing of it finds the source held.
	if waits, why := e.a.jobWaits(types.Job{Source: "echo"}); !waits || why == nil || why.Code != "client.finishing" {
		t.Errorf("another job beside a client command waits = %v (%+v), want it held, with why", waits, why)
	}
	if err := e.a.PauseJob(j.ID); err != nil {
		t.Fatalf("PauseJob: %v", err)
	}
	return j, run
}

// wantQueued checks the jobs stay queued for a moment.
func wantQueued(t *testing.T, e *fixturesEnv, why string, ids ...string) {
	t.Helper()
	time.Sleep(200 * time.Millisecond)
	for _, id := range ids {
		if got := jobNow(e, id); got.State != jobs.StateQueued {
			t.Fatalf("%s: job is %s %q, want it waiting", why, got.State, got.Error)
		}
	}
}

func nextRun(t *testing.T, e *fixturesEnv, runs <-chan *exec.Cmd, id string) *exec.Cmd {
	t.Helper()
	select {
	case run := <-runs:
		return run
	case <-time.After(10 * time.Second):
		t.Fatalf("the job never ran its client: %+v", jobNow(e, id))
		return nil
	}
}

// A pause lets the plugin quit its client before anything is stopped. The
// same job, resumed at once, waits for it with the plugin's other jobs, and
// then runs its client again.
func TestPauseLetsTheClientQuit(t *testing.T) {
	c := newQuittingClient(t)
	e := quittingEnv(t, wineClientVerifyManifest, echoIsolation, c)
	runs := directRuns(t, e, c.script())
	setupEchoClient(t, e)
	j, first := pausedRun(t, e, runs)
	if err := e.a.ResumeJob(j.ID); err != nil {
		t.Fatal(err)
	}
	slow := tinyInstallGame()
	slow.ID, slow.StoreAppID, slow.Title = stores.GameID("echo", "slow"), "slow", "Echo Slow"
	other, err := e.a.InstallGame(slow)
	if err != nil {
		t.Fatal(err)
	}
	wantQueued(t, e, "while the client quits", j.ID, other.ID)
	if !gone(first.Process.Pid) {
		t.Fatal("the paused job's client still runs")
	}
	if ended := c.ended(); ended != "saved" {
		t.Fatalf("the paused job's client ended %q, want it to quit by itself", ended)
	}
	second := nextRun(t, e, runs, j.ID)
	time.Sleep(200 * time.Millisecond)
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	if !gone(second.Process.Pid) {
		t.Fatal("the canceled job's client still runs")
	}
	if ended := c.ended(); ended != "saved" {
		t.Fatalf("the canceled job's client ended %q, want it to quit by itself", ended)
	}
	if got := jobNow(e, j.ID); got.State != jobs.StateCanceled {
		t.Fatalf("job = %s %q, want canceled", got.State, got.Error)
	}
	nextRun(t, e, runs, other.ID)
}

// A run is over once its plugin heard so: it refuses a start before that. The
// notification can come a while after the client's exit.
func TestResumeWaitsForTheRunToClose(t *testing.T) {
	c := newQuittingClient(t)
	e := quittingEnv(t, wineClientVerifyManifest, echoIsolation, c)
	runs := directRuns(t, e, c.script())
	start, closes := e.a.isolatedStart, make(chan func(), 4)
	e.a.isolatedStart = func(cmd *exec.Cmd, o clientns.Options) (*clientns.Box, error) {
		closes <- o.OnClosed
		o.OnClosed = nil
		return start(cmd, o)
	}
	setupEchoClient(t, e)
	j, first := pausedRun(t, e, runs)
	if !gone(first.Process.Pid) {
		t.Fatal("the paused job's client still runs")
	}
	if err := e.a.ResumeJob(j.ID); err != nil {
		t.Fatal(err)
	}
	wantQueued(t, e, "before the run closed", j.ID)
	(<-closes)()
	nextRun(t, e, runs, j.ID)
	seen := bridgeSeen(t, e)
	if n := len(seen); n < 2 || !strings.Contains(string(seen[n-2].Params), "closed") || !strings.Contains(string(seen[n-1].Params), "started") {
		t.Errorf("the plugin heard %v, want the first run closed before the second started", seen)
	}
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	(<-closes)()
}

// A start that finds the job's last command still there is put back in the
// queue, never taken for started.
func TestStartBesideItsLastRunIsHeld(t *testing.T) {
	e := clientRunEnv(t, nil)
	hold, err := e.a.clientRunBegin("again", "echo", jobs.KindInstall, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer e.a.clientRunEnd("again", hold)
	if err := e.a.startInstallLike(t.Context(), types.Job{ID: "again", Source: "echo", Kind: jobs.KindInstall}, nil); !errors.Is(err, jobs.ErrHeld) {
		t.Fatalf("start = %v, want it held", err)
	}
}

// While a client quits, only its own store's jobs wait: the cancel returns at
// once, and another store's job starts.
func TestCancelHoldsNoOtherStore(t *testing.T) {
	c := newQuittingClient(t)
	client := c
	client.quit += "-never"
	e := quittingEnv(t, wineClientVerifyManifest, echoIsolation, c)
	e.a.clientQuitWait = 3 * time.Second
	runs := directRuns(t, e, client.script())
	setupEchoClient(t, e)
	dir := filepath.Join(e.root, "plugins")
	mustDir(t, filepath.Join(dir, "other", "bin"))
	mustWrite(t, filepath.Join(dir, "other", "bin", "platypus-echo-app"), mustRead(t, filepath.Join(dir, "echo", "bin", "platypus-echo-app")), 0o755)
	mustWrite(t, filepath.Join(dir, "other", "plugin.json"), []byte(strings.Replace(wineClientVerifyManifest, `"id":"echo"`, `"id":"other"`, 1)), 0o644)
	if _, err := e.a.plugins.Discover(); err != nil {
		t.Fatal(err)
	}
	if err := e.a.plugins.Approve("other"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, run := pausedRun(t, e, runs)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the pause took %v, want it back while the client quits", took)
	}
	j, err := e.a.jobs.Add(jobs.KindInstall, "other", "p.other.tiny", "tiny", "Tiny", filepath.Join(e.root, "Games", "other"))
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(2 * time.Second); jobNow(e, j.ID).Starts == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("another store's job waits for the client that quits")
		}
	}
	if syscall.Kill(run.Process.Pid, 0) != nil {
		t.Fatal("the client was gone already: the test shows nothing")
	}
	if !gone(run.Process.Pid) || c.ended() != "killed" {
		t.Error("the client that doesn't quit wasn't stopped")
	}
}

// What the plugin can't end is stopped: a client that doesn't quit once the
// wait is over, and a command with no bridge to quit it through at once. A
// plugin below 1.29 keeps the order it knows, the stop first.
func TestCancelStopsTheClient(t *testing.T) {
	for _, tc := range []struct {
		name, manifest, isolation string
		wait, least, most         time.Duration
		deaf                      bool
	}{
		{"client that doesn't quit", wineClientVerifyManifest, echoIsolation, 700 * time.Millisecond, 700 * time.Millisecond, 8 * time.Second, true},
		{"no bridge", wineClientVerifyManifest, `{"network":"private"}`, time.Minute, 0, 8 * time.Second, false},
		{"plugin below 1.29", wineClientIsolationManifest, echoIsolation, time.Minute, 0, 8 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newQuittingClient(t)
			client := c
			if tc.deaf {
				client.quit += "-never"
			}
			e := quittingEnv(t, tc.manifest, tc.isolation, c)
			e.a.clientQuitWait = tc.wait
			runs := directRuns(t, e, client.script())
			setupEchoClient(t, e)
			start := time.Now()
			_, run := pausedRun(t, e, runs)
			if !gone(run.Process.Pid) {
				t.Fatal("the client still runs")
			}
			if took := time.Since(start); took < tc.least || took > tc.most {
				t.Errorf("the client went after %v, want %v to %v", took, tc.least, tc.most)
			}
			if ended := c.ended(); ended != "killed" {
				t.Errorf("the client ended %q, want it stopped", ended)
			}
			if _, err := os.Stat(c.quit); err != nil {
				t.Errorf("the plugin wasn't told of the cancel: %v", err)
			}
		})
	}
}

// The shutdown waits for a cancel from the moment it asks the plugin, which can
// take its time to answer.
func TestShutdownWaitsForACancelUnderWay(t *testing.T) {
	c := newQuittingClient(t)
	e := quittingEnv(t, wineClientVerifyManifest, echoIsolation, c)
	runs := directRuns(t, e, c.script())
	setupEchoClient(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	<-runs
	var pid int
	if err := e.a.plugins.Call(t.Context(), "echo", "pid", nil, &pid); err != nil {
		t.Fatal(err)
	}
	_ = syscall.Kill(pid, syscall.SIGSTOP)
	defer func() { _ = syscall.Kill(pid, syscall.SIGCONT) }()
	canceled, waited := make(chan error, 1), make(chan struct{})
	go func() { canceled <- e.a.CancelJob(j.ID) }()
	time.Sleep(200 * time.Millisecond)                   // job.cancel is on its way
	go func() { e.a.waitClientQuits(); close(waited) }() // as the shutdown does
	select {
	case <-waited:
		t.Fatal("nothing waits for a cancel the plugin still has to answer")
	case <-time.After(300 * time.Millisecond):
	}
	_ = syscall.Kill(pid, syscall.SIGCONT)
	if err := <-canceled; err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	<-waited
	if e.a.clientRuns.active(j.ID) {
		t.Error("the canceled job's client still runs")
	}
}

// Closing the app doesn't wait for a client that quits: it is stopped.
func TestShutdownStopsAQuittingClient(t *testing.T) {
	c := newQuittingClient(t)
	client := c
	client.quit += "-never"
	e := quittingEnv(t, wineClientVerifyManifest, echoIsolation, c)
	e.a.clientQuitWait = time.Minute
	e.a.running, e.a.stop = context.WithCancel(context.Background())
	runs := directRuns(t, e, client.script())
	setupEchoClient(t, e)
	_, run := pausedRun(t, e, runs)
	start := time.Now()
	e.a.shutdown(context.Background())
	if syscall.Kill(run.Process.Pid, 0) == nil || time.Since(start) > 10*time.Second {
		t.Errorf("the shutdown took %v and left the client up, or waited for it", time.Since(start))
	}
	if e.a.quitBegins() {
		t.Error("a cancel after the shutdown's wait would outlive it")
	}
}

// An automatic update waits while the store's client is up for another game,
// until its run closed: failed instead, it would sit out six hours. One the
// user asks for is still told why it can't start.
func TestAutomaticUpdateWaitsForTheClient(t *testing.T) {
	var checks atomic.Int32
	status := filepath.Join(t.TempDir(), "status")
	mustWrite(t, status, []byte("updating"), 0o644)
	e := isolationEnv(t, wineClientVerifyManifest, map[string]string{"ECHO_NO_FIND": "1", "ECHO_CLIENT_STATUS_FILE": status,
		"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_HOLD": "1"}, nil, &checks)
	runs := directRuns(t, e, "")
	setupEchoClient(t, e)
	if _, err := e.a.LaunchGame(wineGame()); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	run := <-runs
	mustWrite(t, status, []byte("running"), 0o644)
	waitSessionState(t, e, wineGame().ID, "running")

	dir := filepath.Join(e.root, "Games", "echo")
	auto, err := e.a.jobs.AddAuto("echo", stores.GameID("echo", "tiny"), "tiny", "Echo Tiny", dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantQueued(t, e, "while another game of the store runs", auto.ID)
	asked, err := e.a.jobs.Add(jobs.KindUpdate, "echo", stores.GameID("echo", "slow"), "slow", "Echo Slow", dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.waitJob(t, asked.ID, jobs.StateFailed); got.ErrorCode != "client.gameRunning" {
		t.Errorf("the user's own update = %q (%s), want why it can't start", got.Error, got.ErrorCode)
	}
	mustWrite(t, status, []byte("idle"), 0o644)
	waitSessionState(t, e, wineGame().ID, "stopped")
	wantQueued(t, e, "while the client still syncs", auto.ID)
	_ = syscall.Kill(-run.Process.Pid, syscall.SIGKILL)
	nextRun(t, e, runs, auto.ID)
}

// A visible client left open after its job ended holds the plugin's next jobs
// until the user quits it, and the notice says so. While its job runs, or when
// the client is hidden, there is nothing for the user to do.
func TestJobBehindAClientLeftOpen(t *testing.T) {
	for _, visible := range []bool{true, false} {
		env := map[string]string{"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_DONE_MS": "600"}
		if !visible {
			env["ECHO_ISOLATION"] = echoIsolation
		}
		var checks atomic.Int32
		e := fixturesAppWith(t, env, wineClientVerifyManifest, true)
		e.a.isolationCheck = func() error { checks.Add(1); return nil }
		directRuns(t, e, "")
		setupEchoClient(t, e)
		first, err := e.a.InstallGame(tinyInstallGame())
		if err != nil {
			t.Fatal(err)
		}
		waitRunning(t, e, first.ID)
		next, err := e.a.jobs.Add(jobs.KindInstall, "echo", stores.GameID("echo", "slow"), "slow", "Echo Slow", filepath.Join(e.root, "Games", "echo"))
		if err != nil {
			t.Fatal(err)
		}
		for !e.a.clientRunHolding("echo") {
			time.Sleep(5 * time.Millisecond)
		}
		if why := jobNow(e, next.ID).Waiting; why == nil || why.Code != "client.finishing" {
			t.Errorf("visible %v: waiting while the first job runs = %+v, want client.finishing", visible, why)
		}
		e.waitJob(t, first.ID, jobs.StateDone)
		time.Sleep(100 * time.Millisecond)
		want := map[bool]string{true: "client.quitFirst", false: "client.finishing"}[visible]
		if got := jobNow(e, next.ID); got.State != jobs.StateQueued || got.Waiting == nil || got.Waiting.Code != want || got.Waiting.Params["client"] != "Echo" {
			t.Errorf("visible %v: waiting behind the client left open = %s %+v, want %s", visible, got.State, got.Waiting, want)
		}
	}
}

// What a launch's client run learnt (that the game needs an update first, say)
// shows once the run closed: the store is listed again.
func TestLaunchRunEndListsTheStoreAgain(t *testing.T) {
	var checks atomic.Int32
	status := filepath.Join(t.TempDir(), "status")
	mustWrite(t, status, []byte("updating"), 0o644)
	e := isolationEnv(t, wineClientVerifyManifest, map[string]string{"ECHO_NO_FIND": "1", "ECHO_CLIENT_STATUS_FILE": status}, nil, &checks)
	host := &diskHost{}
	e.a.host = host
	runs := directRuns(t, e, "")
	setupEchoClient(t, e)
	due := func() bool {
		lib, err := e.a.GetLibrary()
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(lib.Games, func(g types.Game) bool { return g.StoreAppID == "tiny" && g.UpdateAvailable })
	}
	if _, err := e.a.LaunchGame(wineGame()); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	run := <-runs
	due() // cached from here
	if err := e.a.plugins.Call(t.Context(), "echo", "game.install", map[string]any{"id": "tiny", "jobId": "behind",
		"installDir": filepath.Join(e.root, "Games", "echo"), "target": map[string]string{"build": "b200"}}, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // echo installs it, an update behind
	if due() {
		t.Fatal("the library was listed again before the run ended")
	}
	told := host.count()
	_ = syscall.Kill(-run.Process.Pid, syscall.SIGKILL)
	for end := time.Now().Add(10 * time.Second); host.count() == told; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the UI wasn't told to read the store again")
		}
	}
	if !due() {
		t.Error("the update the run learnt of doesn't show")
	}
}

// A canceled or paused job's run may have learnt what the library shows (a
// repair cut short leaves an update to do): the store is listed again once it
// closed. A plain check changes nothing there, nor does a store whose list
// needs no client.
func TestCanceledJobListsTheStoreAgain(t *testing.T) {
	c := newQuittingClient(t)
	file := filepath.Join(t.TempDir(), "library")
	mustWrite(t, file, []byte(fmt.Sprint(time.Now().Unix())), 0o644)
	for _, reads := range []bool{true, false} {
		var checks atomic.Int32
		env := map[string]string{"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_DONE_MS": "1000", "ECHO_CLIENT_RUN_QUIT": c.quit}
		if reads {
			env["ECHO_REFRESH_FILE"] = file
		}
		e := isolationEnv(t, wineClientVerifyManifest, env, nil, &checks)
		host := &diskHost{}
		e.a.host = host
		runs := directRuns(t, e, c.script())
		setupEchoClient(t, e)
		j, err := e.a.InstallGame(tinyInstallGame())
		if err != nil {
			t.Fatal(err)
		}
		run := <-runs
		e.waitJob(t, j.ID, jobs.StateDone)
		_ = syscall.Kill(-run.Process.Pid, syscall.SIGKILL)

		id, dir := stores.GameID("echo", "tiny"), filepath.Join(e.root, "Games", "echo", "tiny")
		listings := func() int {
			if _, err := e.a.GetLibrary(); err != nil {
				t.Fatal(err)
			}
			e.a.autoChecks.Wait()
			var calls map[string]int
			if err := e.a.plugins.Call(t.Context(), "echo", "calls", nil, &calls); err != nil {
				t.Fatal(err)
			}
			return calls["library.list"]
		}
		for _, tc := range []struct {
			name  string
			add   func() (types.Job, error)
			end   func(string) error
			again bool
		}{
			{"canceled repair", func() (types.Job, error) { return e.a.jobs.AddVerify("echo", id, "tiny", "Tiny", dir, true) }, e.a.CancelJob, reads},
			{"canceled check", func() (types.Job, error) { return e.a.jobs.AddVerify("echo", id, "tiny", "Tiny", dir, false) }, e.a.CancelJob, false},
			{"paused update", func() (types.Job, error) { return e.a.jobs.Add(jobs.KindUpdate, "echo", id, "tiny", "Tiny", dir) }, e.a.PauseJob, reads},
		} {
			j, err := tc.add()
			if err != nil {
				t.Fatal(err)
			}
			nextRun(t, e, runs, j.ID)
			time.Sleep(200 * time.Millisecond) // the shell sets its trap
			before, told := listings(), host.count()
			if err := tc.end(j.ID); err != nil {
				t.Fatal(err)
			}
			for end := time.Now().Add(10 * time.Second); e.a.clientRunHolding("echo") || e.a.bridges.open("echo", true); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("%s: its run never closed", tc.name)
				}
			}
			time.Sleep(100 * time.Millisecond)
			if again := listings() > before; again != tc.again {
				t.Errorf("client reads the library %v, %s: listed again = %v, want %v", reads, tc.name, again, tc.again)
			}
			if tc.again && host.count() == told {
				t.Errorf("%s: the UI wasn't told to read the store again", tc.name)
			}
		}
	}
}

func installedTiny(t *testing.T, e *fixturesEnv) types.Game {
	t.Helper()
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	e.waitJob(t, j.ID, jobs.StateDone)
	lib, err := e.a.GetLibrary()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range lib.Games {
		if g.ID == stores.GameID("echo", "tiny") && g.IsInstalled {
			return g
		}
	}
	t.Fatal("tiny isn't installed")
	return types.Game{}
}

// A check and its repair may run the store's client, like an install: the
// command runs in the client's prefix, the plugin's report ends the job, and
// the client's other games wait with the check named.
func TestVerifyThroughTheClient(t *testing.T) {
	e := fixturesAppWith(t, map[string]string{"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_OWNS": "1", "ECHO_CLIENT_RUN_SLEEP": "0.3", "ECHO_CLIENT_RUN_DONE_MS": "600"},
		wineClientVerifyManifest, true)
	setupEchoClient(t, e)
	game := installedTiny(t, e)
	if err := e.a.plugins.Call(t.Context(), "echo", "config", map[string]any{"damage": map[string]int{"tiny": 3}}, nil); err != nil {
		t.Fatal(err)
	}
	wraps := clientWraps(t, e)
	check, err := e.a.VerifyGame(game)
	if err != nil {
		t.Fatalf("VerifyGame: %v", err)
	}
	waitClientCommand(t, e, wraps)
	if got := jobNow(e, check.ID); got.State != jobs.StateRunning || got.Phase != "checking" {
		t.Errorf("job while the client checks = %s %q, want it running, checking", got.State, got.Phase)
	}
	if _, err := e.a.LaunchGame(wineGame()); apperr.CodeOf(err) != "game.clientRunBusy" || apperr.ParamsOf(err)["actionFr"] != "vérification" {
		t.Errorf("launch during the check: %v (%v), want game.clientRunBusy naming it", err, apperr.ParamsOf(err))
	}
	if got := e.waitJob(t, check.ID, jobs.StateDone); got.Verify == nil || got.Verify.Damaged != 3 {
		t.Fatalf("check = %+v, want 3 damaged files", got.Verify)
	}
	repair, err := e.a.RepairGame(game)
	if err != nil {
		t.Fatalf("RepairGame: %v", err)
	}
	if got := e.waitJob(t, repair.ID, jobs.StateDone); got.Verify == nil || got.Verify.Repaired != 3 || got.Verify.Damaged != 0 {
		t.Fatalf("repair = %+v, want 3 repaired files", got.Verify)
	}
}

// Below 1.29 a check can't answer a client command: it is refused, not run.
func TestVerifyThroughTheClientBelow129(t *testing.T) {
	manifest := strings.Replace(wineClientVerifyManifest, `,"1.29"`, "", 1)
	e := fixturesAppWith(t, map[string]string{"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_OWNS": "1", "ECHO_CLIENT_RUN_SLEEP": "0.1"}, manifest, true)
	setupEchoClient(t, e)
	game := installedTiny(t, e)
	wraps := clientWraps(t, e)
	check, err := e.a.VerifyGame(game)
	if err != nil {
		t.Fatalf("VerifyGame: %v", err)
	}
	if got := e.waitJob(t, check.ID, jobs.StateFailed); !strings.Contains(got.Error, "1.29") {
		t.Fatalf("job error = %q, want the 1.29 refusal", got.Error)
	}
	if n := clientWraps(t, e); n != wraps {
		t.Fatal("the refused client command ran")
	}
}

// Without clientOwnsLocation a check runs on the game's own folder, and a size
// is checked against its disk before anything starts.
func TestVerifyInTheGamesFolder(t *testing.T) {
	for _, tc := range []struct{ size, state string }{{"4096", jobs.StateDone}, {"1152921504606846976", jobs.StateFailed}} {
		e := fixturesAppWith(t, map[string]string{"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_SLEEP": "0.1"}, wineClientVerifyManifest, true)
		setupEchoClient(t, e)
		game := installedTiny(t, e)
		if want := filepath.Join(e.a.settings.GamesFolder(), "echo", "tiny"); game.InstallDir != want {
			t.Fatalf("tiny is in %s, want %s", game.InstallDir, want)
		}
		wraps := clientWraps(t, e)
		if err := e.a.plugins.Call(t.Context(), "echo", "config", map[string]any{"clientRunSize": json.Number(tc.size)}, nil); err != nil {
			t.Fatal(err)
		}
		check, err := e.a.VerifyGame(game)
		if err != nil {
			t.Fatalf("VerifyGame: %v", err)
		}
		got := e.waitJob(t, check.ID, tc.state)
		if ran := clientWraps(t, e) > wraps; ran != (tc.state == jobs.StateDone) {
			t.Errorf("size %s: the client ran = %v", tc.size, ran)
		}
		if tc.state == jobs.StateFailed && got.ErrorCode != "jobs.noSpace" {
			t.Errorf("size %s: %q (%s), want no space", tc.size, got.Error, got.ErrorCode)
		}
		if _, err := os.Stat(filepath.Join(game.InstallDir, "game.sh")); err != nil {
			t.Errorf("the check touched the game: %v", err)
		}
	}
}
