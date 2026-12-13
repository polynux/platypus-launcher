package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Under umu or Proton, Wine runs in the prefix's pfx/ (a symlink to the
// prefix itself in a Platypus-made client prefix), and umu resolves
// symlinks: the client's and the game's WINEPREFIX name the prefix in those
// forms, and the scan must still find them (issue #217, slice D).
func TestProcInPrefixProtonForms(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "p.ubisoft-connect.client")
	if err := os.Mkdir(prefix, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", filepath.Join(prefix, "pfx")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "prefixes-link")
	if err := os.Symlink(prefix, link); err != nil {
		t.Fatal(err)
	}
	compat := filepath.Join(root, "compatdata")
	if err := os.MkdirAll(filepath.Join(compat, "pfx"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{"upc.exe": true}
	upc := func(wineprefix string) []proc {
		return []proc{{wineprefix: wineprefix, hasPrefix: true, basenames: map[string]bool{"upc.exe": true}}}
	}
	for _, tc := range []struct {
		name, wineprefix, prefix string
		want                     bool
	}{
		{"plain wine", prefix, prefix, true},
		{"proton pfx symlink", prefix + "/pfx/", prefix, true},
		{"umu resolved a symlinked prefix", prefix + "/pfx/", link, true},
		{"proton pfx directory", compat + "/pfx/", compat, true},
		{"another prefix", other, prefix, false},
		{"another prefix's pfx", compat + "/pfx", prefix, false},
	} {
		if got := procInPrefix(upc(tc.wineprefix), tc.prefix, names); got != tc.want {
			t.Errorf("%s: procInPrefix(WINEPREFIX=%s, prefix=%s) = %v, want %v", tc.name, tc.wineprefix, tc.prefix, got, tc.want)
		}
	}
}
