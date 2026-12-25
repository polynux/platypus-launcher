package settings

import (
	"os"
	"path/filepath"
	"testing"
)

// Removing a game that can't be saved leaves the list and the game's own rows as they were.
func TestRemoveCustomGameRollsBackAFailedSave(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cfg")
	st, err := Open(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	games := t.TempDir()
	var ids []string
	for _, title := range []string{"One", "Two", "Three"} {
		exe := filepath.Join(games, title)
		if err := os.WriteFile(exe, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		g, err := st.AddCustomGame(title, exe)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, g.ID)
	}
	if err := st.SetGameSaveBackup(ids[0], "on"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGameSavePaths(ids[0], []string{"/saves"}); err != nil {
		t.Fatal(err)
	}
	// A file where the folder was: no save can succeed.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveCustomGame(ids[0]); err == nil {
		t.Fatal("the save should have failed")
	}
	got := st.CustomGames()
	if len(got) != 3 || got[0].ID != ids[0] || got[1].ID != ids[1] || got[2].ID != ids[2] {
		t.Fatalf("games after the failed removal = %+v, want the three as before", got)
	}
	if mode := st.GameSaveBackup(ids[0]); mode != "on" {
		t.Fatalf("save backup mode after the failed removal = %q, want on", mode)
	}
	if paths := st.GameSavePaths(ids[0]); len(paths) != 1 || paths[0] != "/saves" {
		t.Fatalf("save paths after the failed removal = %v, want /saves", paths)
	}
}
