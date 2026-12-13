// Slow conformance for the Ubisoft Connect plugin (issue #217): the built Go
// binary through the real plugin path (manager, JSON-RPC, handshake against
// the manifest) and the core's own checks of what it answers: the store
// adapter's library and wine-client launch, and the client.setup, clientRun
// and client.openSpec validators. Fixtures are the synthetic caches of
// ubisoft_test.go in a temp prefix and a loopback installer. No network, no
// Wine, no Ubisoft account.
package main_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/plugins"
	"platypus/internal/stores"
	"platypus/internal/testenv"
)

func TestConformanceUbisoft(t *testing.T) {
	testenv.RequireSlow(t)
	data := fakeInstaller()
	srv, _ := pinServer(t, data)
	sess := suite(pinEnv(srv, data)).Handshake(t)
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

	// client.openSpec (protocol 1.25): the client with no game.
	var open plugins.ClientOpenSpec
	call(t, sess, "client.openSpec", map[string]any{"prefix": prefix}, &open)
	if o, err := stores.ValidateClientOpen(open, man, folders, prefix); err != nil || o.Exe != wantExe || len(o.Args) != 0 {
		t.Fatalf("client.openSpec = %+v, %v, want the client with no args", o, err)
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
