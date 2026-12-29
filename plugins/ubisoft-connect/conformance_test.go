// Slow conformance for the Ubisoft Connect plugin (issue #217): the built Go
// binary through the real plugin path (manager, JSON-RPC, handshake against
// the manifest) and the core's own checks of what it answers: the store
// adapter's library and wine-client launch, and the client.setup, clientRun
// and client.openSpec validators. Fixtures are the synthetic caches of
// ubisoft_test.go in a temp prefix and a loopback installer. No network, no
// Wine, no Ubisoft account. Over 1.26 (stage 1) the isolated answers
// validate with their isolation; the isolation tools are stand-ins on PATH
// the plugin only looks for.
package main_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/plugins"
	"platypus/internal/stores"
	"platypus/internal/testenv"
)

func TestConformanceUbisoft(t *testing.T) {
	testenv.RequireSlow(t)
	env, tools := stage1Env(t, nil)
	s := suite(env)
	s.FakeCLI = tools
	sess := s.Handshake(t)
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	man, err := plugins.LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	var init struct {
		Protocol string `json:"protocol"`
	}
	call(t, sess, "initialize", map[string]any{"api": 1, "protocols": []string{"1.20", "1.23", "1.25"}}, &init)
	if init.Protocol != "1.25" {
		t.Fatalf("protocol = %q, want 1.25", init.Protocol)
	}

	// client.setup: the installer spec passes the core's validator inside
	// the client prefix.
	prefix := filepath.Join(t.TempDir(), "client")
	folders := []string{prefix}
	var setup plugins.ClientSetupSpec
	call(t, sess, "client.setup", map[string]any{"jobId": "setup", "prefix": prefix}, &setup)
	if _, err := stores.ValidateClientSetup(setup, man, folders, prefix); err != nil {
		t.Fatalf("client.setup spec refused by the core: %v", err)
	}

	plantCaches(t, prefix, [][]byte{
		configRecord(635, 0, gameYAML("Splinter Cell Conviction", `src\system\Conviction_game.exe`)),
		configRecord(636, 0, gameYAML("Owned Not Installed", "Game2.exe")),
		configRecord(96, 0, dlcYAML("Conviction DLC")),
	}, 635, 636, 96)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Program Files (x86)\Ubisoft\Game`})

	// The store adapter maps the library onto Platypus games.
	store := sess.Store.WithClientPrefix(prefix)
	games, err := store.Library(ctx)
	if err != nil {
		t.Fatalf("library.list: %v", err)
	}
	if len(games) != 2 {
		t.Fatalf("library = %+v, want the two owned games (no DLC)", games)
	}
	byApp := map[string]int{}
	for i, g := range games {
		byApp[g.StoreAppID] = i
		if g.Source != id || string(g.Store) != "ubisoft" {
			t.Errorf("%s source/store = %q/%q, want %s/ubisoft", g.ID, g.Source, g.Store, id)
		}
		if !g.Installable {
			t.Errorf("%s isn't installable over 1.25", g.ID)
		}
	}
	// Every game runs in the client's prefix: without the flag the core would
	// look for one of the game's own after a play, and call it damaged (#195).
	for _, g := range games {
		if !g.ClientLaunch {
			t.Errorf("%s isn't listed as launched by the client", g.ID)
		}
	}
	game := games[byApp["635"]]
	if !game.IsInstalled || game.InstallDir != filepath.Join(prefix, "drive_c", "Program Files (x86)", "Ubisoft", "Game") {
		t.Errorf("635 = %+v, want installed at the mapped registry path", game)
	}
	if games[byApp["636"]].IsInstalled {
		t.Error("636 reads as installed")
	}

	// The wine-client launch: without the client exe the core reports
	// client.notSetUp; with it the spec validates and carries the launch
	// URL.
	if _, err := store.Launch(ctx, game, true); apperr.CodeOf(err) != "client.notSetUp" {
		t.Fatalf("launch without the client = %v, want client.notSetUp", err)
	}
	plantClient(t, prefix, "drive_c", "UbisoftConnect.exe")
	launch, err := store.Launch(ctx, game, true)
	if err != nil || launch.Client == nil || launch.Client.Wine == nil {
		t.Fatalf("launch = %+v, %v, want a wine-client launch", launch, err)
	}
	wantExe := filepath.Join(prefix, "drive_c", "Program Files (x86)", "Ubisoft", "Ubisoft Game Launcher", "UbisoftConnect.exe")
	if launch.Client.Wine.Exe != wantExe || !slices.Equal(launch.Client.Wine.Args, []string{"uplay://launch/635/0"}) {
		t.Errorf("wine launch = %+v, want %s uplay://launch/635/0", launch.Client.Wine, wantExe)
	}
	if launch.Client.StartTimeout != 900*time.Second {
		t.Errorf("startTimeout = %v, want 15m", launch.Client.StartTimeout)
	}
	if _, err := store.Launch(ctx, games[byApp["636"]], true); err == nil {
		t.Error("launch of a game that isn't installed succeeded")
	}

	// clientRun (protocol 1.23): the install command validates in the
	// prefix; the job ends from the client's on-disk state.
	var install plugins.InstallAnswer
	call(t, sess, "game.install", map[string]any{"id": "636", "jobId": "install-conf"}, &install)
	if install.ClientRun == nil || !install.ClientOwnsLocation {
		t.Fatalf("game.install = %+v, want a clientRun the client owns", install)
	}
	run, err := stores.ValidateClientRun(*install.ClientRun, man, folders, prefix)
	if err != nil {
		t.Fatalf("clientRun refused by the core: %v", err)
	}
	if run.Exe != wantExe || !slices.Equal(run.Args, []string{"uplay://install/636"}) {
		t.Errorf("clientRun = %+v, want %s uplay://install/636", run, wantExe)
	}
	call(t, sess, "job.cancel", map[string]any{"jobId": "install-conf"}, nil)

	// client.openSpec (protocol 1.25): the real client (upc.exe, not the
	// UbisoftConnect.exe stub that exits) with no game.
	plantClient(t, prefix, "drive_c", "upc.exe")
	wantOpen := filepath.Join(filepath.Dir(wantExe), "upc.exe")
	var open plugins.ClientOpenSpec
	call(t, sess, "client.openSpec", map[string]any{"prefix": prefix}, &open)
	if o, err := stores.ValidateClientOpen(open, man, folders, prefix); err != nil || o.Exe != wantOpen || len(o.Args) != 0 {
		t.Fatalf("client.openSpec = %+v, %v, want the client with no args", o, err)
	}

	// Over 1.26, with isolation available and the prefix ready (upc.exe,
	// user.reg), install asks for the hidden isolated upc.exe, through the
	// helper that hides its window, and the launch preview for upc.exe
	// itself; both validate with their bridge. The open stays the visible
	// client.
	call(t, sess, "initialize", map[string]any{"api": 1, "protocols": []string{"1.20", "1.23", "1.25", "1.26"}}, &init)
	if init.Protocol != "1.26" {
		t.Fatalf("protocol = %q, want 1.26", init.Protocol)
	}
	plantHelper(t, sess, "the helper")
	plantClient(t, prefix, "drive_c", "upc.exe")
	if err := os.WriteFile(filepath.Join(prefix, "user.reg"), []byte(stage1UserReg), 0o644); err != nil {
		t.Fatal(err)
	}
	wantUpc := filepath.Join(filepath.Dir(wantExe), "upc.exe")
	wantHide := filepath.Join(filepath.Dir(wantExe), "platypus-hide.exe")
	var rawInstall json.RawMessage
	call(t, sess, "game.install", map[string]any{"id": "636", "jobId": "install-iso"}, &rawInstall)
	noBareDevTools(t, "game.install", rawInstall)
	var iso plugins.InstallAnswer
	if err := json.Unmarshal(rawInstall, &iso); err != nil || iso.ClientRun == nil {
		t.Fatalf("game.install = %s, want a clientRun", rawInstall)
	}
	isoRun, err := stores.ValidateClientRun(*iso.ClientRun, man, folders, prefix)
	if err != nil {
		t.Fatalf("isolated clientRun refused by the core: %v", err)
	}
	if isoRun.Exe != wantHide || isoRun.Isolation == nil || isoRun.Isolation.Bridge == nil {
		t.Errorf("isolated clientRun = %+v, want %s with its bridge", isoRun, wantHide)
	}
	call(t, sess, "job.cancel", map[string]any{"jobId": "install-iso"}, nil)
	var rawLaunch json.RawMessage
	call(t, sess, "game.launchSpec", map[string]any{"id": "635", "preview": true}, &rawLaunch)
	noBareDevTools(t, "game.launchSpec", rawLaunch)
	isoLaunch, err := store.Launch(ctx, game, true)
	if err != nil || isoLaunch.Client == nil || isoLaunch.Client.Wine == nil {
		t.Fatalf("isolated launch = %+v, %v, want a wine-client launch", isoLaunch, err)
	}
	if w := isoLaunch.Client.Wine; w.Exe != wantUpc || w.Isolation == nil || w.Isolation.Bridge == nil {
		t.Errorf("isolated wine launch = %+v, want %s with its bridge", w, wantUpc)
	}
	var rawOpen json.RawMessage
	call(t, sess, "client.openSpec", map[string]any{"prefix": prefix}, &rawOpen)
	noBareDevTools(t, "client.openSpec", rawOpen)
	if strings.Contains(string(rawOpen), "isolation") {
		t.Errorf("client.openSpec = %s, want the visible client (where the user signs in)", rawOpen)
	}

	// clientStatus answers only the protocol's states.
	var status struct {
		State string `json:"state"`
		Label string `json:"label"`
	}
	for _, app := range []string{"635", "636", "999"} {
		var raw json.RawMessage
		call(t, sess, "game.clientStatus", map[string]any{"id": app, "since": 0}, &raw)
		if err := json.Unmarshal(raw, &status); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains([]string{"idle", "updating", "launching", "signin"}, status.State) || status.Label == "" {
			t.Errorf("clientStatus %s = %s, want a protocol state with a label", app, raw)
		}
	}
}

// noBareDevTools fails when an answer passes the client's DevTools flag
// without isolation: the DevTools port must never be on the host network.
func noBareDevTools(t *testing.T, what string, raw json.RawMessage) {
	t.Helper()
	var spec struct {
		Isolation *plugins.ClientIsolation `json:"isolation"`
		ClientRun *struct {
			Isolation *plugins.ClientIsolation `json:"isolation"`
		} `json:"clientRun"`
	}
	_ = json.Unmarshal(raw, &spec)
	isolated := spec.Isolation != nil || (spec.ClientRun != nil && spec.ClientRun.Isolation != nil)
	if strings.Contains(string(raw), "-upc_enable_dev_ui_tools") && !isolated {
		t.Errorf("%s = %s passes the DevTools flag without isolation", what, raw)
	}
}
