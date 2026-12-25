//go:build !windows

package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/jobs"
	"platypus/internal/plugins"
	"platypus/internal/stores"
	"platypus/internal/types"
)

// wineClientRunManifest is wineClientManifest speaking protocol 1.23: the
// core-run client command of game.install/game.update/game.uninstall.
const wineClientRunManifest = `{"id":"echo","name":"Echo","version":"1.0.0","manifestVersion":1,
	"protocol":{"versions":["1.0","1.1","1.2","1.3","1.4","1.5","1.6","1.7","1.8","1.9","1.10","1.11","1.12","1.13","1.14","1.15","1.16","1.17","1.18","1.19","1.20","1.21","1.22","1.23"]},"store":"echo","exec":"bin/platypus-echo-app",
	"capabilities":["library","install","launch","auth","discard"]}`

const clientRunProtocols = "1.0,1.1,1.2,1.3,1.4,1.5,1.6,1.7,1.8,1.9,1.10,1.11,1.12,1.13,1.14,1.15,1.16,1.17,1.18,1.19,1.20,1.21,1.22,1.23"

func clientRunEnv(t *testing.T, env map[string]string) *fixturesEnv {
	t.Helper()
	merged := map[string]string{"ECHO_PROTOCOLS": clientRunProtocols, "ECHO_CLIENT_RUN": "1"}
	for k, v := range env {
		merged[k] = v
	}
	return wineClientEnvWith(t, merged, wineClientRunManifest)
}

func setupEchoClient(t *testing.T, e *fixturesEnv) {
	t.Helper()
	j, err := e.a.SetupClient("echo", false)
	if err != nil {
		t.Fatalf("SetupClient: %v", err)
	}
	e.waitJob(t, j.ID, jobs.StateDone)
}

// clientWraps counts the commands the runner wrapped for the echo client. The
// setup's installer is one of them, so a test that waits for a later command
// counts first.
func clientWraps(t *testing.T, e *fixturesEnv) int {
	t.Helper()
	n := 0
	for _, rec := range runnerRecords(t, e) {
		if rec["method"] == "runner.wrap" && rec["game_id"] == stores.ClientGameID("echo") {
			n++
		}
	}
	return n
}

// waitClientCommand waits for a client command beyond the first `before`.
func waitClientCommand(t *testing.T, e *fixturesEnv, before int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for clientWraps(t, e) <= before {
		if time.Now().After(deadline) {
			t.Fatal("client command never started running")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A job that finds the client at another command fails with a code, so the
// user reads why in their language.
func TestClientCommandBusyIsCoded(t *testing.T) {
	e := clientRunEnv(t, nil)
	hold, err := e.a.clientRunBegin("other", "echo", jobs.KindUpdate, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer e.a.clientRunEnd("other", hold)
	j := types.Job{ID: "next", Source: "echo", Kind: jobs.KindInstall, Title: "Echo Tiny"}
	for what, err := range map[string]error{
		"clientRun": e.a.startClientRun(j, plugins.InstallAnswer{}, nil),
		"setup":     e.a.startClientSetup(j),
	} {
		if apperr.CodeOf(err) != "client.busy" || apperr.ParamsOf(err)["client"] != "Echo" || apperr.ParamsOf(err)["actionFr"] != "mise à jour" {
			t.Errorf("%s beside another command: %v, want client.busy", what, err)
		}
	}
}

func tinyInstallGame() types.Game {
	return types.Game{ID: stores.GameID("echo", "tiny"), Source: "echo", Store: "echo",
		StoreAppID: "tiny", Title: "Echo Tiny", Installable: true}
}

func pollJob(t *testing.T, e *fixturesEnv, id string, within time.Duration) types.Job {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		for _, j := range e.a.jobs.List() {
			if j.ID == id {
				return j
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s never appeared", id)
	return types.Job{}
}

func waitRunning(t *testing.T, e *fixturesEnv, id string) types.Job {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		for _, j := range e.a.jobs.List() {
			if j.ID == id && j.State == jobs.StateRunning {
				return j
			}
			if j.ID == id && j.State == jobs.StateFailed {
				t.Fatalf("job %s failed instead of running: %s", id, j.Error)
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s never started running", id)
	return types.Job{}
}

// A fake 1.23 plugin answering clientRun: the command runs in the client
// prefix via the runner wrap, and the job stays running until the plugin's
// job.done.
func TestClientRunInstallCompletes(t *testing.T) {
	e := clientRunEnv(t, map[string]string{"ECHO_CLIENT_RUN_DONE_MS": "200"})
	setupEchoClient(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	e.waitJob(t, j.ID, jobs.StateDone)
	// The command ran under the runner in the pinned client prefix, with
	// the default runner and none of the game's settings.
	wrap := findWrap(t, e, stores.ClientGameID("echo"))
	if wrap["wine_prefix"] != clientPrefix(t, e) {
		t.Fatalf("wrap wine_prefix = %v, want %s", wrap["wine_prefix"], clientPrefix(t, e))
	}
	// The game landed in the job's installDir, like a normal install.
	if _, err := os.Stat(filepath.Join(e.a.settings.GamesFolder(), "echo", "tiny", "game.sh")); err != nil {
		t.Fatalf("installed game.sh: %v", err)
	}
}

// Canceling a clientRun job kills the command and stops the prefix's
// wineserver, then forwards the cancel so the plugin ends the job too.
func TestClientRunCancelKillsCommand(t *testing.T) {
	e := clientRunEnv(t, map[string]string{
		"ECHO_CLIENT_RUN_HOLD":  "1",
		"ECHO_CLIENT_RUN_SLEEP": "30",
	})
	setupEchoClient(t, e)
	wraps := clientWraps(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	waitRunning(t, e, j.ID)
	waitClientCommand(t, e, wraps)
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	e.waitJob(t, j.ID, jobs.StateCanceled)
	// The cancel stopped the prefix's wineserver, and the held job never
	// reports done afterwards.
	time.Sleep(300 * time.Millisecond)
	if got := pollJob(t, e, j.ID, time.Second); got.State != jobs.StateCanceled {
		t.Fatalf("job state = %q, want canceled (a held job must not finish it)", got.State)
	}
	stops := findRunActions(runnerRecords(t, e), "stop")
	if len(stops) == 0 {
		t.Fatal("no runner stop action ran for the canceled client command")
	}
}

// A cancel that lands while the plugin still prepares its clientRun answer
// finds no command to stop: none may start afterwards.
func TestClientRunCanceledBeforeItsAnswer(t *testing.T) {
	e := clientRunEnv(t, map[string]string{"ECHO_CLIENT_RUN_HOLD": "1", "ECHO_CLIENT_RUN_SLEEP": "30"})
	setupEchoClient(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	started := waitRunning(t, e, j.ID)
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	waitClientRunOver(t, e)
	// The answer to the canceled job's game.install comes now. (The queue's
	// own start may still be on its way too: neither leaves a command.)
	_ = e.a.startInstallLike(context.Background(), started, installParams(started, nil))
	waitClientRunOver(t, e)
}

// Cancel, then Retry: what an earlier start of the job left behind (a late
// answer, the wait for its plugin's word) never touches the new one, though
// both are the job's first attempt.
func TestClientRunRetryIsAnotherStart(t *testing.T) {
	e := clientRunEnv(t, map[string]string{"ECHO_CLIENT_RUN_HOLD": "1", "ECHO_CLIENT_RUN_SLEEP": "30"})
	setupEchoClient(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	first := waitRunning(t, e, j.ID)
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	waitClientRunOver(t, e)
	if err := e.a.RetryJob(j.ID); err != nil {
		t.Fatal(err)
	}
	second := waitRunning(t, e, j.ID)
	if first.Attempts != second.Attempts {
		t.Fatalf("attempts %d then %d: Retry no longer starts counting afresh", first.Attempts, second.Attempts)
	}
	if e.a.jobStillRuns(first) || !e.a.jobStillRuns(second) {
		t.Fatal("the canceled start passes for the retried one")
	}
	e.a.pluginEndWait = 300 * time.Millisecond
	e.a.awaitPluginEnd(first)
	if got := jobNow(e, j.ID); got.State != jobs.StateRunning {
		t.Fatalf("the canceled start ended the retried job: %s %q", got.State, got.Error)
	}
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	waitClientRunOver(t, e)
}

// clientOwnsLocation skips the job's installDir: the game lands in the
// client prefix instead, and the folders the queue created for the job are
// removed again while still empty, parents included.
func TestClientRunClientOwnsLocation(t *testing.T) {
	e := clientRunEnv(t, map[string]string{
		"ECHO_CLIENT_RUN_OWNS":    "1",
		"ECHO_CLIENT_RUN_DONE_MS": "200",
	})
	setupEchoClient(t, e)
	folder := filepath.Join(e.root, "CustomGames", "tiny")
	game := tinyInstallGame()
	j, err := e.a.InstallGameTo(game, folder)
	if err != nil {
		t.Fatalf("InstallGameTo: %v", err)
	}
	e.waitJob(t, j.ID, jobs.StateDone)
	if _, err := os.Stat(filepath.Dir(folder)); !os.IsNotExist(err) {
		t.Fatalf("job's install folder or its new parent still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(clientPrefix(t, e), "drive_c", "echo-client", "games", "tiny", "game.sh")); err != nil {
		t.Fatalf("client-owned game.sh: %v", err)
	}
}

// A folder that was there before the job stays, even empty: only what the
// queue created for the job is removed.
func TestClientRunClientOwnsLocationKeepsAFolderThatWasThere(t *testing.T) {
	e := clientRunEnv(t, map[string]string{
		"ECHO_CLIENT_RUN_OWNS":    "1",
		"ECHO_CLIENT_RUN_DONE_MS": "200",
	})
	setupEchoClient(t, e)
	folder := filepath.Join(e.root, "CustomGames", "tiny")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	j, err := e.a.InstallGameTo(tinyInstallGame(), folder)
	if err != nil {
		t.Fatalf("InstallGameTo: %v", err)
	}
	e.waitJob(t, j.ID, jobs.StateDone)
	if _, err := os.Stat(folder); err != nil {
		t.Fatalf("the user's empty folder was removed: %v", err)
	}
}

// While a clientRun job runs, the client's games refuse to launch.
func TestClientRunLaunchRefused(t *testing.T) {
	e := clientRunEnv(t, map[string]string{"ECHO_CLIENT_RUN_HOLD": "1"})
	setupEchoClient(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	waitRunning(t, e, j.ID)
	// The job runs from the moment the plugin is asked; that its client does
	// the work is known once the plugin has answered.
	for deadline := time.Now().Add(30 * time.Second); !e.a.clientRunHolding("echo"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the client run never started")
		}
	}
	if _, err := e.a.LaunchGame(wineGame()); apperr.CodeOf(err) != "game.clientRunBusy" {
		t.Fatalf("launch during a clientRun job: %v, want game.clientRunBusy", err)
	}
	if _, err := e.a.LaunchGame(wineGameDirect()); apperr.CodeOf(err) != "game.clientRunBusy" {
		t.Fatalf("unflagged launch during a clientRun job: %v, want game.clientRunBusy", err)
	}
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	e.waitJob(t, j.ID, jobs.StateCanceled)
}

// A 1.22 plugin can't answer clientRun: the core rejects it with a
// readable error instead of running anything.
func TestClientRunOldPluginRejected(t *testing.T) {
	e := wineClientEnv(t, map[string]string{"ECHO_CLIENT_RUN": "1"})
	setupEchoClient(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		got := pollJob(t, e, j.ID, 30*time.Second)
		if got.State == jobs.StateFailed {
			if !strings.Contains(got.Error, "1.23") {
				t.Fatalf("job error = %q, want the 1.23 rejection", got.Error)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("job state = %q, want failed", got.State)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Starting a clientRun while the client's game runs is refused: killing the
// prefix's wineserver would take the game with it.
func TestClientRunRefusedWhileGameRuns(t *testing.T) {
	e := clientRunEnv(t, map[string]string{"ECHO_CLIENT_RUN_HOLD": "1"})
	setupEchoClient(t, e)
	if _, err := e.a.LaunchGame(wineGame()); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	ev := waitSessionState(t, e, wineGame().ID, "running")
	parent := parentPid(t, ev.PID)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		got := pollJob(t, e, j.ID, 30*time.Second)
		if got.State == jobs.StateFailed {
			if !strings.Contains(got.Error, "running a game") {
				t.Fatalf("job error = %q, want the running-game refusal", got.Error)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job state = %q, want failed", got.State)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := e.a.StopGame(wineGame().ID); err != nil {
		t.Fatalf("StopGame: %v", err)
	}
	waitSessionState(t, e, wineGame().ID, "stopped")
	_ = killProcess(parent)
}

// Canceling a clientRun while a client session is live kills the command
// but never stops the prefix's wineserver: the game keeps running.
func TestClientRunCancelSkipsWineserverWhileSessionLive(t *testing.T) {
	e := clientRunEnv(t, map[string]string{"ECHO_CLIENT_RUN_HOLD": "1"})
	setupEchoClient(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	waitRunning(t, e, j.ID)
	e.a.noteWineSession(wineGame().ID, "echo")
	t.Cleanup(func() { e.a.clearWineSession(wineGame().ID) })
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	e.waitJob(t, j.ID, jobs.StateCanceled)
	if stops := findRunActions(runnerRecords(t, e), "stop"); len(stops) != 0 {
		t.Fatalf("runner stop ran while a client session was live: %v", stops)
	}
}

// A plugin that exits mid-clientRun can't end the job: the core stops the
// command and fails the job with a clear message instead of requeueing it.
func TestClientRunPluginExitFailsJob(t *testing.T) {
	e := clientRunEnv(t, map[string]string{
		"ECHO_CLIENT_RUN_HOLD":  "1",
		"ECHO_CLIENT_RUN_SLEEP": "30",
	})
	setupEchoClient(t, e)
	wraps := clientWraps(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	waitRunning(t, e, j.ID)
	waitClientCommand(t, e, wraps)
	e.a.failClientRuns("echo")
	got := e.waitJob(t, j.ID, jobs.StateFailed)
	if got.ErrorCode != "client.runPluginStopped" || got.ErrorParams["actionFr"] != "l'installation" ||
		!strings.Contains(got.Error, "stopped during the install") {
		t.Fatalf("job error = %q, want the stopped-plugin failure", got.Error)
	}
	// The command was stopped (no session lives, so the wineserver stop ran).
	if stops := findRunActions(runnerRecords(t, e), "stop"); len(stops) == 0 {
		t.Fatal("no runner stop action ran for the stopped client command")
	}
}
