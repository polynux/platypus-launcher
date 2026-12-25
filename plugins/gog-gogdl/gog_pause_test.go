package gog_test

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"platypus/internal/jobs"
	"platypus/internal/plugtest"
	"platypus/internal/types"
)

func firstGame(t *testing.T, store interface {
	Library(context.Context) ([]types.Game, error)
}) types.Game {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lib, err := store.Library(ctx)
	if err != nil || len(lib) != 1 {
		t.Fatalf("library: %+v, %v", lib, err)
	}
	return lib[0]
}

// A slow gogdl, so there is time to pause or cancel the download.
func slowGogdl(t *testing.T) { t.Setenv("FAKE_GOGDL_STEP", "0.5") }

func TestGogPauseResumeFinishesTheInstall(t *testing.T) {
	slowGogdl(t)
	m, q, store, folder := setup(t)
	login(t, m)
	game := firstGame(t, store)
	j, err := q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, folder)
	if err != nil {
		t.Fatal(err)
	}
	plugtest.WaitFor(t, q, j.ID, "first progress", plugtest.Downloading)
	if err := q.Pause(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	plugtest.WaitState(t, q, j.ID, jobs.StatePaused)
	if err := q.Resume(j.ID); err != nil {
		t.Fatal(err)
	}
	done := plugtest.WaitState(t, q, j.ID, jobs.StateDone)
	if done.ID != j.ID {
		t.Fatalf("resumed under another id: %+v", done)
	}
	if !plugtest.Exists(filepath.Join(folder, "SuperGame", "start.sh")) {
		t.Fatal("the resumed install didn't finish")
	}
	if !firstGame(t, store).IsInstalled {
		t.Fatal("not installed after resume")
	}
}

func TestGogDiscardRemovesThePartialFolderOnly(t *testing.T) {
	slowGogdl(t)
	m, q, store, folder := setup(t)
	login(t, m)
	game := firstGame(t, store)
	// Another game's folder, there before the download started.
	os.MkdirAll(filepath.Join(folder, "Other"), 0o755)
	os.WriteFile(filepath.Join(folder, "Other", "keep.txt"), []byte("x"), 0o644)

	j, _ := q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, folder)
	plugtest.WaitFor(t, q, j.ID, "first progress", plugtest.Downloading)
	if err := q.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	plugtest.WaitState(t, q, j.ID, jobs.StateCanceled)
	if !plugtest.Exists(filepath.Join(folder, "SuperGame")) {
		t.Fatal("cancel must keep the partial folder")
	}
	// Right after the cancel: gogdl is still stopping.
	if err := q.Discard(context.Background(), j.ID); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if plugtest.Exists(filepath.Join(folder, "SuperGame")) {
		t.Fatal("the partial game folder is still there")
	}
	if !plugtest.Exists(filepath.Join(folder, "Other", "keep.txt")) || !plugtest.Exists(folder) {
		t.Fatal("discard deleted something that wasn't the job's")
	}
	// A fresh install works afterwards.
	j2, _ := q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, folder)
	plugtest.WaitState(t, q, j2.ID, jobs.StateDone)
}

// A job whose plugin process crashed mid-install (no stop recorded) still
// discards exactly its own folder.
func TestGogDiscardAfterARestartedPlugin(t *testing.T) {
	slowGogdl(t)
	m, q, store, folder := setup(t)
	login(t, m)
	game := firstGame(t, store)
	j, _ := q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, folder)
	plugtest.WaitFor(t, q, j.ID, "first progress", plugtest.Downloading)
	// Cancel in Platypus's queue only, then call discard from a fresh plugin
	// process: nothing in memory knows the job.
	if err := q.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	plugtest.WaitState(t, q, j.ID, jobs.StateCanceled)
	time.Sleep(time.Second)
	if pid := m.Running(id); pid > 0 {
		syscall.Kill(pid, syscall.SIGKILL)
	}
	time.Sleep(200 * time.Millisecond)
	if err := q.Discard(context.Background(), j.ID); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if plugtest.Exists(filepath.Join(folder, "SuperGame")) {
		t.Fatal("the partial folder survived a plugin restart")
	}
}

func installOnce(t *testing.T, q *jobs.Queue, game types.Game, folder string) {
	t.Helper()
	j, _ := q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, folder)
	plugtest.WaitState(t, q, j.ID, jobs.StateDone)
}

// Even if a job's record names an installed game's folder, a discard keeps it:
// the folder is checked against what is installed, and an update never loses
// the game.
func TestGogDiscardKeepsInstalledGamesAndStaysInsideTheFolder(t *testing.T) {
	m, q, store, folder := setup(t)
	login(t, m)
	game := firstGame(t, store)
	installOnce(t, q, game, folder)
	outside := filepath.Join(filepath.Dir(folder), "victim")
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("x"), 0o644)

	meta := `{"bad": {"app": "1234", "installDir": "` + folder + `", "pre": [], "dirs": ["SuperGame", "../victim", "..", ".", "/", "a/b", ""]}}`
	data := filepath.Join(filepath.Dir(filepath.Dir(folder)), "data", id)
	os.MkdirAll(data, 0o755)
	if err := os.WriteFile(filepath.Join(data, "jobs-meta.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"install", "update"} {
		if err := call(t, m, "job.discard", map[string]any{"jobId": "bad", "id": "1234", "kind": kind, "installDir": folder}, nil); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	if !plugtest.Exists(filepath.Join(folder, "SuperGame", "start.sh")) {
		t.Fatal("an installed game was deleted")
	}
	if !plugtest.Exists(filepath.Join(outside, "keep.txt")) {
		t.Fatal("discard escaped the install folder")
	}
}

func TestGogDiscardRejectsBadJobIDs(t *testing.T) {
	m, _, _, folder := setup(t)
	for _, bad := range []string{"../x", "", "a/b", ".."} {
		err := call(t, m, "job.discard", map[string]any{"jobId": bad, "id": "1234", "kind": "install", "installDir": folder}, nil)
		if err == nil {
			t.Errorf("job id %q accepted", bad)
		}
	}
}

// A game that landed in the same folder after the cancel belongs to someone
// else (another store, the user): neither a discard nor a resume claims it.
func TestGogDiscardKeepsAGameInstalledAfterTheCancel(t *testing.T) {
	slowGogdl(t)
	m, q, store, folder := setup(t)
	login(t, m)
	game := firstGame(t, store)
	other := func(name string) string {
		p := filepath.Join(folder, name, "game.exe")
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o644)
		return p
	}
	j, _ := q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, folder)
	plugtest.WaitFor(t, q, j.ID, "first progress", plugtest.Downloading)
	// Copied in by the user while the download runs.
	during := other("Copied During The Download")
	if err := q.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	plugtest.WaitState(t, q, j.ID, jobs.StateCanceled)
	time.Sleep(time.Second) // gogdl stops
	first := other("Installed After Cancel")
	if err := q.Resume(j.ID); err != nil {
		t.Fatal(err)
	}
	plugtest.WaitFor(t, q, j.ID, "progress after resume", plugtest.Downloading)
	if err := q.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	plugtest.WaitState(t, q, j.ID, jobs.StateCanceled)
	time.Sleep(time.Second)
	second := other("Installed Before Discard")
	if err := q.Discard(context.Background(), j.ID); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if !plugtest.Exists(during) || !plugtest.Exists(first) || !plugtest.Exists(second) {
		t.Fatalf("the discard deleted another game (during the run: kept %v, before the resume: kept %v, before the discard: kept %v)", plugtest.Exists(during), plugtest.Exists(first), plugtest.Exists(second))
	}
	if plugtest.Exists(filepath.Join(folder, "SuperGame")) {
		t.Fatal("the partial folder is still there")
	}
}
