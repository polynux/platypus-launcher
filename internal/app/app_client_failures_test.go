//go:build !windows

package app

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/jobs"
	"platypus/internal/plugins"
	"platypus/internal/stores"
	"platypus/internal/types"
)

// A client command that exits with an error fails its job coded, so the UI
// says it in the user's language.
func TestClientRunExitErrorIsCoded(t *testing.T) {
	e := clientRunEnv(t, map[string]string{"ECHO_CLIENT_RUN_HOLD": "1"})
	setupEchoClient(t, e)
	// The command runs with the core's environment: sleep refuses this.
	t.Setenv("ECHO_CLIENT_RUN_SLEEP", "never")
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	got := e.waitJob(t, j.ID, jobs.StateFailed)
	if got.ErrorCode != "client.runFailed" || got.ErrorParams["client"] != "Echo" || got.ErrorParams["error"] != "exit status 1" {
		t.Fatalf("job = %q %q %v, want client.runFailed", got.Error, got.ErrorCode, got.ErrorParams)
	}
}

// So does an installer that exits with an error, or never starts.
func TestClientInstallerErrorIsCoded(t *testing.T) {
	e := clientRunEnv(t, nil)
	for _, exe := range []string{"false", filepath.Join(t.TempDir(), "missing")} {
		err := e.a.runClientInstaller(context.Background(), types.Job{Source: "echo"}, "Echo", &stores.ClientSetup{}, &prepared{args: []string{exe}})
		if apperr.CodeOf(err) != "client.runFailed" || apperr.ParamsOf(err)["client"] != "Echo" {
			t.Errorf("%s: %v (code %q), want client.runFailed", exe, err, apperr.CodeOf(err))
		}
	}
}

func TestClientFailedKeepsTheCausesCode(t *testing.T) {
	err := clientFailed("client command", "Echo", apperr.New("client.isolationTool", "needs pasta", map[string]string{"tool": "pasta"}))
	if apperr.CodeOf(err) != "client.isolationTool" || err.Error() != "client command: needs pasta" {
		t.Errorf("%v (code %q), want the cause's own", err, apperr.CodeOf(err))
	}
}

// heldBackend starts every job and never ends it.
type heldBackend struct{}

func (heldBackend) Size(context.Context, types.Job) (plugins.InstallSize, error) {
	return plugins.InstallSize{}, errors.New("unused")
}
func (heldBackend) Start(context.Context, types.Job) error  { return nil }
func (heldBackend) Cancel(context.Context, types.Job) error { return nil }

// goneJob is an app with the running job of a plugin that isn't there.
func goneJob(t *testing.T) (*App, types.Job) {
	t.Helper()
	a, _ := cloudApp(t, nil, nil)
	q, err := jobs.Open(filepath.Join(t.TempDir(), "jobs.json"), heldBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.jobs = q
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); q.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	// An uninstall asks for no size.
	j, err := q.Add(jobs.KindUninstall, "gone", "p.gone.1", "1", "Game", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return a, waitQueued(t, a, j.ID, jobs.StateRunning)
}

func waitQueued(t *testing.T, a *App, id, state string) types.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		for _, j := range a.jobs.List() {
			if j.ID == id && j.State == state {
				return j
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s never reached %s: %+v", id, state, a.jobs.List())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestClientRunOfAGonePluginIsCoded(t *testing.T) {
	a, j := goneJob(t)
	a.runClientRun(context.Background(), j, plugins.InstallAnswer{}, &stores.ClientRun{})
	if got := waitQueued(t, a, j.ID, jobs.StateFailed); got.ErrorCode != "plugin.unknown" || got.ErrorParams["id"] != "gone" {
		t.Errorf("job = %q %q %v, want plugin.unknown", got.Error, got.ErrorCode, got.ErrorParams)
	}
}

func TestAStoppedPluginsJobIsCoded(t *testing.T) {
	a, j := goneJob(t)
	a.failStoppedJobs()
	if got := waitQueued(t, a, j.ID, jobs.StateFailed); got.ErrorCode != "jobs.pluginStopped" || got.Error != "the plugin was stopped (removed)" {
		t.Errorf("job = %q %q, want jobs.pluginStopped", got.Error, got.ErrorCode)
	}
}
