//go:build !windows

package app

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"platypus/internal/apperr"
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

// A pause lets the plugin quit its client before anything is stopped. The
// same job, resumed while the client still quits, waits for it and then runs
// its client again.
func TestPauseLetsTheClientQuit(t *testing.T) {
	c := newQuittingClient(t)
	e := quittingEnv(t, wineClientVerifyManifest, echoIsolation, c)
	runs := directRuns(t, e, c.script())
	setupEchoClient(t, e)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	first := <-runs
	time.Sleep(200 * time.Millisecond) // the shell sets its trap
	paused := make(chan error, 1)
	go func() { paused <- e.a.PauseJob(j.ID) }()
	e.waitJob(t, j.ID, jobs.StatePaused)
	if err := e.a.ResumeJob(j.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if got := jobNow(e, j.ID); got.State != jobs.StateQueued {
		t.Errorf("the job resumed while its client still quits is %s, want it waiting", got.State)
	}
	if err := <-paused; err != nil {
		t.Fatalf("PauseJob: %v", err)
	}
	if !gone(first.Process.Pid) {
		t.Fatal("the paused job's client still runs")
	}
	if ended := c.ended(); ended != "saved" {
		t.Fatalf("the paused job's client ended %q, want it to quit by itself", ended)
	}
	select {
	case <-runs:
	case <-time.After(10 * time.Second):
		t.Fatalf("the resumed job never ran its client again: %+v", jobNow(e, j.ID))
	}
	time.Sleep(200 * time.Millisecond)
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	if ended := c.ended(); ended != "saved" {
		t.Fatalf("the canceled job's client ended %q, want it to quit by itself", ended)
	}
	if got := jobNow(e, j.ID); got.State != jobs.StateCanceled {
		t.Fatalf("job = %s %q, want canceled", got.State, got.Error)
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
			j, err := e.a.InstallGame(tinyInstallGame())
			if err != nil {
				t.Fatalf("InstallGame: %v", err)
			}
			<-runs
			time.Sleep(200 * time.Millisecond)
			start := time.Now()
			if err := e.a.CancelJob(j.ID); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took < tc.least || took > tc.most {
				t.Errorf("the cancel took %v, want %v to %v", took, tc.least, tc.most)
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
