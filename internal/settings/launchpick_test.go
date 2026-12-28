package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"platypus/internal/types"
)

func TestLaunchPickIsRememberedPerGame(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	open := func() *Store {
		t.Helper()
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	ask := types.LaunchPick{Kind: types.LaunchPickAsk}
	s := open()
	if got := s.LaunchPick("p.echo.renderers"); got != ask {
		t.Fatalf("nothing saved: %+v, want to ask", got)
	}
	// An entry a store calls "default" or "ask" stays that entry.
	for _, pick := range []types.LaunchPick{
		{Kind: types.LaunchPickEntry, ID: "dx12"}, {Kind: types.LaunchPickEntry, ID: "default"},
		{Kind: types.LaunchPickEntry, ID: "ask"}, {Kind: types.LaunchPickDefault}, ask,
	} {
		if err := s.SetLaunchPick("p.echo.renderers", pick); err != nil {
			t.Fatal(err)
		}
		s = open() // after a restart
		if got := s.LaunchPick("p.echo.renderers"); got != pick {
			t.Fatalf("saved %+v, read %+v", pick, got)
		}
		if got := s.LaunchPick("p.echo.tiny"); got != ask {
			t.Fatalf("another game has %+v", got)
		}
	}
	if data, err := os.ReadFile(path); err != nil || strings.Contains(string(data), "launch_picks") {
		t.Errorf("asking left a row: %s, %v", data, err)
	}
	if err := s.SetLaunchPick("", types.LaunchPick{Kind: types.LaunchPickDefault}); err == nil {
		t.Error("a pick for no game was saved")
	}
}

func TestLaunchPickIsAClosedSet(t *testing.T) {
	bad := map[string]types.LaunchPick{
		"no kind": {}, "an id alone": {ID: "dx12"}, "another kind": {Kind: "first"},
		"an entry without its id": {Kind: types.LaunchPickEntry}, "a default with an id": {Kind: types.LaunchPickDefault, ID: "dx12"},
		"an endless id": {Kind: types.LaunchPickEntry, ID: strings.Repeat("x", types.MaxLaunchChoiceID+1)},
	}
	s, err := Open(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	for name, pick := range bad {
		if err := s.SetLaunchPick("p.echo.renderers", pick); err == nil {
			t.Errorf("%s was saved", name)
		}
		// Nor is one read from a file edited by hand.
		s.data.LaunchPicks = map[string]types.LaunchPick{"p.echo.renderers": pick}
		if got := s.LaunchPick("p.echo.renderers"); got.Kind != types.LaunchPickAsk || got.ID != "" {
			t.Errorf("%s was read as %+v", name, got)
		}
	}
}
