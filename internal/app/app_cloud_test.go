package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/cloudsync"
	"platypus/internal/jobs"
	"platypus/internal/plugins"
	"platypus/internal/savebackup"
	"platypus/internal/session"
	"platypus/internal/settings"
	"platypus/internal/stores"
	"platypus/internal/types"
)

const echoCloudManifest = `{"id":"echo","name":"Echo","version":"1.0.0","manifestVersion":1,
	"protocol":{"versions":["1.0","1.1","1.2"]},"store":"echo","exec":"bin/platypus-echo-app",
	"requires":[{"bin":"sleep"}],
	"capabilities":["library","install","launch","auth","cloud-saves"]}`

type cloudEvents struct {
	mu   sync.Mutex
	list []types.CloudEvent
}

func (c *cloudEvents) emit(e types.CloudEvent) {
	c.mu.Lock()
	c.list = append(c.list, e)
	c.mu.Unlock()
}

func (c *cloudEvents) find(kind string) *types.CloudEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.list) - 1; i >= 0; i-- {
		if c.list[i].Kind == kind {
			e := c.list[i]
			return &e
		}
	}
	return nil
}

// await is find, waiting up to 2 s: some events are emitted just after the
// step that causes them returns.
func (c *cloudEvents) await(kind string) *types.CloudEvent {
	deadline := time.Now().Add(2 * time.Second)
	for {
		if e := c.find(kind); e != nil || time.Now().After(deadline) {
			return e
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// cloudApp is an App wired to the real echo plugin and a real cloud orchestrator.
func cloudApp(t *testing.T, protocols []plugins.Version, env map[string]string) (*App, *cloudEvents) {
	t.Helper()
	home := t.TempDir()
	root := t.TempDir()
	trust, err := settings.OpenWithHome(filepath.Join(root, "settings.json"), home)
	if err != nil {
		t.Fatal(err)
	}
	pluginsDir := filepath.Join(root, "plugins")
	installEchoApp(t, pluginsDir)
	mustWrite(t, filepath.Join(pluginsDir, "echo", "plugin.json"), []byte(echoCloudManifest), 0o644)
	// Echo Tiny is installed and echo is logged in: the library names its folder,
	// and cloud saves are read from there.
	installed := filepath.Join(root, "Games", "tiny")
	mustDir(t, installed)
	state := fmt.Sprintf(`{"loggedIn":true,"installed":{"tiny":%q}}`, installed)
	mustDir(t, filepath.Join(root, "data", "echo"))
	mustWrite(t, filepath.Join(root, "data", "echo", "state.json"), []byte(state), 0o644)
	a := &App{settings: trust, ctx: context.Background(), optHome: home}
	a.plugins = plugins.NewManager(plugins.Options{
		Dir: pluginsDir, LogDir: filepath.Join(root, "logs"), DataDir: filepath.Join(root, "data"), Settings: trust,
		Home: home, Env: env, Protocols: protocols, OnNotify: a.pluginNotify,
	})
	t.Cleanup(a.plugins.Shutdown)
	if _, err := a.plugins.Discover(); err != nil {
		t.Fatal(err)
	}
	if err := a.plugins.Approve("echo"); err != nil {
		t.Fatal(err)
	}
	ev := &cloudEvents{}
	a.cloud = cloudsync.New(cloudsync.Options{
		Backend: cloudBackend{a}, Settings: trust, StatePath: filepath.Join(root, "cloud.json"),
		Emit: ev.emit, StableDelay: time.Millisecond, Online: a.netOnline,
	})
	t.Cleanup(func() { a.cloud.Shutdown(5 * time.Second) })
	a.sessions = session.NewTracker(func(types.SessionEvent) {})
	a.sessions.SetLogDir(filepath.Join(root, "logs"))
	a.stores = stores.NewRegistry(a.pluginStores)
	return a, ev
}

// echoGame is Echo Tiny as the library lists it (cloudApp installs it).
func echoGame(t *testing.T, a *App) types.Game {
	t.Helper()
	var res plugins.LibraryList
	if err := a.plugins.Call(context.Background(), "echo", "library.list", nil, &res); err != nil {
		t.Fatal(err)
	}
	for _, g := range res.Games {
		if g.ID == "tiny" {
			return types.Game{ID: "p.echo.tiny", Source: "echo", Store: "echo", StoreAppID: "tiny", Title: "Echo Tiny",
				InstallDir: g.InstallPath, IsInstalled: g.Installed, Native: true}
		}
	}
	t.Fatal("echo has no tiny game")
	return types.Game{}
}

func echoCalls(t *testing.T, a *App) map[string]int {
	t.Helper()
	var calls map[string]int
	if err := a.plugins.Call(context.Background(), "echo", "calls", nil, &calls); err != nil {
		t.Fatal(err)
	}
	return calls
}

func TestCloudGameNeedsThePluginTheCapabilityAndTheGameFeature(t *testing.T) {
	t.Parallel()
	a, _ := cloudApp(t, nil, nil)
	g := echoGame(t, a)
	if _, err := a.plugins.Initialize(context.Background(), "echo"); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.cloudGame(g); !ok {
		t.Fatal("an echo game should have cloud saves")
	}
	g.Features = []string{"install"}
	if _, ok := a.cloudGame(g); ok {
		t.Fatal("the game's features leave out cloud-saves")
	}
	for _, src := range []string{"", "steam", "custom", "no-such-plugin"} {
		other := echoGame(t, a)
		other.Source = src
		if _, ok := a.cloudGame(other); ok {
			t.Fatalf("source %q has no cloud saves", src)
		}
	}
	if info := a.GetCloudInfo(g); info.Mode != types.CloudOff {
		t.Fatalf("a game without cloud saves reports mode %q", info.Mode)
	}
}

func TestAProtocol11PluginGetsNoCloudCalls(t *testing.T) {
	t.Parallel()
	a, _ := cloudApp(t, []plugins.Version{{Major: 1, Minor: 0}, {Major: 1, Minor: 1}}, nil) // an older Platypus: speaks up to 1.1
	g := echoGame(t, a)
	if _, err := a.plugins.Initialize(context.Background(), "echo"); err != nil {
		t.Fatal(err)
	}
	if rt := a.plugins.Runtime("echo"); rt.Protocol != "1.1" || a.plugins.Has("echo", "cloud-saves") {
		t.Fatalf("runtime %+v", rt)
	}
	if _, ok := a.cloudGame(g); ok {
		t.Fatal("cloudGame accepted a plugin that settled on 1.1")
	}
	if _, err := a.CheckCloudSaves(g); err == nil {
		t.Fatal("Check worked for a 1.1 plugin")
	}
	if _, _, blocked := a.cloudBeforeLaunch(g, false); blocked {
		t.Fatal("a plugin without cloud saves blocked the launch")
	}
	if n := echoCalls(t, a); n["cloud.status"]+n["cloud.pull"]+n["cloud.push"]+n["cloud.resolve"] != 0 {
		t.Fatalf("cloud.* reached a 1.1 plugin: %v", n)
	}
}

func TestPreLaunchPullsThenTheExitPushes(t *testing.T) {
	t.Parallel()
	a, ev := cloudApp(t, nil, map[string]string{"ECHO_CLOUD": "pending"})
	g := echoGame(t, a)
	push, msg, blocked := a.cloudBeforeLaunch(g, false)
	if blocked || push == nil {
		t.Fatalf("blocked %v (%s), push %v", blocked, msg.Message, push)
	}
	info := a.GetCloudInfo(g)
	if info.Status == nil || info.Status.Counts.Download != 0 || info.Status.Counts.Upload != 1 || info.Status.State != types.CloudStatePending {
		t.Fatalf("after the pull the download should be done and the upload still owed: %+v", info.Status)
	}
	if calls := echoCalls(t, a); calls["cloud.pull"] != 1 {
		t.Fatalf("calls %v", calls)
	}

	// The game runs and exits; the exit callback pushes what is left.
	opts := push.options()
	if _, err := a.sessions.StartDirect(g.ID, exec.Command("true"), "true", nil, opts...); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for ev.find(types.CloudEvPushed) == nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	e := ev.find(types.CloudEvPushed)
	if e == nil || e.Status == nil || e.Status.State != types.CloudStateSynced {
		t.Fatalf("no pushed event")
	}
	if got := a.cloud.PendingPushes(); len(got) != 0 {
		t.Fatalf("still owed: %+v", got)
	}
	if calls := echoCalls(t, a); calls["cloud.push"] != 1 {
		t.Fatalf("calls %v", calls)
	}
}

func TestPreLaunchConflictBlocksUntilResolved(t *testing.T) {
	t.Parallel()
	a, ev := cloudApp(t, nil, map[string]string{"ECHO_CLOUD": "conflict2"})
	g := echoGame(t, a)
	push, msg, blocked := a.cloudBeforeLaunch(g, false)
	if !blocked || push != nil || msg.Message == "" {
		t.Fatalf("a conflict must block the launch: blocked %v, %q", blocked, msg.Message)
	}
	e := ev.find(types.CloudEvPrompt)
	if e == nil || e.Prompt != types.CloudPromptConflict || e.Status == nil || len(e.Status.Conflicts) != 2 {
		t.Fatalf("prompt %+v", e)
	}
	first := e.Status.Conflicts[0]
	if first.Local.Size == 0 || first.Remote.Machine == "" {
		t.Fatalf("the dialog needs both sides' sizes, dates and the other machine: %+v", first)
	}

	// Settle one file; the other stays a conflict and still blocks.
	info, err := a.ResolveCloudSaves(g, map[string]string{first.Path: "remote"})
	if err != nil || info.Status == nil || info.Status.Counts.Conflict != 1 {
		t.Fatalf("%+v, %v", info.Status, err)
	}
	if _, _, blocked := a.cloudBeforeLaunch(g, false); !blocked {
		t.Fatal("one conflict left, the launch went through")
	}
	rest := info.Status.Conflicts[0].Path
	info, err = a.ResolveCloudSaves(g, map[string]string{rest: "local"})
	if err != nil || info.Status.State != types.CloudStatePending || info.Status.Counts.Upload != 1 {
		t.Fatalf("%+v, %v", info.Status, err)
	}
	if _, _, blocked := a.cloudBeforeLaunch(g, false); blocked {
		t.Fatal("still blocked after every file was settled")
	}
	if info.Status.BackupDir == "" {
		t.Fatal("a cloud copy replaced a local file, but the backup folder isn't reported")
	}
}

func TestOfflineAsksAndLaunchAnywayLaunches(t *testing.T) {
	t.Parallel()
	a, ev := cloudApp(t, nil, map[string]string{"ECHO_CLOUD": "offline"})
	g := echoGame(t, a)
	if _, msg, blocked := a.cloudBeforeLaunch(g, false); !blocked || msg.Code != "launch.cloudChoice" {
		t.Fatalf("blocked %v %+v, want the coded notice", blocked, msg)
	}
	if e := ev.find(types.CloudEvPrompt); e == nil || e.Prompt != types.CloudPromptOffline {
		t.Fatalf("%+v", e)
	}
	// "Launch anyway" is the same launch, granted for this one call.
	if _, _, blocked := a.cloudBeforeLaunch(g, true); blocked {
		t.Fatal("launch anyway didn't launch")
	}
}

// A prompt hands back the pick of the launch it stopped, for its answer, and
// never the one of an earlier launch: an invite's Join brings none.
func TestCloudPromptCarriesItsOwnLaunchPick(t *testing.T) {
	t.Parallel()
	a, ev := cloudApp(t, nil, map[string]string{"ECHO_CLOUD": "offline"})
	var err error
	if a.jobs, err = jobs.Open(filepath.Join(t.TempDir(), "jobs.json"), jobBackend{a}, nil); err != nil {
		t.Fatal(err)
	}
	g := echoGame(t, a)
	mustWrite(t, filepath.Join(g.InstallDir, "game.sh"), []byte("#!/bin/sh\n"), 0o755)
	if err := a.plugins.AllowFolder("echo", g.InstallDir); err != nil {
		t.Fatal(err)
	}
	once := g
	once.LaunchPick = &types.LaunchPick{Kind: types.LaunchPickEntry, ID: "vulkan"}
	for _, launch := range []func() (types.Notice, error){
		func() (types.Notice, error) { return a.LaunchGame(once) },
		func() (types.Notice, error) { return a.LaunchWithArgs(g, "connect", "+connect 192.0.2.1", "") },
	} {
		if note, err := launch(); err != nil || note.Code != "launch.cloudChoice" {
			t.Fatalf("%+v, %v, want the launch to wait for the user", note, err)
		}
	}
	var picks []*types.LaunchPick
	var joins []*types.LaunchJoin
	for _, e := range ev.list {
		if e.Kind == types.CloudEvPrompt {
			picks = append(picks, e.LaunchPick)
			joins = append(joins, e.Join)
		}
	}
	if len(picks) != 2 || picks[0] == nil || *picks[0] != *once.LaunchPick || picks[1] != nil {
		t.Fatalf("the prompts carry %+v, want the one-off pick, then none", picks)
	}
	if joins[0] != nil || joins[1] == nil || *joins[1] != (types.LaunchJoin{Kind: "connect", Connect: "+connect 192.0.2.1"}) {
		t.Fatalf("the prompts carry %+v, want no join, then the invite's", joins)
	}
}

// An invite's Join that stops on a cloud prompt still joins, whatever the
// answer: the prompt hands the join back and the answer launches with it.
func TestAnswersToACloudPromptKeepTheJoin(t *testing.T) {
	// No t.Parallel: a fake sleep on PATH is the store's client, and writes its arguments.
	bin := t.TempDir()
	clientArgs := filepath.Join(bin, "args")
	mustWrite(t, filepath.Join(bin, "sleep"), []byte("#!/bin/sh\nprintf '%s ' \"$@\" > '"+clientArgs+"'\n/bin/sleep 1\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	type answer func(a *App, g types.Game, join *types.LaunchJoin) (types.Notice, error)
	anyway := func(prompt string) answer {
		return func(a *App, g types.Game, join *types.LaunchJoin) (types.Notice, error) {
			return a.LaunchGameAnyway(g, prompt, join)
		}
	}
	keep := func(side string) answer {
		return func(a *App, g types.Game, join *types.LaunchJoin) (types.Notice, error) {
			if _, err := a.ResolveCloudSaves(g, map[string]string{"Profile/save.dat": side}); err != nil {
				return types.Notice{}, err
			}
			return a.LaunchWithArgs(g, join.Kind, join.Connect, join.LobbyID)
		}
	}
	viaClient := func(a *App, g types.Game, join *types.LaunchJoin) (types.Notice, error) {
		return a.LaunchGameViaClient(g, join)
	}
	conflict := map[string]string{"ECHO_CLOUD": "conflict"}
	offline := map[string]string{"ECHO_CLOUD": "offline"}
	client := map[string]string{"ECHO_CLOUD": "pending", "ECHO_CLOUD_CLIENT": "1"}
	for name, tc := range map[string]struct {
		env    map[string]string
		prompt string
		answer answer
		client bool
	}{
		"conflict, keep this device":   {conflict, types.CloudPromptConflict, keep("local"), false},
		"conflict, keep the cloud":     {conflict, types.CloudPromptConflict, keep("remote"), false},
		"conflict, launch anyway":      {conflict, types.CloudPromptConflict, anyway(types.CloudPromptConflict), false},
		"offline, launch anyway":       {offline, types.CloudPromptOffline, anyway(types.CloudPromptOffline), false},
		"client running, without sync": {client, types.CloudPromptClient, anyway(types.CloudPromptClient), false},
		"client running, through it":   {client, types.CloudPromptClient, viaClient, true},
	} {
		t.Run(name, func(t *testing.T) {
			a, ev := cloudApp(t, nil, tc.env)
			var err error
			if a.jobs, err = jobs.Open(filepath.Join(t.TempDir(), "jobs.json"), jobBackend{a}, nil); err != nil {
				t.Fatal(err)
			}
			g := echoGame(t, a)
			args := filepath.Join(t.TempDir(), "args")
			mustWrite(t, filepath.Join(g.InstallDir, "game.sh"), []byte("#!/bin/sh\nprintf '%s ' \"$@\" > '"+args+"'\n"), 0o755)
			if tc.client {
				args = clientArgs
			}
			if err := a.plugins.AllowFolder("echo", g.InstallDir); err != nil {
				t.Fatal(err)
			}
			if note, err := a.LaunchWithArgs(g, "connect", "+connect 192.0.2.1:27015", ""); err != nil || note.Code != "launch.cloudChoice" {
				t.Fatalf("%+v, %v, want the launch to wait for the user", note, err)
			}
			e := ev.find(types.CloudEvPrompt)
			if e == nil || e.Prompt != tc.prompt || e.Join == nil {
				t.Fatalf("prompt %+v, want %q with the join", e, tc.prompt)
			}
			// An unanswered (or canceled) prompt starts nothing.
			if _, err := os.Stat(args); err == nil || a.isRunning(g.ID) {
				t.Fatal("the game started before the answer")
			}
			// Nobody can swap the join for other arguments on the way back.
			bad := &types.LaunchJoin{Kind: "connect", Connect: "+exec x"}
			if _, err := a.LaunchGameAnyway(g, tc.prompt, bad); apperr.CodeOf(err) != "game.badJoinArg" {
				t.Fatalf("a bad join: %v, want game.badJoinArg", err)
			}
			if _, err := a.LaunchGameViaClient(g, bad); apperr.CodeOf(err) != "game.badJoinArg" {
				t.Fatalf("a bad join through the client: %v, want game.badJoinArg", err)
			}
			// A refused launch never tells `auto` mode to stop asking
			// (cloudApp's cloud.json, next to Games/).
			if state, _ := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(g.InstallDir)), "cloud.json")); strings.Contains(string(state), "confirmed") {
				t.Fatalf("a refused launch confirmed the game: %s", state)
			}
			if _, err := tc.answer(a, g, e.Join); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(20 * time.Second)
			for a.isRunning(g.ID) && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if got, err := os.ReadFile(args); err != nil || !strings.HasSuffix(string(got), "+connect 192.0.2.1:27015 ") {
				t.Fatalf("launched with %q, %v, want the join at the end", got, err)
			}
		})
	}
}

func TestLaunchWithoutAKnownFolderSkipsTheSyncAndSaysSo(t *testing.T) {
	t.Parallel()
	a, _ := cloudApp(t, nil, map[string]string{"ECHO_CLOUD": "pending"})
	g := echoGame(t, a)
	// A game the library doesn't list has no folder for Platypus to read saves from.
	g.ID = "p.echo.unknown"
	push, note, blocked := a.cloudBeforeLaunch(g, false)
	if blocked || push != nil {
		t.Fatalf("blocked %v, push %v", blocked, push)
	}
	if note.Message == "" || note.Code != "launch.cloudSkipped" {
		t.Fatalf("the skipped sync wasn't reported, or not coded: %+v", note)
	}
	if info := a.cloudInfo(g); info.Skipped == "" {
		t.Fatal("the cloud saves tab doesn't say the sync is skipped")
	}
	g.IsInstalled = false
	if info := a.cloudInfo(g); info.Skipped != "" {
		t.Fatalf("a game that isn't installed has no skipped sync to report: %q", info.Skipped)
	}
}

func TestTheStoreClientRunningMeansNoSync(t *testing.T) {
	t.Parallel()
	a, ev := cloudApp(t, nil, map[string]string{"ECHO_CLOUD": "pending", "ECHO_CLOUD_CLIENT": "1"})
	g := echoGame(t, a)
	_, note, blocked := a.cloudBeforeLaunch(g, false)
	e := ev.find(types.CloudEvPrompt)
	if !blocked || note.Code != "launch.cloudChoice" || e == nil || e.Prompt != types.CloudPromptClient || e.Client != "Echo client" {
		t.Fatalf("blocked %v %+v, %+v", blocked, note, e)
	}
	if calls := echoCalls(t, a); calls["cloud.pull"]+calls["cloud.push"] != 0 {
		t.Fatalf("synced while the client runs: %v", calls)
	}
	// The plugin can start the game through its client.
	s, _ := a.stores.Get("echo")
	launch, err := s.(stores.ClientLauncher).LaunchViaClient(context.Background(), g)
	if err != nil || launch.Client != "Echo client" || len(launch.Command) == 0 {
		t.Fatalf("%+v, %v", launch, err)
	}

	a2, ev2 := cloudApp(t, nil, map[string]string{"ECHO_CLOUD": "pending", "ECHO_CLOUD_CLIENT": "nolaunch"})
	if _, _, blocked := a2.cloudBeforeLaunch(g, false); blocked {
		t.Fatal("a client that can't start the game should not block it")
	}
	if e := ev2.find(types.CloudEvSkipped); e == nil || e.Client == "" || e.Message == "" {
		t.Fatalf("the banner needs a reason: %+v", e)
	}
}

func TestCancelStopsAPullInEcho(t *testing.T) {
	t.Parallel()
	a, ev := cloudApp(t, nil, map[string]string{"ECHO_CLOUD": "pending", "ECHO_CLOUD_DELAY_MS": "300"})
	g := echoGame(t, a)
	done := make(chan bool, 1)
	go func() {
		_, _, blocked := a.cloudBeforeLaunch(g, false)
		done <- blocked
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !a.CancelCloudSync(g.ID) {
		if time.Now().After(deadline) {
			t.Fatal("the pull never became cancelable")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case blocked := <-done:
		if !blocked {
			t.Fatal("a canceled pull still launched the game")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancel didn't end the launch step")
	}
	if ev.await(types.CloudEvCanceled) == nil {
		t.Fatal("no canceled event")
	}
	// Echo stopped: nothing was downloaded.
	info, err := a.CheckCloudSaves(g)
	if err != nil || info.Status.Counts.Download != 1 {
		t.Fatalf("%+v %v", info.Status, err)
	}
}

func TestProgressReachesTheEventsWhileEchoWorks(t *testing.T) {
	t.Parallel()
	a, ev := cloudApp(t, nil, map[string]string{"ECHO_CLOUD": "pending", "ECHO_CLOUD_DELAY_MS": "130"})
	g := echoGame(t, a)
	if _, _, blocked := a.cloudBeforeLaunch(g, false); blocked {
		t.Fatal("blocked")
	}
	// Progress is emitted while echo works; under load the emit can lag the
	// launch step's return, so poll instead of asserting immediately.
	deadline := time.Now().Add(5 * time.Second)
	for {
		e := ev.find(types.CloudEvProgress)
		if e != nil && e.GameID == g.ID && e.Phase != "" && e.Total != 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%+v", e)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCloudModesPerPluginAndPerGame(t *testing.T) {
	t.Parallel()
	a, _ := cloudApp(t, nil, nil)
	g := echoGame(t, a)
	if _, err := a.plugins.Initialize(context.Background(), "echo"); err != nil {
		t.Fatal(err)
	}
	if info := a.GetCloudInfo(g); info.Mode != types.CloudAsk || info.PluginMode != types.CloudAsk || info.GameMode != "" {
		t.Fatalf("defaults: %+v", info)
	}
	if err := a.SetCloudPluginMode("echo", types.CloudAuto); err != nil {
		t.Fatal(err)
	}
	if info := a.GetCloudInfo(g); info.Mode != types.CloudAuto {
		t.Fatalf("%+v", info)
	}
	if err := a.SetCloudGameMode(g.ID, types.CloudOff); err != nil {
		t.Fatal(err)
	}
	if info := a.GetCloudInfo(g); info.Mode != types.CloudOff || info.PluginMode != types.CloudAuto || info.GameMode != types.CloudOff {
		t.Fatalf("%+v", info)
	}
	if s := a.GetCloudSettings(); s.Plugins["echo"] != "auto" || s.Games[g.ID] != "off" {
		t.Fatalf("%+v", s)
	}
	// Off: no plugin call from the launch step.
	if _, _, blocked := a.cloudBeforeLaunch(g, false); blocked {
		t.Fatal("blocked")
	}
	if calls := echoCalls(t, a); calls["cloud.status"] != 0 {
		t.Fatalf("off mode called the plugin: %v", calls)
	}
	if err := a.SetCloudGameMode(g.ID, "sometimes"); err == nil {
		t.Fatal("accepted a nonsense mode")
	}
}

func TestResolveRefusesWhileTheGameRuns(t *testing.T) {
	t.Parallel()
	a, _ := cloudApp(t, nil, nil)
	g := echoGame(t, a)
	if _, err := a.sessions.StartDirect(g.ID, exec.Command("sleep", "30"), "sleep 30", nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.sessions.Stop(g.ID, true) })
	if info := a.GetCloudInfo(g); !info.Running {
		t.Fatalf("the running game isn't reported: %+v", info)
	}
	if _, err := a.ResolveCloudSaves(g, map[string]string{"save.dat": "local"}); err == nil {
		t.Fatal("resolve settled saves while the game runs")
	}
	if n := echoCalls(t, a); n["cloud.resolve"] != 0 {
		t.Fatalf("cloud.resolve reached the plugin while the game runs: %v", n)
	}
}

func TestTheCloudContextFallbackFollowsTheLaunchRule(t *testing.T) {
	t.Parallel()
	a, _ := cloudApp(t, nil, nil)
	// A runner this machine doesn't have: no launch can use Wine, whatever is installed.
	g := echoGame(t, a)
	g.Native = false
	g.Settings = types.GameSettings{RunnerID: "no-such-runner"}
	if _, err := a.prepareLaunch(g, true); err == nil {
		t.Fatal("the test needs a launch that can't be prepared")
	}
	// The prefix comes from the runner plugin's layout, not from the runner
	// being installed: a Windows game keeps its saves' prefix folder.
	installTestRunnerPlugin(t, a)
	cc, err := a.cloudContextFor(g)
	if err != nil {
		t.Fatal(err)
	}
	if cc.OS != "windows" {
		t.Fatalf("a Windows game without its runner picked %q, want its prefix", cc.OS)
	}
	if cc := a.cloudContext(g, savebackup.Prefix{Dir: "/prefix", User: "steamuser"}); cc.OS != "windows" {
		t.Fatalf("a prefix must be windows, got %q", cc.OS)
	}
}

func TestGameLaunchesTakeTurns(t *testing.T) {
	t.Parallel()
	a := &App{}
	g := types.Game{ID: "p.echo.tiny", Source: "echo", Store: "echo", StoreAppID: "tiny", Title: "Echo Tiny",
		InstallDir: t.TempDir(), IsInstalled: true, Native: true}
	unlock := a.lockGame(g.ID)
	acquired := make(chan struct{})
	trying := make(chan struct{})
	go func() {
		close(trying)
		u := a.lockGame(g.ID)
		close(acquired)
		u()
	}()
	// Make sure the second launch is actually trying before asserting it
	// blocks: under load 50ms may pass before it is even scheduled.
	select {
	case <-trying:
	case <-time.After(5 * time.Second):
		t.Fatal("second launch never started")
	}
	select {
	case <-acquired:
		t.Fatal("a second launch of the game ran beside the first")
	case <-time.After(500 * time.Millisecond):
	}
	unlock()
	select {
	case <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("second launch never acquired after unlock")
	}
}

// A borrowed game in use is refused by the store before the cloud step: the
// -32002 reaches the caller as it is, and no save is pulled or pushed for it.
func TestALaunchOfABorrowedGameInUseSkipsTheCloudStep(t *testing.T) {
	t.Parallel()
	a, _ := cloudApp(t, nil, map[string]string{"ECHO_FAMILY_IN_USE": "ana"})
	q, err := jobs.Open(filepath.Join(t.TempDir(), "jobs.json"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.jobs = q
	if err := a.plugins.Call(context.Background(), "echo", "auth.complete", map[string]any{"fields": map[string]string{"code": "letmein"}}, nil); err != nil {
		t.Fatal(err)
	}
	game := types.Game{ID: "p.echo.ana", Source: "echo", Store: "echo", StoreAppID: "ana", Title: "Ana's Game",
		InstallDir: t.TempDir(), IsInstalled: true, Native: true}
	_, err = a.LaunchGame(game)
	if err == nil || !plugins.IsUnavailable(err) {
		t.Fatalf("launch of a game in use: err = %v, want -32002", err)
	}
	calls := echoCalls(t, a)
	if calls["game.launchSpec"] != 1 || calls["cloud.pull"] != 0 || calls["cloud.push"] != 0 {
		t.Fatalf("calls %v: the store refused the launch, so no save may move", calls)
	}
}

// limitCheck gives cloudApp's orchestrator another limit for the check.
func limitCheck(t *testing.T, a *App, ev *cloudEvents, limit time.Duration) {
	t.Helper()
	a.cloud = cloudsync.New(cloudsync.Options{
		Backend: cloudBackend{a}, Settings: a.settings, StatePath: filepath.Join(t.TempDir(), "cloud.json"),
		Emit: ev.emit, StableDelay: time.Millisecond, LaunchTimeout: limit, Online: a.netOnline,
	})
	t.Cleanup(func() { a.cloud.Shutdown(5 * time.Second) })
}

func TestASlowPullEndsBeforeTheGameStarts(t *testing.T) {
	t.Parallel()
	a, ev := cloudApp(t, nil, map[string]string{"ECHO_CLOUD": "pending", "ECHO_CLOUD_DELAY_MS": "800"})
	limitCheck(t, a, ev, 2*time.Second)
	g := echoGame(t, a)
	push, note, blocked := a.cloudBeforeLaunch(g, false) // the pull takes 3.2 s
	if blocked || push == nil || note.Message != "" {
		t.Fatalf("blocked %v, push %v, note %q", blocked, push, note.Message)
	}
	if e := ev.find(types.CloudEvPrompt); e != nil {
		t.Fatalf("a dialog over the starting game: %+v", e)
	}
	if st := a.GetCloudInfo(g).Status; st == nil || st.Counts.Download != 0 {
		t.Fatalf("the game starts before its saves are downloaded: %+v", st)
	}
}

func TestACheckOutOfTimeStillPushesAfterTheExit(t *testing.T) {
	t.Parallel()
	a, ev := cloudApp(t, nil, map[string]string{"ECHO_CLOUD": "pending"})
	limitCheck(t, a, ev, time.Nanosecond)
	push, note, blocked := a.cloudBeforeLaunch(echoGame(t, a), false)
	if blocked || push == nil || note.Code != "launch.cloudOffline" {
		t.Fatalf("blocked %v, push %v, note %q", blocked, push, note.Message)
	}
	if e := ev.find(types.CloudEvPrompt); e != nil {
		t.Fatalf("a dialog over the starting game: %+v", e)
	}
}
