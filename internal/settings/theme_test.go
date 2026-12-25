package settings

import (
	"path/filepath"
	"testing"
)

func TestThemePersistsAndDefaultsEmpty(t *testing.T) {
	dir := t.TempDir()
	s := openStoreAt(t, filepath.Join(dir, "settings.json"), dir)
	if s.Theme() != "" {
		t.Fatalf("Theme = %q, want the default (empty)", s.Theme())
	}
	if err := s.SetTheme("cool"); err != nil {
		t.Fatal(err)
	}
	reopened := openStoreAt(t, filepath.Join(dir, "settings.json"), dir)
	if reopened.Theme() != "cool" {
		t.Fatalf("reopened Theme = %q, want cool", reopened.Theme())
	}
}
