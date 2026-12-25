package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/jobs"
	"platypus/internal/savebackup"
	"platypus/internal/session"
	"platypus/internal/types"
)

// backupsEnv is a versionsEnv with a backup service rooted in the test dir.
func backupsEnv(t *testing.T) *versionsEnv {
	t.Helper()
	e := versionsApp(t, allVersions, echoCaps)
	e.a.sessions = session.NewTracker(func(types.SessionEvent) {})
	e.a.sessions.SetLogDir(filepath.Join(e.root, "logs"))
	e.a.savebk = savebackup.New(savebackup.Options{
		Settings: e.a.settings,
		DataDir:  filepath.Join(e.root, "data"),
		CacheDir: filepath.Join(e.root, "cache"),
		Home:     e.root,
	})
	return e
}

func TestGateNoPathsWithAndWithoutAllow(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	game := types.Game{ID: "tiny-1", Source: "echo", StoreAppID: "tiny", Title: "Echo Tiny"}
	g, err := e.a.backupBeforeDelete(context.Background(), game, "uninstall", false)
	if err == nil || apperr.CodeOf(err) != "savebackup.noPaths" {
		t.Fatalf("err = %v, want savebackup.noPaths", err)
	}
	if !g.NoPaths {
		t.Errorf("gate = %+v, want NoPaths", g)
	}
	g, err = e.a.backupBeforeDelete(context.Background(), game, "uninstall", true)
	if err != nil {
		t.Fatalf("allowNoSaves err = %v", err)
	}
	if !g.NoPaths || g.BackupID != "" {
		t.Errorf("gate = %+v, want bare NoPaths", g)
	}
}

func TestGateOffSkipsWithoutError(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	if err := e.a.settings.SetBackupsMode("off"); err != nil {
		t.Fatal(err)
	}
	game := types.Game{ID: "tiny-1", Source: "echo", StoreAppID: "tiny", Title: "Echo Tiny"}
	g, err := e.a.backupBeforeDelete(context.Background(), game, "uninstall", false)
	if err != nil || g.NoPaths || g.BackupID != "" {
		t.Errorf("gate = %+v, err = %v, want empty", g, err)
	}
}

func TestGateFailureDeletesNothing(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	saves := filepath.Join(installed.InstallDir, "saves")
	if err := os.MkdirAll(saves, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saves, "slot.sav"), []byte("progress"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.a.settings.SetGameSavePaths(installed.ID, []string{saves}); err != nil {
		t.Fatal(err)
	}
	// Break the backups folder: a file where the data dir should be.
	blocker := filepath.Join(e.root, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.a.savebk = savebackup.New(savebackup.Options{
		Settings: e.a.settings, DataDir: blocker,
		CacheDir: filepath.Join(e.root, "cache"), Home: e.root,
	})
	if _, err := e.a.backupBeforeDelete(context.Background(), installed, "uninstall", false); err == nil {
		t.Fatal("gate succeeded with an unwritable backups folder")
	}
	if _, err := os.Stat(filepath.Join(saves, "slot.sav")); err != nil {
		t.Errorf("the failed gate lost the saves: %v", err)
	}
	if _, err := os.Stat(installed.InstallDir); err != nil {
		t.Errorf("the failed gate lost the install dir: %v", err)
	}
}

// The uninstall order on the echo fixture: the backup (holding the save
// bytes) exists before game.uninstall deletes the install dir.
func TestUninstallBacksUpBeforeRemove(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	saves := filepath.Join(installed.InstallDir, "saves")
	if err := os.MkdirAll(saves, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saves, "slot.sav"), []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.a.settings.SetGameSavePaths(installed.ID, []string{saves}); err != nil {
		t.Fatal(err)
	}
	j, err := e.a.UninstallGame(installed)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(t, j.ID, jobs.StateDone)
	list := e.a.savebk.List(installed.ID)
	if len(list) != 1 {
		t.Fatalf("backups = %d, want 1 with trigger uninstall", len(list))
	}
	if list[0].Trigger != "uninstall" || list[0].Files != 1 {
		t.Errorf("backup = %+v, want 1 file with trigger uninstall", list[0])
	}
	if _, err := os.Stat(installed.InstallDir); !os.IsNotExist(err) {
		t.Errorf("install dir still there: %v", err)
	}
	meta, ok := savebackup.ReadBackupMeta(filepath.Join(e.root, "data", "backups"), installed.ID, list[0].ID)
	if !ok || len(meta.Files) != 1 || meta.Files[0].Size != int64(len("precious")) {
		t.Errorf("backup meta = %+v, want the save bytes", meta)
	}
}

func TestManualBackupAndRestoreJobs(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	saves := filepath.Join(e.root, "saves")
	if err := os.MkdirAll(saves, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saves, "a.sav"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.a.settings.SetGameSavePaths(installed.ID, []string{saves}); err != nil {
		t.Fatal(err)
	}
	j, err := e.a.CreateSaveBackup(installed)
	if err != nil {
		t.Fatal(err)
	}
	if j.Kind != jobs.KindBackup {
		t.Fatalf("kind = %q, want backup", j.Kind)
	}
	e.waitJob(t, j.ID, jobs.StateDone)
	list, err := e.a.ListSaveBackups(installed.ID)
	if err != nil || len(list) != 1 || list[0].Trigger != "manual" {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	// Clobber and restore through the job: the before-restore backup runs first.
	if err := os.WriteFile(filepath.Join(saves, "a.sav"), []byte("clobbered"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := e.a.RestoreSaveBackup(installed, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != jobs.KindRestore {
		t.Fatalf("kind = %q, want restore", r.Kind)
	}
	e.waitJob(t, r.ID, jobs.StateDone)
	data, _ := os.ReadFile(filepath.Join(saves, "a.sav"))
	if string(data) != "v1" {
		t.Errorf("restored = %q, want v1", data)
	}
	if got := len(e.a.savebk.List(installed.ID)); got != 2 {
		t.Errorf("backups = %d, want 2 (manual + before-restore)", got)
	}
	if err := e.a.DeleteSaveBackup(installed.ID, list[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := len(e.a.savebk.List(installed.ID)); got != 1 {
		t.Errorf("backups = %d after delete, want 1", got)
	}
}

func TestAfterSessionBackup(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	if err := e.a.settings.SetBackupAfterSession(true); err != nil {
		t.Fatal(err)
	}
	saves := filepath.Join(e.root, "saves")
	if err := os.MkdirAll(saves, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saves, "a.sav"), []byte("session-progress"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.a.settings.SetGameSavePaths(installed.ID, []string{saves}); err != nil {
		t.Fatal(err)
	}
	e.a.backupAfterSession(installed)
	list := e.a.savebk.List(installed.ID)
	if len(list) != 1 || list[0].Trigger != "after-session" {
		t.Fatalf("backups = %+v, want 1 after-session", list)
	}
}

func TestSessionHooksRunCloudFirstBackupSecond(t *testing.T) {
	t.Parallel()
	var order []string
	tr := session.NewTracker(func(types.SessionEvent) {})
	done := make(chan struct{})
	_, err := tr.StartDirect("g", exec.Command("true"), "true", nil,
		session.WithOnExit(func(session.ExitInfo) { order = append(order, "cloud") }),
		session.WithOnExit(func(session.ExitInfo) {
			order = append(order, "backup")
			close(done)
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("onExit hooks never ran")
	}
	if len(order) != 2 || order[0] != "cloud" || order[1] != "backup" {
		t.Errorf("order = %v, want [cloud backup]", order)
	}
}

func TestSavePathsReportOriginAndExistence(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	missing := filepath.Join(e.root, "not-there")
	existing := filepath.Join(e.root, "there")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.a.settings.SetGameSavePaths(installed.ID, []string{missing, existing}); err != nil {
		t.Fatal(err)
	}
	paths, err := e.a.GetSavePaths(installed)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 {
		t.Fatalf("paths = %+v, want 2", paths)
	}
	for _, p := range paths {
		if p.Origin != "user" {
			t.Errorf("origin = %q, want user", p.Origin)
		}
		want := p.Path == existing
		if p.Exists != want {
			t.Errorf("exists = %v for %s", p.Exists, p.Path)
		}
	}
	if !strings.Contains(installed.ID, "echo") {
		t.Errorf("game id = %q", installed.ID)
	}
}

// A manifest ** entry lists its static folder through GetSavePaths as found
// automatically and existing (issue #60): here a sideloaded native game with
// a compat Steam AppID matches a when-store-steam entry.
func TestGetSavePathsListsManifestGlobFolder(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	game := types.Game{ID: "rivage-test", Source: "custom", Title: "Rivage", Native: true}
	saves := filepath.Join(e.root, "Games", "Rivage", "SaveGames")
	if err := os.MkdirAll(saves, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saves, "savefile.sav"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.a.settings.SetCompatAppID(game.ID, "4094660"); err != nil {
		t.Fatal(err)
	}
	yaml := "Rivage:\n  files:\n    <home>/Games/Rivage/SaveGames/**/*.sav:\n      tags: [save]\n      when:\n        - store: steam\n"
	if _, err := savebackup.BuildIndex([]byte(yaml), filepath.Join(e.root, "cache")); err != nil {
		t.Fatal(err)
	}
	paths, err := e.a.GetSavePaths(game)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range paths {
		if p.Path == saves {
			found = true
			if p.Origin != "manifest" {
				t.Errorf("origin = %q, want manifest", p.Origin)
			}
			if !p.Exists {
				t.Error("SaveGames listed as missing, want existing")
			}
		}
	}
	if !found {
		t.Fatalf("paths = %+v, missing the SaveGames folder", paths)
	}
}

// saveVersions backs up n versions of one save file, a minute apart, and
// returns the file. The versions hold "v0" (the oldest), "v1", ….
func (e *versionsEnv) saveVersions(t *testing.T, game types.Game, n int) string {
	t.Helper()
	saves := filepath.Join(e.root, "saves")
	if err := os.MkdirAll(saves, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.a.settings.SetGameSavePaths(game.ID, []string{saves}); err != nil {
		t.Fatal(err)
	}
	save := filepath.Join(saves, "a.sav")
	base := time.Now().Add(-time.Hour)
	for i := range n {
		at := base.Add(time.Duration(i) * time.Minute)
		if err := os.WriteFile(save, fmt.Appendf(nil, "v%d", i), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(save, at, at); err != nil {
			t.Fatal(err)
		}
		if _, _, _, _, err := e.a.savebk.Backup(game, "manual", savebackup.BackupOptions{UserPaths: []string{saves}, Now: at}); err != nil {
			t.Fatal(err)
		}
	}
	return save
}

func hasBackup(list []types.SaveBackup, id string) bool {
	return slices.ContainsFunc(list, func(b types.SaveBackup) bool { return b.ID == id })
}

// Restoring the oldest version of a full list works and keeps it: the
// before-restore backup must not push the chosen version out.
func TestRestoreOldestBackupKeepsIt(t *testing.T) {
	t.Parallel()
	for _, keep := range []int{1, 3, 10} {
		t.Run(fmt.Sprintf("keep %d", keep), func(t *testing.T) {
			t.Parallel()
			e := backupsEnv(t)
			if err := e.a.settings.SetKeepBackups(keep); err != nil {
				t.Fatal(err)
			}
			installed := e.installedTiny(t)
			save := e.saveVersions(t, installed, keep)
			if err := os.WriteFile(save, []byte("played since"), 0o644); err != nil {
				t.Fatal(err)
			}
			list := e.a.savebk.List(installed.ID)
			if len(list) != keep {
				t.Fatalf("backups = %d, want %d", len(list), keep)
			}
			oldest := list[keep-1].ID
			j, err := e.a.RestoreSaveBackup(installed, oldest)
			if err != nil {
				t.Fatal(err)
			}
			e.waitJob(t, j.ID, jobs.StateDone)
			if data, _ := os.ReadFile(save); string(data) != "v0" {
				t.Errorf("restored = %q, want v0", data)
			}
			after := e.a.savebk.List(installed.ID)
			if !hasBackup(after, oldest) {
				t.Error("the restored backup is gone")
			}
			if after[0].Trigger != triggerBeforeRestore {
				t.Errorf("newest backup = %+v, want the before-restore one", after[0])
			}
		})
	}
}

// A backup made while a restore waits in the queue spares the version the
// restore is going to need.
func TestAfterSessionBackupSparesQueuedRestore(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	if err := e.a.settings.SetKeepBackups(2); err != nil {
		t.Fatal(err)
	}
	installed := e.installedTiny(t)
	save := e.saveVersions(t, installed, 2)
	oldest := e.a.savebk.List(installed.ID)[1].ID
	idle, err := jobs.Open(filepath.Join(e.root, "idle-jobs.json"), nil, nil) // never run: the restore stays queued
	if err != nil {
		t.Fatal(err)
	}
	e.a.jobs = idle
	if _, err := e.a.jobs.AddRestore(installed.Source, installed.ID, installed.StoreAppID, installed.Title, installed.InstallDir, oldest); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(save, []byte("played since"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.a.backupAfterSession(installed)
	list := e.a.savebk.List(installed.ID)
	if list[0].Trigger != triggerAfterSession || !hasBackup(list, oldest) {
		t.Errorf("backups = %+v, want the after-session one and %s", list, oldest)
	}
}

// customSaves makes a save folder outside home, the prefix and the game
// folder, holding slot.sav, and adds it to the game's save paths.
func (e *versionsEnv) customSaves(t *testing.T, game types.Game, name string) (dir, save string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), name)
	save = filepath.Join(dir, "deep", "slot.sav")
	if err := os.MkdirAll(filepath.Dir(save), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(save, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.a.settings.SetGameSavePaths(game.ID, []string{dir}); err != nil {
		t.Fatal(err)
	}
	return dir, save
}

func (e *versionsEnv) backupNow(t *testing.T, game types.Game) (types.Job, types.SaveBackup) {
	t.Helper()
	j, err := e.a.CreateSaveBackup(game)
	if err != nil {
		t.Fatal(err)
	}
	j = e.waitJob(t, j.ID, jobs.StateDone)
	return j, e.a.savebk.List(game.ID)[0]
}

// A save folder the user added anywhere on disk is backed up and restored to
// the same place, also when its name holds glob characters.
func TestCustomSaveFolderOutsideEveryRoot(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Saves", "Saves [old]"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := backupsEnv(t)
			installed := e.installedTiny(t)
			dir, save := e.customSaves(t, installed, name)
			j, b := e.backupNow(t, installed)
			if b.Files != 1 || b.Skipped != 0 || j.Leftover != "" {
				t.Fatalf("backup = %+v, note %q; want 1 file and no note", b, j.Leftover)
			}
			// The whole folder is gone, as on a new disk.
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			pv, err := e.a.PreviewRestoreSaveBackup(installed, b.ID)
			if err != nil || pv.Added != 1 || pv.Skipped != 0 {
				t.Errorf("preview = %+v, %v; want 1 added", pv, err)
			}
			r, err := e.a.RestoreSaveBackup(installed, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			if done := e.waitJob(t, r.ID, jobs.StateDone); done.Leftover != "" {
				t.Errorf("restore note = %q, want none", done.Leftover)
			}
			if data, err := os.ReadFile(save); err != nil || string(data) != "v1" {
				t.Errorf("restored = %q, %v; want v1", data, err)
			}
		})
	}
}

// The archive's own roots never open a folder: once the user removes the
// path, its files stay out, and a restore that placed nothing fails.
func TestRestoreOutsideCurrentSettingsFails(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	dir, save := e.customSaves(t, installed, "Saves")
	_, b := e.backupNow(t, installed)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := e.a.settings.SetGameSavePaths(installed.ID, nil); err != nil {
		t.Fatal(err)
	}
	pv, err := e.a.PreviewRestoreSaveBackup(installed, b.ID)
	if err != nil || pv.Files != 0 || pv.Skipped != 1 {
		t.Errorf("preview = %+v, %v; want 1 skipped", pv, err)
	}
	r, err := e.a.RestoreSaveBackup(installed, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if end := e.waitJobEnd(t, r.ID); end.State != jobs.StateFailed || end.ErrorCode != "savebackup.nothingRestored" {
		t.Errorf("job = %s %q (%s), want failed: nothing was restored", end.State, end.Error, end.ErrorCode)
	}
	if _, err := os.Stat(save); !os.IsNotExist(err) {
		t.Errorf("the restore wrote outside the game's settings: %v", err)
	}
}

// Files left out of a backup or a restore are counted on the job and the
// backup version, never dropped silently.
func TestSkippedSaveFilesAreReported(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	dir, save := e.customSaves(t, installed, "Saves")
	second := filepath.Join(dir, "second.sav")
	if err := os.WriteFile(second, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(save, filepath.Join(dir, "link.sav")); err != nil {
		t.Fatal(err)
	}
	// The same folder found twice still counts its link once.
	if err := e.a.settings.SetGameSavePaths(installed.ID, []string{dir, filepath.Join(dir, "*")}); err != nil {
		t.Fatal(err)
	}
	j, b := e.backupNow(t, installed)
	if b.Files != 2 || b.Skipped != 1 || !strings.Contains(j.Leftover, "left out 1 ") {
		t.Fatalf("backup = %+v, note %q; want 2 files and 1 left out", b, j.Leftover)
	}
	// One destination is a link now: refused and reported, the other restored.
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(save, second); err != nil {
		t.Fatal(err)
	}
	r, err := e.a.RestoreSaveBackup(installed, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done := e.waitJob(t, r.ID, jobs.StateDone); !strings.Contains(done.Leftover, "left out 1 ") {
		t.Errorf("restore note = %q, want 1 left out", done.Leftover)
	}
}

// A known save folder without files, and one that can't be written to: both
// failures reach the user as sentences the UI can translate.
func TestBackupFailuresAreCoded(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	_, save := e.customSaves(t, installed, "Saves")
	content, err := os.ReadFile(save)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(save); err != nil {
		t.Fatal(err)
	}
	fails := func(code, param, want string) {
		t.Helper()
		j, err := e.a.CreateSaveBackup(installed)
		if err != nil {
			t.Fatal(err)
		}
		if end := e.waitJobEnd(t, j.ID); end.State != jobs.StateFailed || end.ErrorCode != code || !strings.Contains(end.ErrorParams[param], want) {
			t.Errorf("job = %s %q (%s %v), want %s", end.State, end.Error, end.ErrorCode, end.ErrorParams, code)
		}
	}
	fails("savebackup.noneFound", "title", installed.Title)
	if err := os.WriteFile(save, content, 0o644); err != nil {
		t.Fatal(err)
	}
	// A file where the backups folder belongs.
	if err := os.WriteFile(filepath.Join(e.root, "data", "backups"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fails("savebackup.failed", "error", "not a directory")
}

// "Update save list" while the list's server fails.
func TestAFailedSaveListUpdateIsCoded(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	t.Cleanup(srv.Close)
	e.a.savebk = savebackup.New(savebackup.Options{Settings: e.a.settings, DataDir: t.TempDir(), CacheDir: t.TempDir(), ManifestURL: srv.URL, Client: srv.Client()})
	err := e.a.RefreshSaveManifest()
	if apperr.CodeOf(err) != "savebackup.listFailed" || !strings.Contains(apperr.ParamsOf(err)["error"], "500") {
		t.Fatalf("err = %v (%s)", err, apperr.CodeOf(err))
	}
}

// Save files that are all links: the backup fails and says so, and an
// uninstall carries the note.
func TestOnlySkippedSaveFiles(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	dir, save := e.customSaves(t, installed, "Saves")
	if err := os.Rename(save, filepath.Join(filepath.Dir(dir), "slot.sav")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(filepath.Dir(dir), "slot.sav"), save); err != nil {
		t.Fatal(err)
	}
	j, err := e.a.CreateSaveBackup(installed)
	if err != nil {
		t.Fatal(err)
	}
	if end := e.waitJobEnd(t, j.ID); end.State != jobs.StateFailed || !strings.Contains(end.Error, "all 1 save files") || end.ErrorCode != "savebackup.onlySkipped" {
		t.Errorf("job = %s %q (%s), want failed naming the skipped file", end.State, end.Error, end.ErrorCode)
	}
	u, err := e.a.UninstallGame(installed)
	if err != nil {
		t.Fatal(err)
	}
	if done := e.waitJob(t, u.ID, jobs.StateDone); !strings.Contains(done.Leftover, "left out 1 ") {
		t.Errorf("uninstall note = %q, want 1 left out", done.Leftover)
	}
}

// Canceling a restore while its safety backup still runs leaves the saves as
// they are.
func TestCanceledRestoreLeavesTheSavesAlone(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	save := e.saveVersions(t, installed, 2)
	oldest := e.a.savebk.List(installed.ID)[1].ID
	if err := os.WriteFile(save, []byte("played since"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.a.runCoreRestore(ctx, types.Job{ID: "canceled", GameID: installed.ID, Source: installed.Source, StoreGameID: installed.StoreAppID,
		Title: installed.Title, InstallDir: installed.InstallDir, Destination: oldest})
	if data, _ := os.ReadFile(save); string(data) != "played since" {
		t.Fatalf("the canceled restore wrote %q", data)
	}
}

// lateCancel is canceled from the second look at it on.
type lateCancel struct {
	context.Context
	looks atomic.Int32
}

func (c *lateCancel) Err() error {
	if c.looks.Add(1) > 1 {
		return context.Canceled
	}
	return nil
}

// A cancel during the safety backup restores nothing, and one that reached the
// queue before the run was registered keeps it from starting.
func TestRestoreCanceledDuringTheSafetyBackupOrTheStart(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	save := e.saveVersions(t, installed, 2)
	oldest := e.a.savebk.List(installed.ID)[1].ID
	if err := os.WriteFile(save, []byte("played since"), 0o644); err != nil {
		t.Fatal(err)
	}
	job := types.Job{ID: "canceled", GameID: installed.ID, Source: installed.Source, StoreGameID: installed.StoreAppID,
		Title: installed.Title, InstallDir: installed.InstallDir, Destination: oldest}
	ctx := &lateCancel{Context: context.Background()}
	e.a.runCoreRestore(ctx, job)
	if e.a.savebk.List(installed.ID)[0].Trigger != triggerBeforeRestore {
		t.Fatal("the safety backup never ran")
	}
	for name, start := range map[string]func(context.Context, types.Job) error{
		"restore": e.a.startCoreRestore, "backup": e.a.startCoreBackup, "move": e.a.startCoreMove, "remove": e.a.startCoreRemove,
	} {
		if err := start(ctx, job); err == nil {
			t.Errorf("a canceled %s started", name)
		}
		if e.a.backups.active(job.ID) || e.a.moves.active(job.ID) || e.a.removes.active(job.ID) {
			t.Errorf("the canceled %s is still registered", name)
		}
	}
	if data, _ := os.ReadFile(save); string(data) != "played since" {
		t.Fatalf("a canceled restore wrote %q", data)
	}
}

// A custom save path can be a single file.
func TestCustomSavePathThatIsAFile(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	_, save := e.customSaves(t, installed, "Saves")
	if err := e.a.settings.SetGameSavePaths(installed.ID, []string{save}); err != nil {
		t.Fatal(err)
	}
	_, b := e.backupNow(t, installed)
	if b.Files != 1 || b.Skipped != 0 {
		t.Fatalf("backup = %+v, want the one file", b)
	}
	if err := os.Remove(save); err != nil {
		t.Fatal(err)
	}
	r, err := e.a.RestoreSaveBackup(installed, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(t, r.ID, jobs.StateDone)
	if data, err := os.ReadFile(save); err != nil || string(data) != "v1" {
		t.Fatalf("restored = %q, %v; want v1", data, err)
	}
}

// Saves reached through a linked folder go back through it: Wine links
// Documents and friends out of the prefix by default, and the backup reads
// them there (issue #60).
func TestRestoreThroughALinkedSaveFolder(t *testing.T) {
	t.Parallel()
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	dir, save := e.customSaves(t, installed, "Documents")
	linked := filepath.Join(e.a.homeDir(), "Documents")
	if err := os.MkdirAll(filepath.Dir(linked), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, linked); err != nil {
		t.Fatal(err)
	}
	if err := e.a.settings.SetGameSavePaths(installed.ID, []string{filepath.Join(linked, "deep", filepath.Base(save))}); err != nil {
		t.Fatal(err)
	}
	_, b := e.backupNow(t, installed)
	if b.Files != 1 {
		t.Fatalf("backup = %+v, want the file behind the link", b)
	}
	if err := os.Remove(save); err != nil {
		t.Fatal(err)
	}
	r, err := e.a.RestoreSaveBackup(installed, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(t, r.ID, jobs.StateDone)
	if data, err := os.ReadFile(save); err != nil || string(data) != "v1" {
		t.Fatalf("restored = %q, %v; want v1", data, err)
	}
}
