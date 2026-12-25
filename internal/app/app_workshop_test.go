package app

// The `workshop` capability (protocol 1.22): listing a game's subscriptions
// and queueing the sync job that writes them, driven through the echo plugin.

import (
	"testing"

	"platypus/internal/apperr"
	"platypus/internal/jobs"
	"platypus/internal/plugins"
	"platypus/internal/stores"
	"platypus/internal/types"
)

const (
	workshopProtocols = `["1.0","1.1","1.22"]`
	workshopCaps      = `["library","install","launch","auth","workshop"]`
)

func TestGameWorkshopListsAndSyncJobWritesIt(t *testing.T) {
	t.Parallel()
	e := versionsApp(t, workshopProtocols, workshopCaps)
	game := e.installedTiny(t)

	items, err := e.a.GetGameWorkshop(game)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ID != "900000001" || items[0].Title != "Echo Extra Level" || !items[0].Installed {
		t.Fatalf("items = %+v", items)
	}
	if items[1].NeedsUpdate != true || items[1].SizeBytes != 1<<20 {
		t.Fatalf("item with an update = %+v", items[1])
	}

	j, err := e.a.SyncWorkshop(game)
	if err != nil {
		t.Fatal(err)
	}
	if j.Kind != jobs.KindWorkshop || j.InstallDir != game.InstallDir || j.StoreGameID != "tiny" {
		t.Fatalf("sync job = %+v", j)
	}
	e.waitJob(t, j.ID, jobs.StateDone)
	if n := echoCalls(t, e.a)["workshop.sync"]; n != 1 {
		t.Fatalf("workshop.sync reached the plugin %d times, want 1", n)
	}

	items, err = e.a.GetGameWorkshop(game)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if !it.Installed || it.NeedsUpdate {
			t.Fatalf("after a sync: %+v", it)
		}
	}
}

func TestGameWorkshopIsOffOverOldProtocolsAndForUninstalledGames(t *testing.T) {
	t.Parallel()
	e := versionsApp(t, `["1.0","1.1"]`, workshopCaps)
	game := types.Game{ID: stores.GameID("echo", "tiny"), Source: "echo", Store: "echo",
		StoreAppID: "tiny", Title: "Echo Tiny"}
	if items, err := e.a.GetGameWorkshop(game); items != nil || err != nil {
		t.Fatalf("over 1.19: %v, %v; want nil and no error", items, err)
	}
	if n := echoCalls(t, e.a)["workshop.list"]; n != 0 {
		t.Fatalf("workshop.list was sent over 1.19: %d", n)
	}
	_, err := e.a.SyncWorkshop(game)
	if err == nil {
		t.Fatal("an uninstalled game was queued for a Workshop sync")
	}
	if apperr.CodeOf(err) != "workshop.unsupported" && apperr.CodeOf(err) != "game.notInstalled" {
		t.Fatalf("error code = %q (%v)", apperr.CodeOf(err), err)
	}
}

func TestWorkshopSyncRefusesAPluginWithoutTheCapability(t *testing.T) {
	t.Parallel()
	e := versionsApp(t, workshopProtocols, `["library","install","launch","auth"]`)
	game := types.Game{ID: stores.GameID("echo", "tiny"), Source: "echo", Store: "echo",
		StoreAppID: "tiny", Title: "Echo Tiny", IsInstalled: true}
	if _, err := e.a.SyncWorkshop(game); err == nil || apperr.CodeOf(err) != "workshop.unsupported" {
		t.Fatalf("err = %v", err)
	}
}

// Placement (protocol 1.22, issue #214) rides through normalizeWorkshop:
// known kinds and relative display paths survive, anything else is dropped
// so a hostile or stale plugin can't smuggle absolute paths into the UI.
func TestNormalizeWorkshopPlacement(t *testing.T) {
	t.Parallel()
	got := normalizeWorkshop([]plugins.WorkshopItem{
		{ID: "1", Title: "Sub", PlacementKind: "install-subfolder", PlacementPath: "portal2/maps/workshop"},
		{ID: "2", Title: "Client", PlacementKind: "client-only", PlacementPath: "steamapps/workshop/content/730"},
		{ID: "3", Title: "Steam", PlacementKind: "steam-library", PlacementPath: "steamapps/workshop/content/4321"},
		{ID: "4", Title: "Bogus", PlacementKind: "elsewhere", PlacementPath: "workshop"},
		{ID: "5", Title: "Absolute", PlacementKind: "install-subfolder", PlacementPath: "/home/u/workshop"},
		{ID: "6", Title: "Escape", PlacementKind: "steam-library", PlacementPath: "../content/4321"},
		{ID: "7", Title: "Plain"},
	})
	if len(got) != 7 {
		t.Fatalf("items = %+v", got)
	}
	if got[0].PlacementKind != "install-subfolder" || got[0].PlacementPath != "portal2/maps/workshop" {
		t.Fatalf("subfolder = %+v", got[0])
	}
	if got[1].PlacementKind != "client-only" || got[1].PlacementPath != "steamapps/workshop/content/730" {
		t.Fatalf("client-only = %+v", got[1])
	}
	if got[2].PlacementKind != "steam-library" || got[2].PlacementPath != "steamapps/workshop/content/4321" {
		t.Fatalf("steam-library = %+v", got[2])
	}
	for _, tc := range []struct {
		item types.WorkshopItem
		kind string
		path string
	}{
		{got[3], "", "workshop"},
		{got[4], "install-subfolder", ""},
		{got[5], "steam-library", ""},
		{got[6], "", ""},
	} {
		if tc.item.PlacementKind != tc.kind || tc.item.PlacementPath != tc.path {
			t.Fatalf("dropped placement mishandled: %+v", tc.item)
		}
	}
}
