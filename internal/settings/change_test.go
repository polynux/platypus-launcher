package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"platypus/internal/types"
)

// A setter whose save fails leaves the settings as they were, for a value that
// was there and for one that wasn't: memory never says what the file doesn't.
func TestAFailedSaveChangesNothing(t *testing.T) {
	home := t.TempDir()
	exe := filepath.Join(home, "game.sh")
	if err := os.WriteFile(exe, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(home, "library")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "config")
	s := openStoreAt(t, filepath.Join(dir, "settings.json"), home)
	custom, err := s.AddCustomGame("Mine", exe)
	if err != nil {
		t.Fatal(err)
	}
	// Each setter runs for a game and a plugin with saved rows ("old") and for
	// ones without ("new").
	setters := map[string]func(id string) error{
		"backups folder":    func(string) error { _, err := s.SetBackupsFolder(folder); return err },
		"no backups folder": func(string) error { _, err := s.SetBackupsFolder(""); return err },
		"keep backups":      func(string) error { return s.SetKeepBackups(3) },
		"backups mode":      func(string) error { return s.SetBackupsMode(BackupsAll) },
		"after session":     func(string) error { return s.SetBackupAfterSession(false) },
		"game backup":       func(id string) error { return s.SetGameSaveBackup(id, "off") },
		"no game backup":    func(id string) error { return s.SetGameSaveBackup(id, "") },
		"save paths":        func(id string) error { return s.SetGameSavePaths(id, []string{"/x"}) },
		"no save paths":     func(id string) error { return s.SetGameSavePaths(id, nil) },
		"cloud plugin":      func(id string) error { return s.SetCloudPluginMode(id, types.CloudOff) },
		"cloud game":        func(id string) error { return s.SetCloudGameMode(id, types.CloudOff) },
		"no cloud game":     func(id string) error { return s.SetCloudGameMode(id, "") },
		"ratings":           func(string) error { return s.SetRatingsOnline(false) },
		"protection":        func(string) error { return s.SetProtectionOnline(false) },
		"artwork":           func(string) error { return s.SetArtworkOnline(false) },
		"game info":         func(string) error { return s.SetGameInfoOnline(false) },
		"info source":       func(id string) error { return s.SetInfoSource(id, "gog", "9") },
		"no info source":    func(id string) error { return s.SetInfoSource(id, "", "") },
		"compat app":        func(id string) error { return s.SetCompatAppID(id, "9") },
		"no compat app":     func(id string) error { return s.SetCompatAppID(id, "") },
		"status":            func(id string) error { return s.SetGameStatus(id, types.GameStatusBacklog) },
		"notes":             func(id string) error { return s.SetGameNotes(id, "new notes") },
		"options":           func(id string) error { return s.SetOptions(id, types.InstallOptions{"language": "de"}) },
		"no options":        func(id string) error { return s.SetOptions(id, nil) },
		"pin":               func(id string) error { return s.SetPin(id, types.VersionPin{Kind: types.PinBuild, ID: "9"}) },
		"no pin":            func(id string) error { return s.ClearPin(id) },
		"launch pick": func(id string) error {
			return s.SetLaunchPick(id, types.LaunchPick{Kind: types.LaunchPickEntry, ID: "new"})
		},
		"no launch pick":   func(id string) error { return s.SetLaunchPick(id, types.LaunchPick{Kind: types.LaunchPickAsk}) },
		"plugin values":    func(id string) error { return s.SetPluginValues(id, map[string]any{"a": "new"}) },
		"no plugin values": func(id string) error { return s.SetPluginValues(id, nil) },
		"plugin game values": func(id string) error {
			return s.SetPluginGameSettings(id, PluginGameValues{Source: "p", Values: map[string]any{"a": "new"}})
		},
		"no plugin game": func(id string) error { return s.SetPluginGameSettings(id, PluginGameValues{}) },
		"prune plugins":  func(string) error { return s.PrunePlugins(func(string) bool { return false }) },
		"prune games":    func(string) error { return s.PruneGames("p", nil) },
		"preset": func(id string) error {
			_, err := s.SavePrefixPreset(types.PrefixPreset{ID: id, Name: "new"})
			return err
		},
		"no preset":     func(id string) error { return s.DeletePrefixPreset(id) },
		"relocation":    func(id string) error { return s.SetRelocation(id, types.Relocation{From: "/a", To: "/new"}) },
		"no relocation": func(id string) error { return s.ClearRelocation(id) },
		"friends":       func(id string) error { return s.SetSocialEnabled(id, true) },
		"playing":       func(id string) error { return s.SetSocialPlaying(id, true) },
		"chat alerts":   func(id string) error { return s.SetChatAlerts(id, true) },
		"chat desktop":  func(string) error { return s.SetChatDesktopNotify(false) },
		"terms": func(id string) error {
			return s.AcceptTerms(id, []types.TermAcceptance{{ID: "eula", Version: "9", At: 9}})
		},
		"colour scheme":      func(string) error { return s.SetColorScheme(ColorSchemeBlack) },
		"accent":             func(string) error { return s.SetDefaultAccent("#123456") },
		"default runner":     func(string) error { return s.SetDefaultRunnerID("new") },
		"download limit":     func(string) error { return s.SetDownloadLimit(9) },
		"update window":      func(string) error { return s.SetUpdateWindow(UpdateWindow{Start: "01:00", End: "02:00"}) },
		"auto update":        func(string) error { return s.SetAutoUpdate(false) },
		"game auto update":   func(id string) error { return s.SetGameAutoUpdate(id, true) },
		"no game update":     func(id string) error { return s.SetGameAutoUpdate(id, false) },
		"prune updates":      func(string) error { return s.PruneAutoUpdateOff(nil) },
		"game tone":          func(string) error { return s.SetGameTone(GameToneWhole) },
		"language":           func(string) error { return s.SetLanguage("de") },
		"client notices":     func(string) error { return s.SetClientNotices(false) },
		"theme":              func(string) error { return s.SetTheme("new") },
		"tray":               func(string) error { return s.SetMinimizeToTray(true) },
		"prefixes folder":    func(string) error { _, err := s.SetPrefixesFolder(folder); return err },
		"no prefixes folder": func(string) error { _, err := s.SetPrefixesFolder(""); return err },
		"cleanup days":       func(string) error { return s.SetCancelCleanupDays(3) },
		"game settings":      func(id string) error { return s.SetGameSettings(id, map[string]any{"a": "new"}) },
		"plugin state":       func(id string) error { return s.SetPluginState(id, PluginState{Hash: "new"}) },
		"forget plugin":      func(id string) error { return s.ForgetPlugin(id, true) },
		"custom year":        func(string) error { return s.SetCustomGameYear(custom.ID, 2001) },
		"remove custom":      func(string) error { return s.RemoveCustomGame(custom.ID) },
		"add collection":     func(string) error { _, err := s.CreateCollection("New", types.SmartFilter{}); return err },
	}
	for _, name := range []string{"backups folder", "prefixes folder", "game backup", "save paths", "cloud plugin", "cloud game", "info source", "compat app", "status", "notes",
		"options", "pin", "launch pick", "plugin values", "plugin game values", "preset", "relocation", "friends", "playing", "chat alerts", "terms", "no game update", "game settings", "plugin state"} {
		if err := setters[name]("old"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// A file where the folder was: no save can succeed.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		raw, err := json.Marshal(s.data)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	s.Collections() // adds the built-in ones, whatever the save does
	before := state()
	for name, change := range setters {
		failed := 0
		for _, id := range []string{"old", "new"} {
			if change(id) != nil {
				failed++
			}
			if got := state(); got != before {
				t.Fatalf("%s for the %s row changed the settings though the save failed:\n%s\nwant\n%s", name, id, got, before)
			}
		}
		if failed == 0 {
			t.Errorf("%s reported no error for a save that failed", name)
		}
	}
}
