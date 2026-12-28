package steam_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"platypus/internal/jobs"
	"platypus/internal/types"
)

// Launch choices (protocol 1.28): Steam's own launch entries, from the app
// info the downloader reads with the depots.

// launchAppinfo is an app info whose entries 0 and 1 apply to the fixture's
// Windows build, and the others for one reason each don't.
func launchAppinfo(gid uint64) string {
	return `"common" { "name" "Standalone Game" }
"config" { "launch" {
"0" { "executable" "game.exe" "config" { "oslist" "windows" } }
"1" { "executable" "DATA\\Extra00.BIN" "arguments" "-dx12 +name \"a b\" -path C:\\x" "workingdir" "data" "description" "Play (DX12)" "type" "default" "config" { "oslist" "windows,linux" "osarch" "64" } }
"2" { "executable" "game.exe" "arguments" "-mac" "config" { "oslist" "macos" } }
"3" { "executable" "game.exe" "arguments" "-linux" "config" { "oslist" "linux" } }
"4" { "executable" "game.exe" "arguments" "-x86" "config" { "osarch" "32" } }
"5" { "executable" "game.exe" "arguments" "-beta" "description" "Beta" "config" { "betakey" "beta" } }
"6" { "executable" "game.exe" "arguments" "-addon" "description" "Add-on" "config" { "ownsdlc" "100" } }
"7" { "executable" "gone.exe" }
"8" { "executable" "..\\game.exe" }
"9" { "executable" "GAME.exe" "type" "option1" }
} }
"depots" {
"branches" { "public" { "buildid" "100" } }
"11" { "config" { "oslist" "windows" } "manifests" { "public" { "gid" "` + fmt.Sprint(gid) + `" } } }
}
`
}

// installWithEntries installs the game. The library isn't listed after it, so
// the update check, which reads the entries too, hasn't run.
func (e *env) installWithEntries(t *testing.T) types.Game {
	t.Helper()
	e.login()
	e.setDDState("windows_only", true)
	e.setDDState("extra_files", 1)
	e.refreshCDN()
	e.setCMState("appinfo", launchAppinfo(e.fix.GID))
	game := e.find(e.library(), "4321")
	if j := e.waitJob(e.installGame(game).ID); j.State != jobs.StateDone {
		t.Fatalf("install: %+v", j)
	}
	installed := *game
	installed.InstallDir, _ = e.installedEntry("4321")["path"].(string)
	return installed
}

func (e *env) choiceIDs(t *testing.T, game types.Game) []string {
	t.Helper()
	c, err := e.store.LaunchChoices(context.Background(), game)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, l := range c.Choices {
		ids = append(ids, l.ID)
	}
	return ids
}

func TestSteamLaunchChoices(t *testing.T) {
	e := setup(t)
	game := e.installWithEntries(t)

	c, err := e.store.LaunchChoices(context.Background(), game)
	if err != nil {
		t.Fatal(err)
	}
	want := []types.LaunchChoice{{ID: "0", Label: "Standalone Game", Detail: "game.exe"}, {ID: "1", Label: "Play (DX12)"}}
	if !slices.Equal(c.Choices, want) || c.Default != "0" {
		t.Fatalf("launch choices = %+v, want %+v, what a launch without a choice starts as the default", c, want)
	}

	exe := filepath.Join(game.InstallDir, "game.exe")
	for choice, want := range map[string]struct {
		exe, dir string
		args     []string
	}{
		"1":  {filepath.Join(game.InstallDir, "data", "extra00.bin"), filepath.Join(game.InstallDir, "data"), []string{"-dx12", "+name", "a b", "-path", `C:\x`}},
		"0":  {exe, game.InstallDir, nil},
		"":   {exe, game.InstallDir, nil}, // as before 1.28
		"4":  {exe, game.InstallDir, nil}, // doesn't apply here
		"42": {exe, game.InstallDir, nil},
	} {
		game.LaunchPick = &types.LaunchPick{Kind: types.LaunchPickDefault}
		if choice != "" {
			game.LaunchPick = &types.LaunchPick{Kind: types.LaunchPickEntry, ID: choice}
		}
		l, err := e.store.Launch(context.Background(), game, false)
		if err != nil || l.Direct == nil {
			t.Fatalf("choice %q: %+v, %v", choice, l, err)
		}
		if d := l.Direct; d.Exe != want.exe || d.Dir != want.dir || !slices.Equal(d.Args, want.args) || !d.NeedsWine {
			t.Errorf("choice %q: %+v, want %+v", choice, d, want)
		}
	}

	// What is installed decides: the beta branch, the add-on.
	e.setInstalledEntry("4321", func(ig map[string]any) { ig["channel"], ig["dlc"] = "beta", []string{"100"} })
	if got := e.choiceIDs(t, game); !slices.Equal(got, []string{"0", "1", "5", "6"}) {
		t.Errorf("on the beta branch with the add-on: %v", got)
	}
	// The Steam client asks by itself.
	e.setLaunchMode("4321", "client")
	if got := e.choiceIDs(t, game); len(got) != 0 {
		t.Errorf("a client-mode game offers %v", got)
	}
	game.LaunchPick = &types.LaunchPick{Kind: types.LaunchPickEntry, ID: "1"}
	if l, err := e.store.Launch(context.Background(), game, true); err != nil || l.Client == nil {
		t.Errorf("a client-mode launch with a choice: %+v, %v", l, err)
	}
}

// The default is the entry a launch without a choice starts, and no other:
// "the store's choice" must never name one it wouldn't start.
func TestSteamLaunchChoicesDefault(t *testing.T) {
	e := setup(t)
	game := e.installWithEntries(t)
	exe := filepath.Join(game.InstallDir, "game.exe")
	entry := func(id, exe, args, dir string) map[string]any {
		return map[string]any{"id": id, "executable": exe, "arguments": args, "workingdir": dir}
	}
	if err := os.WriteFile(filepath.Join(game.InstallDir, "other.exe"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "game")
	if err := os.Symlink(game.InstallDir, link); err != nil {
		t.Fatal(err)
	}
	other := entry("9", "other.exe", "", "")
	for name, tc := range map[string]struct {
		recorded string
		entries  []any
		want     string
	}{
		"same program":              {exe, []any{other, entry("1", "GAME.exe", "", "")}, "1"},
		"same program, by a link":   {filepath.Join(link, "game.exe"), []any{other, entry("1", "game.exe", "", "")}, "1"},
		"another program":           {exe, []any{other, entry("1", "data/extra00.bin", "", "")}, ""},
		"only with arguments":       {exe, []any{entry("0", "game.exe", "-dx11", ""), entry("1", "game.exe", "-dx12", "")}, ""},
		"one of them without":       {exe, []any{entry("0", "game.exe", "-dx12", ""), entry("1", "game.exe", "", "")}, "1"},
		"in another working folder": {exe, []any{other, entry("1", "game.exe", "", "data")}, ""},
	} {
		e.setInstalledEntry("4321", func(ig map[string]any) { ig["executable"], ig["launch"] = tc.recorded, tc.entries })
		var raw struct {
			Choices []struct{ ID string } `json:"choices"`
			Default *string               `json:"default"`
		}
		if err := e.call("game.launchChoices", map[string]any{"id": "4321"}, &raw); err != nil || len(raw.Choices) != 2 {
			t.Fatalf("%s: %+v, %v", name, raw, err)
		}
		if tc.want == "" && raw.Default != nil {
			t.Errorf("%s: default %q, want none", name, *raw.Default)
		} else if tc.want != "" && (raw.Default == nil || *raw.Default != tc.want) {
			t.Errorf("%s: %+v, want the default %q", name, raw, tc.want)
		}
	}
}

// A link that leads out of the game's folder is no program of the game's, one
// inside it is, and the folder itself may be a link.
func TestSteamLaunchEntriesStayInTheGame(t *testing.T) {
	e := setup(t)
	game := e.installWithEntries(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "evil.exe"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(t.TempDir(), "game")
	for link, to := range map[string]string{
		filepath.Join(game.InstallDir, "out"):      outside,
		filepath.Join(game.InstallDir, "evil.exe"): filepath.Join(outside, "evil.exe"),
		filepath.Join(game.InstallDir, "in"):       filepath.Join(game.InstallDir, "data"),
		folder:                                     game.InstallDir,
	} {
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	e.setInstalledEntry("4321", func(ig map[string]any) {
		ig["path"] = folder
		ig["launch"] = []any{
			map[string]any{"id": "0", "executable": "game.exe"},
			map[string]any{"id": "1", "executable": "out/evil.exe"},
			map[string]any{"id": "2", "executable": "evil.exe"},
			map[string]any{"id": "3", "executable": "in/extra00.bin"},
		}
	})
	if got := e.choiceIDs(t, game); !slices.Equal(got, []string{"0", "3"}) {
		t.Errorf("listed %v, want the game's own programs, 0 and 3", got)
	}
}

// A game installed before 0.34.0 has no entries on record: nothing to ask,
// until the next listing reads them, though its tip is cached. A read that
// fails isn't tried at every listing.
func TestSteamLaunchChoicesOfAnOlderInstall(t *testing.T) {
	e := setup(t)
	game := e.installWithEntries(t)
	e.library()
	reads := func() int { return strings.Count(e.cmLog(), "pics_info 4321") }
	cached := reads()
	if e.library(); reads() != cached {
		t.Fatal("the tip isn't cached: this test checks nothing")
	}
	e.setInstalledEntry("4321", func(ig map[string]any) { delete(ig, "launch") })
	if got := e.choiceIDs(t, game); len(got) != 0 {
		t.Fatalf("without a record: %v", got)
	}
	e.library()
	if got := e.choiceIDs(t, game); !slices.Equal(got, []string{"0", "1"}) || reads() != cached+1 {
		t.Fatalf("after one listing: %v, %d reads", got, reads()-cached)
	}
	e.setInstalledEntry("4321", func(ig map[string]any) { delete(ig, "launch") })
	if e.library(); reads() != cached+1 {
		t.Errorf("a second listing read them again: %d reads", reads()-cached)
	}
}

// A core from before 1.28 gets the protocol it got before.
func TestSteamProtocolWithAnOlderCore(t *testing.T) {
	e := setup(t)
	var init struct {
		Protocol string `json:"protocol"`
	}
	if err := e.call("initialize", map[string]any{"api": 1, "protocols": []string{"1.23", "1.24", "1.25", "1.26", "1.27"}}, &init); err != nil || init.Protocol != "1.24" {
		t.Fatalf("protocol = %q, %v, want 1.24", init.Protocol, err)
	}
}
