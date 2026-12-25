package settings

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCompatAppIDIsDigitsAndClears(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "settings.json"))
	if err := s.SetCompatAppID("g1", "620 "); err != nil {
		t.Fatal(err)
	}
	if got := s.CompatAppID("g1"); got != "620" {
		t.Fatalf("saved %q, want the trimmed 620", got)
	}
	for _, bad := range []string{"portal-2", "62o", "-1"} {
		if err := s.SetCompatAppID("g1", bad); err == nil {
			t.Fatalf("%q accepted as an AppID", bad)
		}
	}
	if got := s.CompatAppID("g1"); got != "620" {
		t.Fatalf("a rejected value replaced the saved one: %q", got)
	}
	if err := s.SetCompatAppID("g1", ""); err != nil {
		t.Fatal(err)
	}
	if got := s.CompatAppID("g1"); got != "" {
		t.Fatalf("cleared AppID still %q", got)
	}
}

// An old file has one online switch: both new ones take its value (issue #150).
func TestProtectionOnlineTakesTheOldRatingsValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		file string
		want bool
	}{
		{"old switch off", `{"version": 2, "fetch_ratings": false}`, false},
		{"old switch on", `{"version": 2, "fetch_ratings": true}`, true},
		{"no switch at all", `{"version": 2}`, true},
		{"version 1 file, old switch off", `{"version": 1, "fetch_ratings": false}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "settings.json")
			if err := os.WriteFile(path, []byte(tc.file), 0o644); err != nil {
				t.Fatal(err)
			}
			s := openStore(t, path)
			if got := s.ProtectionOnline(); got != tc.want {
				t.Fatalf("protection online = %v, want %v", got, tc.want)
			}
			if got := s.RatingsOnline(); got != tc.want {
				t.Fatalf("ratings online = %v, want %v", got, tc.want)
			}
		})
	}
}
