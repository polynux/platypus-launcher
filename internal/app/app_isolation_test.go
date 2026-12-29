//go:build !windows

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/clientns"
	"platypus/internal/jobs"
	"platypus/internal/plugins"
	"platypus/internal/stores"
	"platypus/internal/testenv"
	"platypus/internal/types"
)

// wineClientIsolationManifest is wineClientManifest speaking protocol 1.26:
// isolated client runs and the page bridge.
const wineClientIsolationManifest = `{"id":"echo","name":"Echo","version":"1.0.0","manifestVersion":1,
	"protocol":{"versions":["1.0","1.1","1.2","1.3","1.4","1.5","1.6","1.7","1.8","1.9","1.10","1.11","1.12","1.13","1.14","1.15","1.16","1.17","1.18","1.19","1.20","1.21","1.22","1.23","1.24","1.25","1.26"]},"store":"echo","exec":"bin/platypus-echo-app",
	"capabilities":["library","install","launch","auth","discard"]}`

// echoIsolation is the isolation echo adds to its client specs.
const echoIsolation = `{"network":"private","bridge":{"port":9222,"target":"https://client.example/overlay/"}}`

// isolationEnv runs echo with its client specs asking for isolation, and
// the system check replaced by check (counted in checks). No test here
// reaches a real namespace: the helper would be this test binary.
func isolationEnv(t *testing.T, manifest string, env map[string]string, check error, checks *atomic.Int32) *fixturesEnv {
	t.Helper()
	merged := map[string]string{"ECHO_ISOLATION": echoIsolation}
	for k, v := range env {
		merged[k] = v
	}
	e := fixturesAppWith(t, merged, manifest, true)
	e.a.isolationCheck = func() error {
		checks.Add(1)
		return check
	}
	return e
}

// An isolated client never falls back to the host network: with pasta
// missing, the open, the wine-client launch and the clientRun all refuse
// with the localized client.isolationTool, and nothing starts.
func TestIsolatedClientNeedsTheTools(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest, map[string]string{"ECHO_CLIENT_RUN": "1"},
		&clientns.Unavailable{Tool: "pasta"}, &checks)
	setupEchoClient(t, e)

	_, err := e.a.OpenClient("echo")
	if apperr.CodeOf(err) != "client.isolationTool" || !strings.Contains(err.Error(), "needs pasta") {
		t.Fatalf("OpenClient without pasta: %v, want client.isolationTool", err)
	}
	if st, _ := e.a.ClientState("echo"); st.Running {
		t.Fatal("the client reads as running after a refused isolated open")
	}

	_, err = e.a.LaunchGame(wineGame())
	if apperr.CodeOf(err) != "client.isolationTool" {
		t.Fatalf("LaunchGame without pasta: %v, want client.isolationTool", err)
	}
	if e.a.isRunning(wineGame().ID) {
		t.Fatal("the game reads as running after a refused isolated launch")
	}

	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	got := e.waitJob(t, j.ID, jobs.StateFailed)
	if got.ErrorCode != "client.isolationTool" || got.ErrorParams["tool"] != "pasta" ||
		!strings.Contains(got.Error, "needs pasta to run its client isolated") {
		t.Fatalf("clientRun job error = %q, want the isolation refusal", got.Error)
	}
	if n := checks.Load(); n != 3 {
		t.Fatalf("isolation checked %d times, want once per start", n)
	}
	if seen := bridgeSeen(t, e); len(seen) != 0 {
		t.Fatalf("the plugin heard of a bridge run that never started: %v", seen)
	}
}

// With user namespaces blocked (AppArmor, a sysctl) the refusal says so.
func TestIsolatedClientBlockedUserNamespaces(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest, nil,
		&clientns.Unavailable{Detail: "unshare: write failed /proc/self/uid_map: Operation not permitted"}, &checks)
	setupEchoClient(t, e)
	_, err := e.a.OpenClient("echo")
	if apperr.CodeOf(err) != "client.isolationBlocked" {
		t.Fatalf("OpenClient with user namespaces blocked: %v, want client.isolationBlocked", err)
	}
	for _, want := range []string{"Echo games can't be read or started hidden", "kernel.apparmor_restrict_unprivileged_userns", "issue #10"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q doesn't say %q", err, want)
		}
	}
}

// An isolated client asking for plain Wine has the runner wrap it with
// spec.wine "plain", on every client path; one without keeps the runner's
// usual wrap.
func TestIsolatedClientPlainWine(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest,
		map[string]string{"ECHO_ISOLATION": `{"network":"private","wine":"plain"}`, "ECHO_CLIENT_RUN": "1"},
		&clientns.Unavailable{Tool: "pasta"}, &checks)
	setupEchoClient(t, e)
	if _, err := e.a.OpenClient("echo"); apperr.CodeOf(err) != "client.isolationTool" {
		t.Fatalf("OpenClient: %v, want the isolation refusal after the wrap", err)
	}
	if _, err := e.a.LaunchGame(wineGame()); apperr.CodeOf(err) != "client.isolationTool" {
		t.Fatalf("LaunchGame: %v, want the isolation refusal after the wrap", err)
	}
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	e.waitJob(t, j.ID, jobs.StateFailed)
	wraps := 0
	for _, rec := range runnerRecords(t, e) {
		if rec["method"] != "runner.wrap" || strings.Contains(fmt.Sprint(rec["command"]), "echo-installer") {
			continue // the client setup's installer asks for no isolation
		}
		wraps++
		if rec["wine"] != "plain" {
			t.Errorf("wrap of %v: wine = %q, want plain", rec["command"], rec["wine"])
		}
	}
	if wraps != 3 {
		t.Fatalf("%d isolated client wraps, want the open, the launch and the clientRun", wraps)
	}
}

// An isolated client with a bridge reports its game through
// game.clientStatus instead of a process to find (protocol 1.26): the game
// reads as running only while the plugin says "running", at the run's pid,
// so Stop ends the run (its namespace would take the game down) when the game
// has no known folder; the game ending on its own leaves the client run alone. No namespace is made here:
// the seam starts the run directly.
func TestIsolatedLaunchFollowsTheClient(t *testing.T) {
	var checks atomic.Int32
	status := filepath.Join(t.TempDir(), "status")
	setStatus := func(s string) {
		mustWrite(t, status, []byte(s), 0o644)
	}
	setStatus("updating")
	e := isolationEnv(t, wineClientIsolationManifest,
		map[string]string{"ECHO_NO_FIND": "1", "ECHO_CLIENT_STATUS_FILE": status}, nil, &checks)
	runs := directRuns(t, e, "")
	setupEchoClient(t, e)
	game := wineGame()

	if _, err := e.a.LaunchGame(game); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	run := <-runs
	waitSessionState(t, e, game.ID, "starting")
	setStatus("running")
	if ev := waitSessionState(t, e, game.ID, "running"); ev.PID != run.Process.Pid {
		t.Fatalf("running pid = %d, want the client run's %d", ev.PID, run.Process.Pid)
	}
	if err := e.a.StopGame(game.ID); err != nil {
		t.Fatalf("StopGame: %v", err)
	}
	waitSessionState(t, e, game.ID, "stopped")
	if !gone(run.Process.Pid) {
		t.Fatal("Stop left the isolated client run alive")
	}
	if e.a.wineClientRunning("echo") {
		t.Fatal("the client reads as running after its run ended")
	}

	// The game ends on its own: the session ends, the client run stays for
	// the plugin to shut down.
	setStatus("updating")
	if _, err := e.a.LaunchGame(game); err != nil {
		t.Fatalf("second LaunchGame: %v", err)
	}
	run = <-runs
	setStatus("running")
	waitSessionState(t, e, game.ID, "running")
	setStatus("idle")
	waitSessionState(t, e, game.ID, "stopped")
	if syscall.Kill(run.Process.Pid, 0) != nil {
		t.Fatal("the game's end killed the client run")
	}
}

// Stopping an isolated game asks its windows to close, with the client's own
// Wine inside the run, and leaves the client up to sync the saves (#195). The
// programs are copies of the shell named like Windows ones, and a fake
// taskkill delivers SIGTERM for WM_CLOSE.
func TestStopClosesTheIsolatedGame(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	setStatus := func(s string) { mustWrite(t, path("status"), []byte(s), 0o644) }
	setStatus("updating")
	game := wineGame()
	game.InstallDir = path("My Game")
	mustDir(t, game.InstallDir)
	shell, err := os.ReadFile("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(game.InstallDir, "Game.exe"), shell, 0o755)
	mustDir(t, path("bin"))
	mustWrite(t, path("bin/taskkill"), []byte("#!/bin/sh\necho \"$RUN $WINEPREFIX $*\" > "+path("asked")+"\nkill $(cat "+path("pid")+")\n"), 0o755)
	t.Setenv("PATH", path("bin")+":"+os.Getenv("PATH"))

	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest, map[string]string{"ECHO_NO_FIND": "1", "ECHO_CLIENT_STATUS_FILE": path("status"),
		"ECHO_ISOLATION": strings.Replace(echoIsolation, "{", `{"wine":"plain",`, 1)}, nil, &checks)
	runs := directRuns(t, e, "")
	e.a.enterRun = func(pid int) []string { return []string{"env", "RUN=" + strconv.Itoa(pid)} }
	setupEchoClient(t, e)
	mustWrite(t, clientExe(t, e), []byte("#!/bin/sh\n'"+game.InstallDir+"/Game.exe' -c 'echo $$ > "+path("pid")+
		"; trap \"echo y > "+path("saved")+"; exit 0\" TERM; [ ! -e "+path("onclose")+" ] || . "+path("onclose")+"; while :; do sleep 0.05; done' &\nwait $!\nsleep 1\nprintf idle > "+path("status")+"\nexec sleep 300\n"), 0o755)

	if _, err := e.a.LaunchGame(game); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	run := <-runs
	waitSessionState(t, e, game.ID, "starting")
	setStatus("running")
	waitSessionState(t, e, game.ID, "running")
	if err := e.a.StopGame(game.ID); err != nil {
		t.Fatalf("StopGame: %v", err)
	}
	if ev := waitSessionState(t, e, game.ID, "stopping"); ev.CanForce || ev.Code != "" {
		t.Errorf("stopping = %+v, want no word of forcing a stop that has only begun", ev)
	}
	// The game closes at once when asked: forcing is never offered (#229).
	if ev := <-e.events; ev.State != "stopped" {
		t.Errorf("after stopping = %+v, want stopped", ev)
	}
	if _, err := os.Stat(path("saved")); err != nil {
		t.Errorf("the game was killed before it saved: %v", err)
	}
	want := fmt.Sprintf("%d %s /IM Game.exe\n", run.Process.Pid, clientPrefix(t, e))
	if asked, _ := os.ReadFile(path("asked")); string(asked) != want {
		t.Errorf("taskkill ran as %q, want %q", asked, want)
	}
	if syscall.Kill(run.Process.Pid, 0) != nil {
		t.Fatal("Stop ended the client with its game")
	}
	_ = syscall.Kill(-run.Process.Pid, syscall.SIGKILL)

	// A game that ignores the request, or takes its time: forcing is offered,
	// with what it does, from half the grace period (6 s) until the game is
	// gone (#229).
	for _, tc := range []struct {
		name, onClose string
		gone          time.Duration // at the earliest, and 1.5 s later at the latest
	}{
		{"a game that stays", `trap "" TERM`, 6 * time.Second},
		{"a game slow to close", `trap "sleep 4; echo y > ` + path("saved") + `; exit 0" TERM`, 4 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testenv.RequireSlow(t)
			_ = os.Remove(path("saved"))
			mustWrite(t, path("onclose"), []byte(tc.onClose), 0o644)
			defer os.Remove(path("onclose"))
			setStatus("updating")
			if _, err := e.a.LaunchGame(game); err != nil {
				t.Fatalf("LaunchGame: %v", err)
			}
			run := <-runs
			setStatus("running")
			waitSessionState(t, e, game.ID, "running")
			began := time.Now()
			if err := e.a.StopGame(game.ID); err != nil {
				t.Fatalf("StopGame: %v", err)
			}
			for i, from := range []time.Duration{0, 3 * time.Second, tc.gone} {
				ev, offered := waitSessionState(t, e, game.ID, "stopping"), i == 1
				if ev.CanForce != offered || (ev.Code == "session.clientFinishing") != offered {
					t.Errorf("stopping = %+v, want the offer and its note: %v", ev, offered)
				}
				if took := time.Since(began); took < from || took > from+1500*time.Millisecond {
					t.Errorf("stopping %d came %v after the stop, want %v", i, took, from)
				}
			}
			waitSessionState(t, e, game.ID, "stopped")
			if _, err := os.Stat(path("saved")); (err == nil) != (tc.gone < 6*time.Second) {
				t.Errorf("saved: %v, want only a game slow to close to save", err)
			}
			if syscall.Kill(run.Process.Pid, 0) != nil {
				t.Error("Stop ended the client with its game")
			}
			_ = syscall.Kill(-run.Process.Pid, syscall.SIGKILL)
		})
	}

	// With its plugin gone, nobody would report the game's end: the run ends
	// once the game closed.
	_ = os.Remove(path("saved"))
	setStatus("updating")
	if _, err := e.a.LaunchGame(game); err != nil {
		t.Fatalf("second LaunchGame: %v", err)
	}
	run = <-runs
	setStatus("running")
	waitSessionState(t, e, game.ID, "running")
	_ = e.a.plugins.Call(context.Background(), "echo", "crash", nil, nil)
	if ev := waitSessionState(t, e, game.ID, "running"); ev.Code != "session.unfollowed" {
		t.Fatalf("running = %+v, want what the plugin's death means", ev)
	}
	if err := e.a.StopGame(game.ID); err != nil {
		t.Fatalf("StopGame: %v", err)
	}
	if !gone(run.Process.Pid) {
		t.Fatal("Stop waits for the report of a plugin that is gone")
	}
	if _, err := os.Stat(path("saved")); err != nil {
		t.Errorf("the game was killed before it saved: %v", err)
	}
	waitSessionState(t, e, game.ID, "stopped")
}

// A game its folder can't tell from the client, or one under no plain Wine, is
// stopped with its run.
func TestIsolatedGameStoppedWithItsRun(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "client", "client.exe")
	mustDir(t, filepath.Dir(exe))
	mustDir(t, filepath.Join(dir, "client", "games"))
	mustWrite(t, exe, nil, 0o755)
	stops := func(installDir string, plain bool, args ...string) bool {
		cl := &stores.ClientLaunch{Wine: &stores.WineClientLaunch{Exe: exe, Isolation: &stores.Isolation{PlainWine: plain}}}
		return (&App{}).clientGameStop(types.Game{InstallDir: installDir}, cl, exec.Command("wine", args...), &bridgeRun{}) != nil
	}
	games := filepath.Join(dir, "client", "games")
	if !stops(games, true, exe) {
		t.Error("a game in a folder of its own is stopped with its run")
	}
	for name, got := range map[string]bool{
		"no folder":          stops("", true, exe),
		"a missing folder":   stops(filepath.Join(dir, "gone"), true, exe),
		"the client's":       stops(filepath.Join(dir, "client"), true, exe),
		"not plain Wine":     stops(games, false, exe),
		"an unknown command": stops(games, true, "other.exe"),
	} {
		if got {
			t.Errorf("%s: the stop closes the game alone", name)
		}
	}
}

// directRuns starts e's isolated client runs with no namespace, each as its
// own process group (script instead of the client's command when set), and
// hands them over. Like a real one, a run closes a moment after its exit.
func directRuns(t *testing.T, e *fixturesEnv, script string) <-chan *exec.Cmd {
	t.Helper()
	runs := make(chan *exec.Cmd, 4)
	e.a.isolatedStart = func(cmd *exec.Cmd, o clientns.Options) (*clientns.Box, error) {
		if script != "" {
			cmd = exec.Command("sh", "-c", script)
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
		if o.OnClosed != nil {
			go func() {
				for syscall.Kill(cmd.Process.Pid, 0) == nil {
					time.Sleep(10 * time.Millisecond)
				}
				o.OnClosed()
			}()
		}
		runs <- cmd
		return &clientns.Box{Cmd: cmd}, nil
	}
	return runs
}

// gone waits for a process to end and be reaped.
func gone(pid int) bool {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// A plugin that dies during a launch takes the client run with it: nothing
// else would ask the client to quit. Under a running game the run stays,
// whatever the plugin's next process says, until the user stops it.
func TestIsolatedLaunchWhosePluginDies(t *testing.T) {
	var checks atomic.Int32
	status := filepath.Join(t.TempDir(), "status")
	setStatus := func(s string) {
		mustWrite(t, status, []byte(s), 0o644)
	}
	setStatus("updating")
	e := isolationEnv(t, wineClientIsolationManifest,
		map[string]string{"ECHO_NO_FIND": "1", "ECHO_CLIENT_STATUS_FILE": status}, nil, &checks)
	runs := directRuns(t, e, "")
	setupEchoClient(t, e)
	game := wineGame()

	if _, err := e.a.LaunchGame(game); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	run := <-runs
	waitSessionState(t, e, game.ID, "starting")
	_ = e.a.plugins.Call(context.Background(), "echo", "crash", nil, nil)
	waitSessionState(t, e, game.ID, "failed")
	if !gone(run.Process.Pid) {
		t.Fatal("the dead plugin's client run is still alive")
	}

	if _, err := e.a.LaunchGame(game); err != nil {
		t.Fatalf("second LaunchGame: %v", err)
	}
	run = <-runs
	setStatus("running")
	waitSessionState(t, e, game.ID, "running")
	_ = e.a.plugins.Call(context.Background(), "echo", "crash", nil, nil)
	setStatus("idle")
	// The open window hears it, not only the next one to ask.
	if ev := waitSessionState(t, e, game.ID, "running"); !strings.Contains(ev.Message, "Echo's plugin stopped") {
		t.Fatalf("running = %+v, want what the plugin's death means", ev)
	}
	time.Sleep(5 * time.Second) // past two status polls
	if syscall.Kill(run.Process.Pid, 0) != nil || !e.a.isRunning(game.ID) {
		t.Fatal("the plugin's death ended a running game")
	}
	if live := e.a.sessions.Snapshot(); len(live) != 1 || !strings.Contains(live[0].Message, "Echo's plugin stopped") || !strings.Contains(live[0].Message, "Press Stop") {
		t.Fatalf("sessions = %+v, want the running game to say only Stop ends it now", live)
	}
	if err := e.a.StopGame(game.ID); err != nil {
		t.Fatalf("StopGame: %v", err)
	}
	waitSessionState(t, e, game.ID, "stopped")
	if !gone(run.Process.Pid) {
		t.Fatal("Stop left the client run alive")
	}
}

// exitedRuns is directRuns that also hands over each run's OnExited: the
// client exiting by itself, the script being what it left.
func exitedRuns(t *testing.T, e *fixturesEnv, script string) (<-chan *exec.Cmd, <-chan func()) {
	t.Helper()
	runs := directRuns(t, e, script)
	start, exits := e.a.isolatedStart, make(chan func(), 4)
	e.a.isolatedStart = func(cmd *exec.Cmd, o clientns.Options) (*clientns.Box, error) {
		exits <- o.OnExited
		return start(cmd, o)
	}
	return runs, exits
}

// A client that exited by itself leaves its updater running: the plugin
// hears "finishing", and its client.bridgeStop waits for the updater
// instead of killing it. The user's cancel still ends the run at once.
func TestBridgeStopLeavesTheUpdater(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest,
		map[string]string{"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_HOLD": "1"}, nil, &checks)
	copied := filepath.Join(t.TempDir(), "copied")
	runs, exits := exitedRuns(t, e, "sleep 1.5; echo y > "+copied+"; exec sleep 1")
	setupEchoClient(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	(<-exits)()
	run := <-runs
	_, states := waitBridge(t, e, 0, 2)
	if len(states) != 2 || states[1].State != "finishing" || states[1].JobID != j.ID {
		t.Fatalf("states = %+v, want started then finishing for the job", states)
	}
	e.a.bridgeRequest("echo", "client.bridgeStop", json.RawMessage(`{"callId":"s1"}`))
	if results, _ := waitBridge(t, e, 1, 0); results["s1"].CallID == "" || results["s1"].Error != nil {
		t.Fatalf("bridgeStop result = %+v, want a plain answer", results["s1"])
	}
	if _, err := os.Stat(copied); err != nil {
		t.Fatalf("the plugin's stop killed the updater: %v", err)
	}
	if !gone(run.Process.Pid) {
		t.Fatal("client.bridgeStop answered before the run ended")
	}
	if got := jobNow(e, j.ID); got.State != jobs.StateRunning {
		t.Fatalf("job = %s %q, want it left to the plugin", got.State, got.Error)
	}
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}

	_ = os.Remove(copied)
	if j, err = e.a.InstallGame(tinyInstallGame()); err != nil {
		t.Fatalf("second InstallGame: %v", err)
	}
	(<-exits)()
	run = <-runs
	// A stop that doesn't want to wait that long is told so, on time.
	asked := time.Now()
	e.a.bridgeRequest("echo", "client.bridgeStop", json.RawMessage(`{"callId":"s2","timeoutMs":200}`))
	if results, _ := waitBridge(t, e, 2, 0); results["s2"].Error == nil || results["s2"].Error.Code != codeUnavailable {
		t.Fatalf("bridgeStop past its timeout = %+v, want %d", results["s2"], codeUnavailable)
	}
	if took := time.Since(asked); took > time.Second || syscall.Kill(run.Process.Pid, 0) != nil {
		t.Fatalf("bridgeStop answered after %v, want its 200 ms with the updater alive", took)
	}
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	if !gone(run.Process.Pid) {
		t.Fatal("the canceled run is still alive")
	}
	if _, err := os.Stat(copied); err == nil {
		t.Fatal("the user's cancel waited for the updater")
	}
}

// A plugin that dies during a job whose client exited by itself fails the
// job, and leaves the client's updater to finish.
func TestJobWhosePluginDiesLeavesTheUpdater(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest,
		map[string]string{"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_HOLD": "1"}, nil, &checks)
	copied := filepath.Join(t.TempDir(), "copied")
	runs, exits := exitedRuns(t, e, "sleep 1.5; echo y > "+copied)
	setupEchoClient(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	(<-exits)()
	run := <-runs
	_ = e.a.plugins.Call(context.Background(), "echo", "crash", nil, nil)
	if got := e.waitJob(t, j.ID, jobs.StateFailed); !strings.Contains(got.Error, "stopped during the install") {
		t.Fatalf("job error = %q, want the stopped plugin named", got.Error)
	}
	if !gone(run.Process.Pid) {
		t.Fatal("the run never ended")
	}
	if _, err := os.Stat(copied); err != nil {
		t.Fatalf("the plugin's death killed the updater: %v", err)
	}
}

// A launch nobody follows any more (here its plugin died) leaves a client
// that exited by itself its updater; the user's stop ends it at once.
func TestLaunchGivenUpLeavesTheUpdater(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest, map[string]string{"ECHO_NO_FIND": "1"}, nil, &checks)
	runs, exits := exitedRuns(t, e, "")
	setupEchoClient(t, e)
	game := wineGame()
	if _, err := e.a.LaunchGame(game); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	(<-exits)()
	run := <-runs
	waitSessionState(t, e, game.ID, "starting")
	_ = e.a.plugins.Call(context.Background(), "echo", "crash", nil, nil)
	time.Sleep(time.Second)
	if syscall.Kill(run.Process.Pid, 0) != nil {
		t.Fatal("giving up on the launch killed the updater")
	}
	if err := e.a.StopGame(game.ID); err != nil {
		t.Fatalf("StopGame: %v", err)
	}
	if !gone(run.Process.Pid) {
		t.Fatal("Stop left the run alive")
	}
	waitSessionState(t, e, game.ID, "stopped")
}

// A game launched while the tracker already follows it: the second client
// run ends, the first one goes on.
func TestRefusedLaunchEndsItsRun(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest, map[string]string{"ECHO_NO_FIND": "1"}, nil, &checks)
	runs := directRuns(t, e, "")
	setupEchoClient(t, e)
	e.a.sessionRunning = func(string) bool { return false } // past the launch's own check
	game := wineGame()
	if _, err := e.a.LaunchGame(game); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	first := <-runs
	if _, err := e.a.LaunchGame(game); apperr.CodeOf(err) != "game.running" {
		t.Fatalf("second LaunchGame: %v, want game.running", err)
	}
	if second := <-runs; !gone(second.Process.Pid) {
		t.Fatal("the refused launch left its client run alive")
	}
	if syscall.Kill(first.Process.Pid, 0) != nil {
		t.Fatal("the refused launch ended the first one's client run")
	}
	if err := e.a.StopGame(game.ID); err != nil {
		t.Fatalf("StopGame: %v", err)
	}
	waitSessionState(t, e, game.ID, "stopped")
}

// No stop signals a client command that was reaped: its pid may be another
// process's by then. A sleep left in its process group stands in for that
// process.
func TestStopLeavesAReapedClientAlone(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest, nil, nil, &checks)
	bridgeSeen(t, e) // starts echo
	pidFile := filepath.Join(t.TempDir(), "pid")
	cmd := exec.Command("sh", "-c", "sleep 30 & echo $! > "+pidFile)
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	run := e.a.bridges.add("echo", "")
	run.proc = newClientProc(cmd, isolatedStopGrace)
	run.setBox(&clientns.Box{Cmd: cmd})
	<-run.proc.exited
	raw, _ := os.ReadFile(pidFile)
	other, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(other, syscall.SIGKILL) })

	e.a.bridgeRequest("echo", "client.bridgeStop", json.RawMessage(`{"callId":"late","run":"`+run.id+`"}`))
	if results, _ := waitBridge(t, e, 1, 0); results["late"].CallID == "" {
		t.Fatal("client.bridgeStop on an exited client wasn't answered")
	}
	run.proc.stop(false)
	run.proc.stop(true)
	time.Sleep(300 * time.Millisecond) // a killed one is reaped by then
	if syscall.Kill(other, 0) != nil {
		t.Fatal("a stop signaled the reaped client's process group")
	}
}

// Every status question of an isolated launch counts from before its run
// started: a namespace slow to start doesn't make the plugin's answer look
// older than the launch.
func TestIsolatedLaunchAsksSinceItsStart(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest, nil, nil, &checks)
	bridgeSeen(t, e) // starts echo
	runs := directRuns(t, e, "sleep 1")
	start := e.a.isolatedStart
	var began time.Time
	e.a.isolatedStart = func(cmd *exec.Cmd, o clientns.Options) (*clientns.Box, error) {
		began = time.Now()
		time.Sleep(200 * time.Millisecond)
		return start(cmd, o)
	}
	var mu sync.Mutex
	var asked []time.Time
	game := wineGame()
	_, err := e.a.startClient(game, exec.Command("true"), &stores.ClientLaunch{
		Client: "Echo client",
		Wine:   &stores.WineClientLaunch{Isolation: &stores.Isolation{Bridge: &clientns.Bridge{Port: 9222, Target: "https://client.example/"}}},
		ClientStatus: func(since time.Time) (*types.ClientStatus, error) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, since)
			return &types.ClientStatus{State: "idle", Label: "Sign in again."}, nil
		},
	})
	if err != nil {
		t.Fatalf("startClient: %v", err)
	}
	<-runs
	if ev := waitSessionState(t, e, game.ID, "failed"); ev.Message != "Sign in again." {
		t.Fatalf("failed = %+v, want the plugin's reason", ev)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, since := range asked {
		if since.After(began) {
			t.Fatalf("the plugin was asked since %v, after the run began at %v", since, began)
		}
	}
}

// A run its plugin stopped (client.bridgeStop) exits like any stopped one,
// 143: the job waits for the plugin's own word on it, and fails when none
// comes.
func TestJobOutlivesTheRunItsPluginStopped(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest,
		map[string]string{"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_HOLD": "1"}, nil, &checks)
	runs := directRuns(t, e, "trap 'exit 143' TERM; sleep 30 & wait")
	setupEchoClient(t, e)
	stopped := func(callID string) types.Job {
		t.Helper()
		j, err := e.a.InstallGame(tinyInstallGame())
		if err != nil {
			t.Fatalf("InstallGame: %v", err)
		}
		run := <-runs
		time.Sleep(200 * time.Millisecond) // the shell sets its trap
		e.a.bridgeRequest("echo", "client.bridgeStop", json.RawMessage(`{"callId":"`+callID+`"}`))
		if !gone(run.Process.Pid) {
			t.Fatal("client.bridgeStop left the run alive")
		}
		return j
	}

	j := stopped("s1")
	time.Sleep(500 * time.Millisecond)
	if got := jobNow(e, j.ID); got.State != jobs.StateRunning {
		t.Fatalf("after the plugin stopped its run: %s %q, want a running job", got.State, got.Error)
	}
	e.a.pluginNotify("echo", "job.failed", json.RawMessage(`{"jobId":"`+j.ID+`","error":"sign in again"}`))
	if got := e.waitJob(t, j.ID, jobs.StateFailed); got.Error != "sign in again" {
		t.Fatalf("job error = %q, want the plugin's", got.Error)
	}

	e.a.pluginEndWait = 300 * time.Millisecond
	j = stopped("s2")
	if got := e.waitJob(t, j.ID, jobs.StateFailed); got.ErrorCode != "client.runNeverEnded" || !strings.Contains(got.Error, "never ended the install") {
		t.Fatalf("job error = %q, want the silent plugin named", got.Error)
	}
}

// Stopping an isolated client opened from the card leaves the namespace
// helper its own grace (the prefix's registry being saved) before SIGKILL.
func TestIsolatedOpenStopWaitsForTheHelper(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest, nil, nil, &checks)
	saved := filepath.Join(t.TempDir(), "saved")
	runs := directRuns(t, e, "trap 'sleep 4; echo y > "+saved+"; exit 0' TERM; sleep 30 & wait")
	setupEchoClient(t, e)
	if _, err := e.a.OpenClient("echo"); err != nil {
		t.Fatalf("OpenClient: %v", err)
	}
	<-runs
	time.Sleep(200 * time.Millisecond) // the shell sets its trap
	e.a.stopOpenClient("echo")
	if _, err := os.Stat(saved); err != nil {
		t.Fatalf("the helper was killed before it finished: %v", err)
	}
}

// An install while the client is open from its card says so, not that a
// game runs.
func TestClientRunWhileTheClientIsOpen(t *testing.T) {
	e := fixturesAppWith(t, map[string]string{"ECHO_CLIENT_RUN": "1"}, wineClientIsolationManifest, true)
	setupEchoClient(t, e)
	if _, err := e.a.OpenClient("echo"); err != nil {
		t.Fatalf("OpenClient: %v", err)
	}
	t.Cleanup(func() { e.a.stopOpenClient("echo") })
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	if got := e.waitJob(t, j.ID, jobs.StateFailed); !strings.Contains(got.Error, "is open; quit it") {
		t.Fatalf("job error = %q, want the open client named", got.Error)
	}
}

// A plugin that settled below 1.26 can't ask for isolation: its spec is
// refused before the system check, never run on the host network.
func TestIsolationRefusedBelow126(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientOpenManifest, nil, nil, &checks)
	setupEchoClient(t, e)
	_, err := e.a.OpenClient("echo")
	if err == nil || !strings.Contains(err.Error(), "older protocol") {
		t.Fatalf("OpenClient with isolation on 1.25: %v, want the protocol refusal", err)
	}
	if checks.Load() != 0 {
		t.Fatal("a 1.25 plugin's isolation reached the system check")
	}
	if st, _ := e.a.ClientState("echo"); st.Running {
		t.Fatal("the client reads as running after a refused isolated open")
	}
}

// The plugin's bridge requests are each answered once, by callId: no run,
// a run still starting, invalid params. A request without a callId can't be
// answered; another plugin's run is never reached; closing a run says so.
func TestBridgeRequestsAnswered(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest, nil, nil, &checks)
	bridgeSeen(t, e) // starts echo

	send := func(method, params string) { e.a.bridgeRequest("echo", method, json.RawMessage(params)) }
	send("client.bridgeCall", `{"callId":"none","function":"f"}`)
	other := e.a.bridges.add("other", "")
	defer e.a.bridges.remove(other)
	send("client.bridgeCall", `{"callId":"other","run":"`+other.id+`","function":"f"}`)
	send("client.bridgeCall", `{"callId":"nofn"}`)
	send("client.bridgeSwap", `{"callId":"neg","timeoutMs":-1}`)
	send("client.bridgeCall", `{"function":"f"}`)
	send("client.bridgeCall", `{"callId":"`+strings.Repeat("x", 129)+`","function":"f"}`)

	run := e.a.bridges.add("echo", "")
	send("client.bridgeCall", `{"callId":"starting","function":"f"}`)
	e.a.closeBridgeRun(run, "j1")
	send("client.bridgeSwap", `{"callId":"gone","run":"`+run.id+`"}`)

	want := map[string]int{"none": codeUnavailable, "other": codeUnavailable, "nofn": -32602, "neg": -32602,
		"starting": codeUnavailable, "gone": codeUnavailable}
	results, states := waitBridge(t, e, len(want), 1)
	for id, code := range want {
		r, ok := results[id]
		if !ok || r.Error == nil || r.Error.Code != code {
			t.Errorf("result %s = %+v, want error %d", id, r, code)
		}
	}
	if len(results) != len(want) {
		t.Errorf("results = %v, want only %v (no answer without a usable callId)", results, want)
	}
	if r := results["starting"]; r.Error == nil || !strings.Contains(r.Error.Message, "starting") {
		t.Errorf("a call before the client started = %+v, want it to say so", r)
	}
	if s := states[0]; s.Run != run.id || s.State != "closed" || s.JobID != "j1" {
		t.Errorf("state = %+v, want %s closed for job j1", s, run.id)
	}
}

// A 1.25 plugin's bridge requests are ignored: it never negotiated them.
func TestBridgeRequestsIgnoredBelow126(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientOpenManifest, nil, nil, &checks)
	bridgeSeen(t, e)
	e.a.bridgeRequest("echo", "client.bridgeCall", json.RawMessage(`{"callId":"c1","function":"f"}`))
	time.Sleep(200 * time.Millisecond)
	if seen := bridgeSeen(t, e); len(seen) != 0 {
		t.Fatalf("a 1.25 plugin got bridge answers: %v", seen)
	}
}

type seenNote struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// bridgeSeen asks echo which client.bridge* notifications it got.
func bridgeSeen(t *testing.T, e *fixturesEnv) []seenNote {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out []seenNote
	if err := e.a.plugins.Call(ctx, "echo", "bridgeSeen", nil, &out); err != nil {
		t.Fatalf("bridgeSeen: %v", err)
	}
	return out
}

// waitBridge waits for that many results and states to reach echo.
func waitBridge(t *testing.T, e *fixturesEnv, nResults, nStates int) (map[string]plugins.BridgeResult, []plugins.BridgeState) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		results := map[string]plugins.BridgeResult{}
		var states []plugins.BridgeState
		for _, n := range bridgeSeen(t, e) {
			switch n.Method {
			case "client.bridgeResult":
				var r plugins.BridgeResult
				_ = json.Unmarshal(n.Params, &r)
				results[r.CallID] = r
			case "client.bridgeState":
				var s plugins.BridgeState
				_ = json.Unmarshal(n.Params, &s)
				states = append(states, s)
			}
		}
		if (len(results) >= nResults && len(states) >= nStates) || time.Now().After(deadline) {
			return results, states
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// "attached" waits for the run's box (so the plugin's calls on it are
// admitted), and never follows "closed".
func TestBridgeRunHoldsAttachedUntilItsBox(t *testing.T) {
	var r bridgeRun
	ran := 0
	r.whenBoxed(func() { ran++ })
	if ran != 0 {
		t.Fatal("attached ran before the box was set")
	}
	box := &clientns.Box{}
	r.setBox(box)
	if ran != 1 {
		t.Fatalf("ran %d times after setBox, want 1", ran)
	}
	r.whenBoxed(func() { ran++ })
	if ran != 2 {
		t.Fatal("a boxed run didn't run attached at once")
	}

	var closed bridgeRun
	closed.whenBoxed(func() { t.Error("attached ran after closed") })
	closed.close()
	closed.setBox(box)
	closed.whenBoxed(func() { t.Error("attached ran on a closed boxed run") })
}

// A close landing while setBox runs the held "attached" waits for it, so
// the plugin never hears "attached" after "closed".
func TestBridgeRunClosedFollowsAttached(t *testing.T) {
	var r bridgeRun
	var mu sync.Mutex
	var order []string
	note := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}
	started, release := make(chan struct{}), make(chan struct{})
	r.whenBoxed(func() {
		close(started)
		<-release
		note("attached")
	})
	boxed := make(chan struct{})
	go func() {
		r.setBox(&clientns.Box{})
		close(boxed)
	}()
	<-started
	closed := make(chan struct{})
	go func() {
		r.close()
		note("closed")
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-boxed
	<-closed
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(order, ",") != "attached,closed" {
		t.Fatalf("order %v, want attached then closed", order)
	}
}
