package app

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"platypus/internal/dataplug"
	"platypus/internal/jobs"
	"platypus/internal/ledger"
	"platypus/internal/plugins"
	"platypus/internal/session"
	"platypus/internal/settings"
	"platypus/internal/stores"
	"platypus/internal/testenv"
	"platypus/internal/types"
)

// fixturesEnv is an App around the real echo plugin, wired for installs and
// launches: settings, queue, ledger, sessions with an event channel, and the
// store registry.
type fixturesEnv struct {
	a      *App
	events chan types.SessionEvent
	root   string
}

const fixturesManifest = `{"id":"echo","name":"Echo","version":"1.0.0","manifestVersion":1,
	"protocol":{"versions":["1.0","1.1","1.2","1.3","1.4","1.5","1.6","1.7","1.8","1.9","1.10","1.11","1.12","1.13","1.14","1.15","1.16"]},"store":"echo","exec":"bin/platypus-echo-app",
	"capabilities":["library","install","launch","auth","discard","playtime"]}`

// fixturesApp is a fixturesEnv without a runner. env adds to the plugins'
// environment, such as echo's behaviour knobs.
func fixturesApp(t *testing.T, env map[string]string) *fixturesEnv {
	t.Helper()
	return fixturesAppWith(t, env, fixturesManifest, false)
}

// fixturesAppWith is fixturesApp with echo's manifest given, and the fake
// runner when a test starts Windows programs.
func fixturesAppWith(t *testing.T, env map[string]string, manifest string, runner bool) *fixturesEnv {
	t.Helper()
	root := t.TempDir()
	st, err := settings.OpenWithHome(filepath.Join(root, "settings.json"), root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetGamesFolder(filepath.Join(root, "Games")); err != nil {
		t.Fatal(err)
	}
	events := make(chan types.SessionEvent, 64)
	a := &App{settings: st, ctx: context.Background(), optHome: root, data: dataplug.NewRegistry()}
	if a.ledger, err = ledger.Open(filepath.Join(root, "install-history.json")); err != nil {
		t.Fatal(err)
	}
	pluginsDir := filepath.Join(root, "plugins")
	merged := map[string]string{"ECHO_STEP_MS": "2", "FAKE_RUNNER_RECORD": filepath.Join(root, "runner-record.jsonl")}
	maps.Copy(merged, env)
	a.plugins = plugins.NewManager(plugins.Options{
		Dir: pluginsDir, LogDir: filepath.Join(root, "logs"), DataDir: filepath.Join(root, "data"), Settings: st,
		Home: root, Env: merged,
		OnNotify: a.pluginNotify,
		OnExit:   func(id string, _ error) { a.failClientRuns(id) },
	})
	t.Cleanup(a.plugins.Shutdown)
	// Once the queue stopped (below), end what client commands are left: one
	// still writes into the test's folders while they are deleted.
	t.Cleanup(func() {
		a.waitClientQuits()
		a.clientRunMu.Lock()
		ids := slices.Collect(maps.Keys(a.clientRunSource))
		a.clientRunMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		for _, id := range ids {
			a.clientRuns.stop(ctx, id)
		}
	})
	installEchoApp(t, pluginsDir)
	mustWrite(t, filepath.Join(pluginsDir, "echo", "plugin.json"), []byte(manifest), 0o644)
	approved := []string{"echo"}
	if runner {
		installFakeRunner(t, pluginsDir)
		approved = append(approved, "runner")
	}
	if _, err := a.plugins.Discover(); err != nil {
		t.Fatal(err)
	}
	for _, id := range approved {
		if err := a.plugins.Approve(id); err != nil {
			t.Fatal(err)
		}
	}
	a.jobs, err = jobs.Open(filepath.Join(root, "jobs.json"), jobBackend{a}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.jobs.SetOnInstalled(a.recordInstall)
	a.jobs.SetOnFinished(a.jobFinished)
	a.jobs.SetOnEnded(a.jobEnded)
	a.jobs.SetWaits(a.jobWaits)
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.jobs.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })
	t.Cleanup(func() { a.autoChecks.Wait() }) // a background update check can still queue a job
	a.sessions = session.NewTracker(func(e types.SessionEvent) {
		events <- e
		a.playSession(e)
	})
	a.sessions.SetLogDir(filepath.Join(root, "logs"))
	a.stores = stores.NewRegistry(a.pluginStores)
	if err := a.plugins.Call(context.Background(), "echo", "auth.complete",
		map[string]any{"fields": map[string]string{"code": "letmein"}}, nil); err != nil {
		t.Fatal(err)
	}
	return &fixturesEnv{a: a, events: events, root: root}
}

const fakeRunnerManifest = `{"id":"runner","name":"Fake runner","version":"1.0.0","manifestVersion":1,
	"protocol":{"versions":["1.17"],"transport":"jsonrpc-stdio"},
	"exec":"bin/platypus-fake-runner","capabilities":["runner"]}`

func installFakeRunner(t *testing.T, pluginsDir string) {
	t.Helper()
	dir := filepath.Join(pluginsDir, "runner")
	mustDir(t, filepath.Join(dir, "bin"))
	bin := mustRead(t, testenv.Build(t, "platypus/internal/app/testdata/fakerunner"))
	mustWrite(t, filepath.Join(dir, "bin", "platypus-fake-runner"), bin, 0o755)
	mustWrite(t, filepath.Join(dir, "plugin.json"), []byte(fakeRunnerManifest), 0o644)
}

func (e *fixturesEnv) waitJob(t *testing.T, id, state string) types.Job {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		for _, j := range e.a.jobs.List() {
			if j.ID == id && (j.State == state || j.State == jobs.StateFailed) {
				if j.State != state {
					t.Fatalf("job %s ended %s: %s", id, j.State, j.Error)
				}
				return j
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s never reached %s: %+v", id, state, e.a.jobs.List())
	return types.Job{}
}

func (e *fixturesEnv) install(t *testing.T, storeID, title string) types.Game {
	t.Helper()
	game := types.Game{ID: stores.GameID("echo", storeID), Source: "echo", Store: "echo",
		StoreAppID: storeID, Title: title, Installable: true}
	j, err := e.a.InstallGame(game)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(t, j.ID, jobs.StateDone)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p, _ := e.a.plugins.Plugin("echo")
	s := stores.NewPlugin(e.a.plugins, p, func() []string {
		return e.a.plugins.Folders("echo", e.a.settings.GamesFolder())
	})
	lib, err := s.Library(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range lib {
		if g.StoreAppID == storeID {
			if !g.IsInstalled {
				t.Fatalf("%s not installed after its job", storeID)
			}
			return g
		}
	}
	t.Fatalf("%s not listed after install", storeID)
	return types.Game{}
}

// A fixture crash game run through the App leaves the abnormal exit in the
// session log, and the core's crash hints read it back (#46).
func TestFixtureCrashGameProducesHintsThroughTheApp(t *testing.T) {
	e := fixturesApp(t, map[string]string{
		"ECHO_FIXTURES": `{"crash-vcrun":{"mode":"crash","log":"vcruntime","afterMs":200}}`,
	})
	g := e.install(t, "crash-vcrun", "Echo crash-vcrun")
	e.launchUntilFailed(t, g)
	installTestRunnerPlugin(t, e.a)
	got := e.a.GameCrashHints(g)
	if got == nil || len(got.Hints) == 0 {
		t.Fatalf("GameCrashHints = %+v, want the crash hints", got)
	}
	if got.Hints[0].Rule != "vcredist" || got.Hints[0].Param != "vcruntime140_1.dll" {
		t.Fatalf("first hint = %+v, want the vcruntime vcredist hint", got.Hints[0])
	}
	if got.Log == "" {
		t.Fatal("hints name no log")
	}
}

func installTestRunnerPlugin(t *testing.T, a *App) {
	t.Helper()
	dir := filepath.Join(a.plugins.Dir(), "runner")
	bin := filepath.Join(dir, "bin", "platypus-runner")
	mustDir(t, filepath.Dir(bin))
	mustWrite(t, bin, mustRead(t, testenv.Build(t, "platypus/plugins/runner")), 0o755)
	mustWrite(t, filepath.Join(dir, "plugin.json"), mustRead(t, repoPath("plugins/runner/plugin.json")), 0o644)
	if _, err := a.plugins.Discover(); err != nil {
		t.Fatal(err)
	}
	if err := a.plugins.Approve("runner"); err != nil {
		t.Fatal(err)
	}
}

// A fixture that exits 0 at once is a short clean run: no failed session,
// no crash hints.
func TestFixtureCleanExitHasNoHints(t *testing.T) {
	e := fixturesApp(t, map[string]string{
		"ECHO_FIXTURES": `{"quick-ok":{"mode":"exit0"}}`,
	})
	g := e.install(t, "quick-ok", "Echo quick-ok")
	if _, err := e.a.LaunchGame(g); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	deadline := time.After(20 * time.Second)
	for {
		select {
		case ev := <-e.events:
			if ev.GameID == g.ID && (ev.State == "stopped" || ev.State == "failed") {
				if ev.State == "failed" {
					t.Fatalf("a clean exit reported failed: %q", ev.Message)
				}
				if got := e.a.GameCrashHints(g); got != nil {
					t.Fatalf("GameCrashHints = %+v, want nil for a clean run", got)
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for the stopped launch")
		}
	}
}

// launchUntilFailed launches g and waits for its session to end abnormally.
func (e *fixturesEnv) launchUntilFailed(t *testing.T, g types.Game) {
	t.Helper()
	if _, err := e.a.LaunchGame(g); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	deadline := time.After(20 * time.Second)
	for {
		select {
		case ev := <-e.events:
			if ev.GameID == g.ID && ev.State == "failed" {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for the failed launch")
		}
	}
}

// With no prefixes folder chosen, the runner looks for a game's prefix in the
// default folder, the one the launch uses, so winetricks is offered (#46).
func TestCrashHintsOfferWinetricksForTheDefaultPrefixesFolder(t *testing.T) {
	bin := t.TempDir()
	mustWrite(t, filepath.Join(bin, "winetricks"), []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	e := fixturesApp(t, map[string]string{
		"ECHO_FIXTURES": `{"crash-vcrun":{"mode":"crash","log":"vcruntime","afterMs":200}}`,
	})
	g := e.install(t, "crash-vcrun", "Echo crash-vcrun")
	if e.a.prefixesFolder() != "" {
		t.Fatalf("prefixes folder = %q, want the default", e.a.prefixesFolder())
	}
	prefix := filepath.Join(e.a.effectivePrefixesFolder(), g.ID)
	mustDir(t, prefix)
	e.launchUntilFailed(t, g)
	installTestRunnerPlugin(t, e.a)
	got := e.a.GameCrashHints(g)
	if got == nil || !got.Winetricks {
		t.Fatalf("GameCrashHints = %+v, want winetricks offered for the prefix in the default folder", got)
	}
}
