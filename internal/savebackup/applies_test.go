package savebackup

import (
	"path/filepath"
	"testing"

	"platypus/internal/settings"
)

// A game's own choice wins over the global mode, both ways.
func TestBackupsAppliesPerGameFirst(t *testing.T) {
	st, err := settings.Open(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetGameSaveBackup("kept", "on"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGameSaveBackup("skipped", "off"); err != nil {
		t.Fatal(err)
	}
	if !BackupsApplies(st, "kept") || BackupsApplies(st, "skipped") || !BackupsApplies(st, "other") {
		t.Fatal("wrong with backups on")
	}
	if err := st.SetBackupsMode(settings.BackupsOff); err != nil {
		t.Fatal(err)
	}
	if !BackupsApplies(st, "kept") {
		t.Error("the game set to always back up isn't backed up with backups off")
	}
	if BackupsApplies(st, "skipped") || BackupsApplies(st, "other") {
		t.Error("backed up although backups are off")
	}
}
