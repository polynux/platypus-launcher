package savebackup

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"platypus/internal/types"
)

// An old save list that the server says is still current is fresh again: the
// "Update save list" button must not leave it shown as stale.
func TestAnUnchangedListIsFreshAfterARefresh(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()
	cache := t.TempDir()
	if _, err := StoreManifest(cache, []byte(fixtureYAML), `"v1"`); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * ManifestRefreshInterval)
	if err := os.Chtimes(indexPath(cache), old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(metaPath(cache)); err != nil {
		t.Fatal(err)
	}
	if got := ManifestState(cache); got != "stale" {
		t.Fatalf("state before the refresh = %q, want stale", got)
	}
	s := &Service{cacheDir: cache, manifestURL: srv.URL, client: srv.Client()}
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := ManifestState(cache); got != "ready" {
		t.Fatalf("state after a 304 = %q, want ready", got)
	}
}

// A new list that can't be stored leaves the old one stale, and the next
// refresh asks for it again instead of getting a 304.
func TestAListThatCantBeStoredStaysStale(t *testing.T) {
	cache := t.TempDir()
	if _, err := StoreManifest(cache, []byte(fixtureYAML), `"v1"`); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * ManifestRefreshInterval)
	if err := os.WriteFile(metaPath(cache), []byte(fmt.Sprintf(`{"fetched_at":%d}`, old.Unix())), 0o644); err != nil {
		t.Fatal(err)
	}
	// A folder in the index's place: writing the new one fails.
	if err := os.Remove(indexPath(cache)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(indexPath(cache), "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := StoreManifest(cache, []byte(fixtureYAML), `"v2"`); err == nil {
		t.Fatal("the index was written over a folder")
	}
	if got := ManifestState(cache); got != "stale" {
		t.Fatalf("state = %q, want stale", got)
	}
	if got := StoredEtag(cache); got != `"v1"` {
		t.Fatalf("etag = %s, want the stored list's", got)
	}
}

// Only Steam and GOG ids name games in the save list: Ubisoft's are numbers
// too, and one would match an unrelated Steam game and back up its folders.
func TestGameIDsAreSteamAndGogOnly(t *testing.T) {
	for _, c := range []struct {
		store      types.StoreType
		compat     string
		info       string
		steam, gog string
	}{
		{store: "steam", steam: "720"},
		{store: "gog", gog: "720"},
		{store: "ubisoft"},
		{store: "ubisoft", compat: "15100", steam: "15100"},
		{store: "epic", info: "gog:42", gog: "42"},
	} {
		steam, gog := GameIDs(types.Game{Source: string(c.store) + "-plugin", Store: c.store, StoreAppID: "720"}, c.compat, c.info)
		if steam != c.steam || gog != c.gog {
			t.Errorf("%+v: ids = %q, %q", c, steam, gog)
		}
	}
}
