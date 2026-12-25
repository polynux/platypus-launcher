package main

import (
	"os"
	"path/filepath"
	"testing"

	"platypus/internal/depot"
)

func manifestOf(files ...depot.File) *depot.Manifest { return &depot.Manifest{Files: files} }

// An update removes what the game no longer ships, and only that: a file that
// moved to another depot stays, and so does what the user put in a folder the
// game dropped.
func TestRemoveObsoleteKeepsMovedAndUserFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	folder := func(name string) depot.File { return depot.File{Name: name, Flags: depot.FlagDirectory} }
	moved, dropped, mine, empty := write("moved.pak"), write("mods/base.cfg"), write("mods/mine.cfg"), write("old/data.bin")
	old := manifestOf(depot.File{Name: "moved.pak"}, folder("mods"), depot.File{Name: "mods/base.cfg"}, folder("old"), depot.File{Name: "old/data.bin"})
	now := []fetchedDepot{
		{man: manifestOf(depot.File{Name: "moved.pak"})}, // another depot has it now
		{man: manifestOf(depot.File{Name: "game.sh"})},   // what is left of the old one
	}
	if err := removeObsolete(dir, []*depot.Manifest{old}, now); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{moved, mine} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("deleted: %v", err)
		}
	}
	for _, p := range []string{dropped, filepath.Dir(empty)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survives: %v", p, err)
		}
	}
}
