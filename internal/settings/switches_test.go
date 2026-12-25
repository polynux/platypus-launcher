package settings

import (
	"os"
	"path/filepath"
	"testing"
)

// Every on/off setting: an older file without it reads as the default, a
// change survives a restart both ways, and the others stay as they were.
func TestSwitchesDefaultAndPersist(t *testing.T) {
	switches := map[string]struct {
		get func(*Store) bool
		set func(*Store, bool) error
		def bool
	}{
		"ratings":        {(*Store).RatingsOnline, (*Store).SetRatingsOnline, true},
		"protection":     {(*Store).ProtectionOnline, (*Store).SetProtectionOnline, true},
		"artwork":        {(*Store).ArtworkOnline, (*Store).SetArtworkOnline, true},
		"game info":      {(*Store).GameInfoOnline, (*Store).SetGameInfoOnline, true},
		"client notices": {(*Store).ClientNotices, (*Store).SetClientNotices, true},
		"chat":           {(*Store).ChatDesktopNotify, (*Store).SetChatDesktopNotify, true},
		"auto update":    {(*Store).AutoUpdate, (*Store).SetAutoUpdate, true},
		"after session":  {(*Store).BackupAfterSession, (*Store).SetBackupAfterSession, true},
		"tray":           {(*Store).MinimizeToTray, (*Store).SetMinimizeToTray, false},
	}
	for name, sw := range switches {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.json")
			if err := os.WriteFile(path, []byte("{\"version\":2}"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, on := range []bool{sw.def, !sw.def, sw.def} {
				s := openStore(t, path)
				if err := sw.set(s, on); err != nil {
					t.Fatal(err)
				}
				s = openStore(t, path)
				for other, o := range switches {
					want := o.def
					if other == name {
						want = on
					}
					if got := o.get(s); got != want {
						t.Fatalf("%s set to %v: %s reads %v after a restart, want %v", name, on, other, got, want)
					}
				}
			}
		})
	}
	s := openStore(t, filepath.Join(t.TempDir(), "settings.json"))
	for name, sw := range switches {
		if got := sw.get(s); got != sw.def {
			t.Errorf("%s defaults to %v, want %v", name, got, sw.def)
		}
	}
}

func openStore(t *testing.T, path string) *Store {
	t.Helper()
	return openStoreAt(t, path, t.TempDir())
}

func openStoreAt(t *testing.T, path, home string) *Store {
	t.Helper()
	s, err := OpenWithHome(path, home)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
