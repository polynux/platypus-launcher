package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"platypus/internal/compat"
	"platypus/internal/types"
)

type ratingLookupFunc func(context.Context, string) (compat.Summary, error)

func (f ratingLookupFunc) Summary(ctx context.Context, id string) (compat.Summary, error) {
	return f(ctx, id)
}

type deckLookupFunc func(context.Context, string) (compat.DeckReport, error)

func (f deckLookupFunc) Report(ctx context.Context, id string) (compat.DeckReport, error) {
	return f(ctx, id)
}

type wikiLookupFunc func(context.Context, string) (compat.WikiRecord, error)

func (f wikiLookupFunc) Lookup(ctx context.Context, id string) (compat.WikiRecord, error) {
	return f(ctx, id)
}

// useService runs the test on a service with an empty cache in memory.
func useService(t *testing.T, s *compat.Service) {
	t.Helper()
	s.Cache, _ = compat.OpenCache("")
	old := svc
	svc = s
	t.Cleanup(func() { svc = old })
}

func noReports(context.Context, string) (compat.Summary, error) {
	return compat.Summary{}, compat.ErrNotFound
}

func TestInitializeNegotiatesCompatFactsProtocol(t *testing.T) {
	params, _ := json.Marshal(map[string]any{"protocols": []string{"1.17"}})
	resp := handle(context.Background(), message{Method: "initialize", Params: params})
	result := resp.Result.(map[string]any)
	if result["protocol"] != "1.17" {
		t.Fatalf("protocol = %v, want 1.17", result["protocol"])
	}
	// 1.18 splits the online state of compat.lookup: offering it wins.
	params, _ = json.Marshal(map[string]any{"protocols": []string{"1.6", "1.17", "1.18"}})
	resp = handle(context.Background(), message{Method: "initialize", Params: params})
	result = resp.Result.(map[string]any)
	if result["protocol"] != "1.18" {
		t.Fatalf("protocol = %v, want 1.18", result["protocol"])
	}
}

func TestLookupReturnsProtonDBBadgeBySteamAppID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/reports/summaries/620.json" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"tier":"platinum","confidence":"strong","total":343}`))
	}))
	defer srv.Close()
	useService(t, &compat.Service{Ratings: &compat.ProtonDB{Fetch: compat.NewFetcher("test"), Base: srv.URL + "/api/v1/reports/summaries/"}})

	params, _ := json.Marshal(lookupParams{Games: []game{{ID: "gog_1", Store: "gog", StoreAppID: "1", SteamAppID: "620", Online: true}}})
	got, rpcErr := lookup(context.Background(), params)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	result := got.(map[string]any)["facts"].([]fact)
	if len(result) != 1 || result[0].ID != "gog_1" || len(result[0].Badges) != 1 {
		t.Fatalf("facts = %#v", got)
	}
	b := result[0].Badges[0]
	if b.Kind != "rating" || b.Label != "Platinum" || b.Tone != "platinum" || b.Source != "ProtonDB" || b.Link != "https://www.protondb.com/app/620" {
		t.Fatalf("badge = %+v", b)
	}
	if result[0].Report == nil || result[0].Report.State != "rated" || result[0].Report.Count != 343 || result[0].Report.Tier != "platinum" {
		t.Fatalf("report = %+v, want rated summary with 343 reports", result[0].Report)
	}
}

func TestOfflineLookupStillScansInstalledFiles(t *testing.T) {
	useService(t, &compat.Service{Scan: func(root string) ([]compat.LocalHit, bool) {
		if root != "/games/test" {
			t.Fatalf("scan root = %q", root)
		}
		return []compat.LocalHit{{Kind: "anticheat", Label: "BattlEye", Name: "BEClient_x64.dll"}}, false
	}})
	params, _ := json.Marshal(lookupParams{Games: []game{{ID: "g", SteamAppID: "620", InstallDir: "/games/test", Online: false}}})
	got, rpcErr := lookup(context.Background(), params)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	facts := got.(map[string]any)["facts"].([]fact)
	if len(facts) != 1 || len(facts[0].Badges) != 1 || facts[0].Badges[0].Source != "Installed files" {
		t.Fatalf("offline facts = %+v", facts)
	}
}

func TestLookupReturnsDeckVerdictAsGenericBadge(t *testing.T) {
	useService(t, &compat.Service{Ratings: ratingLookupFunc(noReports), Deck: deckLookupFunc(func(_ context.Context, id string) (compat.DeckReport, error) {
		if id != "620" {
			t.Fatalf("Deck AppID=%q", id)
		}
		return compat.DeckReport{Rating: "playable", Notes: []string{"Small text"}}, nil
	})})
	params, _ := json.Marshal(lookupParams{Games: []game{{ID: "g", Store: "steam", StoreAppID: "620", SteamAppID: "620", Online: true}}})
	got, rpcErr := lookup(context.Background(), params)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	facts := got.(map[string]any)["facts"].([]fact)
	if len(facts) != 1 || len(facts[0].Badges) != 2 || facts[0].Badges[0].Kind != "verdict" || facts[0].Badges[1].Kind != "note" {
		t.Fatalf("Deck fact = %+v", facts)
	}
}

func TestWikiAntiCheatDeduplicatesAgainstAWACY(t *testing.T) {
	have := []badge{{Kind: "anticheat", Label: "Easy Anti-Cheat"}}
	got := newAntiCheat(have, []types.CompatBadge{{Kind: "anticheat", Label: "easy anti-cheat"}, {Kind: "anticheat", Label: "BattlEye"}})
	if len(got) != 1 || got[0].Label != "BattlEye" {
		t.Fatalf("deduped wiki anti-cheat=%+v", got)
	}
}

func TestLookupReturnsWikiCreditAndGenericProtectionBadges(t *testing.T) {
	useService(t, &compat.Service{Ratings: ratingLookupFunc(noReports), Wiki: wikiLookupFunc(func(context.Context, string) (compat.WikiRecord, error) {
		return compat.WikiRecord{Title: "Portal 2", DRM: []string{"Denuvo"}, Online: "always", Removed: []compat.RemovedDRM{{Name: "Old DRM", Date: "2020"}}, AntiCheat: []string{"Easy Anti-Cheat"}}, nil
	})})
	params, _ := json.Marshal(lookupParams{Games: []game{{ID: "g", SteamAppID: "620", Online: true, ProtectionOnline: true, StoreDRM: true}}})
	got, rpcErr := lookup(context.Background(), params)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	facts := got.(map[string]any)["facts"].([]fact)
	if len(facts) != 1 {
		t.Fatalf("facts=%+v", facts)
	}
	if facts[0].Wiki == nil || facts[0].Wiki.Title != "Portal 2" || facts[0].Wiki.URL != compat.PCGWPage("Portal 2") || facts[0].Wiki.LicenceURL != compat.PCGWLicenceURL {
		t.Fatalf("wiki credit=%+v", facts[0].Wiki)
	}
	kinds := map[string]bool{}
	for _, b := range facts[0].Badges {
		kinds[b.Kind] = true
	}
	if !kinds["drm-removed"] || !kinds["anticheat"] || kinds["denuvo"] || kinds["online"] {
		t.Fatalf("wiki badges=%+v", facts[0].Badges)
	}
}

func TestLookupReportsFewAndNoReports(t *testing.T) {
	useService(t, &compat.Service{Ratings: ratingLookupFunc(func(_ context.Context, id string) (compat.Summary, error) {
		if id == "620" {
			return compat.Summary{Total: 2}, nil
		}
		return compat.Summary{}, compat.ErrNotFound
	})})

	params, _ := json.Marshal(lookupParams{Games: []game{{ID: "few", SteamAppID: "620", Online: true}, {ID: "none", SteamAppID: "621", Online: true}}})
	got, rpcErr := lookup(context.Background(), params)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	facts := got.(map[string]any)["facts"].([]fact)
	if len(facts) != 2 || facts[0].Report == nil || facts[0].Report.State != "few" || facts[0].Report.Count != 2 {
		t.Fatalf("few reports = %+v", facts)
	}
	if facts[1].Report == nil || facts[1].Report.State != "none" || facts[1].TTLSeconds != int(compat.ProtonMissTTL.Seconds()) {
		t.Fatalf("no reports = %+v, want asked again after a day", facts[1])
	}
}

// A source that does not answer is not "few reports": the game carries no
// report, and the core asks again soon instead of keeping the fact for a week.
func TestLookupAsksAgainWhenProtonDBDoesNotAnswer(t *testing.T) {
	useService(t, &compat.Service{Ratings: ratingLookupFunc(func(_ context.Context, id string) (compat.Summary, error) {
		if id == "621" {
			return compat.Summary{}, errors.New("temporary network error")
		}
		return compat.Summary{Tier: "gold", Confidence: "strong", Total: 10}, nil
	})})

	params, _ := json.Marshal(lookupParams{Games: []game{
		{ID: "one", SteamAppID: "620", Online: true},
		{ID: "two", SteamAppID: "621", Online: true},
		{ID: "three", SteamAppID: "622", Online: true},
		{ID: "offline", SteamAppID: "623"},
	}})
	got, rpcErr := lookup(context.Background(), params)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	facts := got.(map[string]any)["facts"].([]fact)
	if len(facts) != 4 {
		t.Fatalf("facts = %+v, want one per game", facts)
	}
	for _, i := range []int{0, 2} {
		if facts[i].Report == nil || facts[i].Report.State != "rated" || facts[i].TTLSeconds == 0 {
			t.Errorf("%s = %+v, want its rating kept", facts[i].ID, facts[i])
		}
	}
	if facts[1].Report != nil || facts[1].TTLSeconds != 0 {
		t.Errorf("no answer = %+v, want no report and ttlSeconds 0", facts[1])
	}
	if facts[3].Report != nil {
		t.Errorf("offline and never fetched = %+v, want no report", facts[3])
	}
}

// A source that doesn't answer leaves the fact incomplete: it is asked again
// after the core's retry delay, not in a week.
func TestLookupAsksAgainWhenDeckOrWikiDoesNotAnswer(t *testing.T) {
	down := errors.New("temporary network error")
	gold := func(context.Context, string) (compat.Summary, error) {
		return compat.Summary{Tier: "gold", Confidence: "strong", Total: 10}, nil
	}
	deck := func(err error) deckLookupFunc {
		return func(context.Context, string) (compat.DeckReport, error) {
			return compat.DeckReport{Rating: "verified"}, err
		}
	}
	wiki := func(err error) wikiLookupFunc {
		return func(context.Context, string) (compat.WikiRecord, error) {
			return compat.WikiRecord{Title: "Portal 2"}, err
		}
	}
	const week, day = 7 * 24 * 3600, 24 * 3600
	for name, c := range map[string]struct {
		deck, wiki error
		ttl        int
	}{
		"both answer":     {ttl: week},
		"no deck verdict": {deck: compat.ErrNotFound, ttl: day},
		"deck down":       {deck: down},
		"wiki down":       {wiki: down},
	} {
		t.Run(name, func(t *testing.T) {
			useService(t, &compat.Service{Ratings: ratingLookupFunc(gold), Deck: deck(c.deck), Wiki: wiki(c.wiki)})
			params, _ := json.Marshal(lookupParams{Games: []game{{ID: "one", SteamAppID: "620", Online: true, ProtectionOnline: true}}})
			got, rpcErr := lookup(context.Background(), params)
			if rpcErr != nil {
				t.Fatal(rpcErr)
			}
			f := got.(map[string]any)["facts"].([]fact)[0]
			if f.TTLSeconds != c.ttl {
				t.Errorf("ttlSeconds = %d, want %d", f.TTLSeconds, c.ttl)
			}
		})
	}
}

// Same for the anti-cheat list, which comes as one file for every game.
func TestLookupAsksAgainWithoutTheAntiCheatList(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		again  bool
	}{
		"list down":     {http.StatusNotFound, true},
		"list answered": {http.StatusOK, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(`[{"name":"Portal 2","storeIds":{"steam":"620"},"anticheats":["VAC"],"status":"Supported"}]`))
			}))
			defer srv.Close()
			useService(t, &compat.Service{
				Ratings:   ratingLookupFunc(noReports),
				AntiCheat: &compat.AntiCheatStore{Path: filepath.Join(t.TempDir(), "awacy.json"), URL: srv.URL, Fetch: compat.NewFetcher("test")},
			})
			params, _ := json.Marshal(lookupParams{Games: []game{{ID: "one", SteamAppID: "620", Online: true, ProtectionOnline: true}}})
			got, rpcErr := lookup(context.Background(), params)
			if rpcErr != nil {
				t.Fatal(rpcErr)
			}
			f := got.(map[string]any)["facts"].([]fact)[0]
			if again := f.TTLSeconds == 0; again != c.again {
				t.Errorf("%+v, want asked again soon = %v", f, c.again)
			}
		})
	}
}

// An old saved answer is shown while a fresh one is fetched; the core comes
// back for the fresh one soon.
func TestLookupComesBackAfterAnOldAnswer(t *testing.T) {
	old := time.Now().Add(-60 * 24 * time.Hour)
	fresh := time.Now()
	for name, c := range map[string]struct {
		proton, deck, wiki time.Time
		again              bool
	}{
		"all fresh":  {fresh, fresh, fresh, false},
		"old rating": {old, fresh, fresh, true},
		"old deck":   {fresh, old, fresh, true},
		"old wiki":   {fresh, fresh, old, true},
	} {
		t.Run(name, func(t *testing.T) {
			down := errors.New("temporary network error")
			useService(t, &compat.Service{
				Ratings: ratingLookupFunc(func(context.Context, string) (compat.Summary, error) { return compat.Summary{}, down }),
				Deck:    deckLookupFunc(func(context.Context, string) (compat.DeckReport, error) { return compat.DeckReport{}, down }),
				Wiki:    wikiLookupFunc(func(context.Context, string) (compat.WikiRecord, error) { return compat.WikiRecord{}, down }),
			})
			_ = svc.Cache.SetProtonDB("620", compat.ProtonEntry{Found: true, Tier: "gold", Confidence: "strong", Total: 10, FetchedAt: c.proton})
			_ = svc.Cache.SetDeck("620", compat.DeckEntry{Found: true, Rating: "verified", FetchedAt: c.deck})
			_ = svc.Cache.SetWiki("620", compat.WikiEntry{Found: true, FetchedAt: c.wiki})
			params, _ := json.Marshal(lookupParams{Games: []game{{ID: "one", SteamAppID: "620", Online: true, ProtectionOnline: true}}})
			got, rpcErr := lookup(context.Background(), params)
			if rpcErr != nil {
				t.Fatal(rpcErr)
			}
			f := got.(map[string]any)["facts"].([]fact)[0]
			if f.Report == nil || f.Report.Tier != "gold" || len(f.Badges) != 2 {
				t.Errorf("saved answers not shown: %+v", f)
			}
			if again := f.TTLSeconds == 0; again != c.again {
				t.Errorf("ttlSeconds = %d, want asked again soon = %v", f.TTLSeconds, c.again)
			}
		})
	}
}

// Protection facts have their own switch (issue #150): with it off, the wiki
// source is never asked, while ProtonDB ratings still go out.
func TestProtectionSwitchKeepsTheWikiSourceOffline(t *testing.T) {
	wikiAsked := 0
	useService(t, &compat.Service{Wiki: wikiLookupFunc(func(context.Context, string) (compat.WikiRecord, error) {
		wikiAsked++
		return compat.WikiRecord{Title: "Portal 2", AntiCheat: []string{"Easy Anti-Cheat"}}, nil
	}), Ratings: ratingLookupFunc(func(context.Context, string) (compat.Summary, error) {
		return compat.Summary{Tier: "platinum", Confidence: "strong", Total: 343}, nil
	})})

	lookupOne := func(g game) fact {
		t.Helper()
		params, _ := json.Marshal(lookupParams{Games: []game{g}})
		got, rpcErr := lookup(context.Background(), params)
		if rpcErr != nil {
			t.Fatal(rpcErr)
		}
		facts := got.(map[string]any)["facts"].([]fact)
		if len(facts) != 1 {
			t.Fatalf("facts = %+v", facts)
		}
		return facts[0]
	}

	off := lookupOne(game{ID: "off", SteamAppID: "620", Online: true})
	if wikiAsked != 0 {
		t.Fatalf("PCGamingWiki asked %d times with protection off", wikiAsked)
	}
	if off.Report == nil || off.Report.Tier != "platinum" {
		t.Fatalf("ratings should still fetch with protection off: %+v", off.Report)
	}

	on := lookupOne(game{ID: "on", SteamAppID: "620", Online: true, ProtectionOnline: true})
	if wikiAsked != 1 {
		t.Fatalf("PCGamingWiki asked %d times with protection on, want 1", wikiAsked)
	}
	if on.Wiki == nil {
		t.Fatalf("no wiki credit with protection on: %+v", on.Badges)
	}
}
