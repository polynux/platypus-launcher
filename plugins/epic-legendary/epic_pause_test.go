package epic_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"platypus/internal/jobs"
	"platypus/internal/plugtest"
	"platypus/internal/types"
)

func (e *env) login(t *testing.T) {
	t.Helper()
	var st types.AuthStatus
	good := map[string]any{"fields": map[string]string{"code": "abcdef0123456789abcdef0123456789"}}
	if err := e.call(t, "auth.complete", good, &st); err != nil || !st.LoggedIn {
		t.Fatalf("login: %+v, %v", st, err)
	}
}

// A slow legendary and a private config folder (where its resume file goes).
func slowLegendary(t *testing.T) string {
	t.Helper()
	t.Setenv("FAKE_LEGENDARY_STEP", "0.5")
	cfg := t.TempDir()
	t.Setenv("LEGENDARY_CONFIG_PATH", cfg)
	return cfg
}

func TestEpicPauseResumeFinishesTheInstall(t *testing.T) {
	slowLegendary(t)
	e := setup(t)
	e.login(t)
	game := e.library(t)["Goose"]
	j, err := e.q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, e.folder)
	if err != nil {
		t.Fatal(err)
	}
	plugtest.WaitFor(t, e.q, j.ID, "first progress", plugtest.Downloading)
	if err := e.q.Pause(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	plugtest.WaitState(t, e.q, j.ID, jobs.StatePaused)
	if err := e.q.Resume(j.ID); err != nil {
		t.Fatal(err)
	}
	if done := plugtest.WaitState(t, e.q, j.ID, jobs.StateDone); done.ID != j.ID {
		t.Fatalf("resumed under another id: %+v", done)
	}
	if !e.library(t)["Goose"].IsInstalled {
		t.Fatal("not installed after resume")
	}
}

func TestEpicDiscardRemovesPartialFolderAndResumeFile(t *testing.T) {
	cfg := slowLegendary(t)
	e := setup(t)
	e.login(t)
	game := e.library(t)["Goose"]
	os.MkdirAll(filepath.Join(e.folder, "Other"), 0o755)
	os.WriteFile(filepath.Join(e.folder, "Other", "keep.txt"), []byte("x"), 0o644)
	resume := filepath.Join(cfg, "tmp", "Goose.resume")

	j, _ := e.q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, e.folder)
	plugtest.WaitFor(t, e.q, j.ID, "first progress", plugtest.Downloading)
	if err := e.q.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	plugtest.WaitState(t, e.q, j.ID, jobs.StateCanceled)
	partial := filepath.Join(e.folder, "UntitledGooseGame")
	if !plugtest.Exists(filepath.Join(partial, ".cache")) || !plugtest.Exists(resume) {
		t.Fatalf("cancel must keep legendary's partial data (folder %v, resume %v)", plugtest.Exists(partial), plugtest.Exists(resume))
	}
	if err := e.q.Discard(context.Background(), j.ID); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if plugtest.Exists(partial) || plugtest.Exists(resume) {
		t.Fatalf("leftovers remain (folder %v, resume %v)", plugtest.Exists(partial), plugtest.Exists(resume))
	}
	if !plugtest.Exists(filepath.Join(e.folder, "Other", "keep.txt")) || !plugtest.Exists(e.folder) {
		t.Fatal("discard deleted something that wasn't the job's")
	}
	// The other, preinstalled game outside Platypus's folder is untouched.
	if !e.library(t)["Pre"].IsInstalled {
		t.Fatal("an installed game was affected")
	}
	// Installing afterwards works.
	j2, _ := e.q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, e.folder)
	plugtest.WaitState(t, e.q, j2.ID, jobs.StateDone)
}

// Canceling an update and discarding it leaves the installed game alone.
func TestEpicDiscardOfAnUpdateKeepsTheGame(t *testing.T) {
	cfg := slowLegendary(t)
	e := setup(t)
	e.login(t)
	game := e.library(t)["Goose"]
	j, _ := e.q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, e.folder)
	plugtest.WaitState(t, e.q, j.ID, jobs.StateDone)
	gameDir := filepath.Join(e.folder, "UntitledGooseGame")
	os.WriteFile(filepath.Join(cfg, "dummy"), nil, 0o644)

	// Hand-written record of a canceled update job, as the plugin would have
	// left it: no folders are ever attributed to an update.
	data := filepath.Join(filepath.Dir(e.games), "data", id)
	os.MkdirAll(data, 0o755)
	meta := `{"upd": {"app": "Goose", "installDir": "` + e.folder + `", "pre": [], "dirs": ["UntitledGooseGame", "../victim", "/"]}}`
	os.WriteFile(filepath.Join(data, "jobs-meta.json"), []byte(meta), 0o644)
	for _, kind := range []string{"update", "install"} {
		if err := e.call(t, "job.discard", map[string]any{"jobId": "upd", "id": "Goose", "kind": kind, "installDir": e.folder}, nil); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if !plugtest.Exists(filepath.Join(gameDir, "Binaries", "Game.exe")) {
			t.Fatalf("a %s discard deleted the installed game", kind)
		}
	}
}

func TestEpicDiscardRejectsBadJobIDs(t *testing.T) {
	e := setup(t)
	for _, bad := range []string{"../x", "", "a/b", ".."} {
		if err := e.call(t, "job.discard", map[string]any{"jobId": bad, "id": "Goose", "kind": "install", "installDir": e.folder}, nil); err == nil {
			t.Errorf("job id %q accepted", bad)
		}
	}
}

// A game that landed in the same folder after the cancel belongs to someone
// else (another store, the user): neither a discard nor a resume claims it.
func TestEpicDiscardKeepsAGameInstalledAfterTheCancel(t *testing.T) {
	slowLegendary(t)
	e := setup(t)
	e.login(t)
	game := e.library(t)["Goose"]
	other := func(name string) string {
		p := filepath.Join(e.folder, name, "game.exe")
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o644)
		return p
	}
	j, _ := e.q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, e.folder)
	plugtest.WaitFor(t, e.q, j.ID, "first progress", plugtest.Downloading)
	// Copied in by the user while the download runs.
	during := other("Copied During The Download")
	if err := e.q.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	plugtest.WaitState(t, e.q, j.ID, jobs.StateCanceled)
	time.Sleep(time.Second) // legendary stops
	first := other("Installed After Cancel")
	if err := e.q.Resume(j.ID); err != nil {
		t.Fatal(err)
	}
	plugtest.WaitFor(t, e.q, j.ID, "progress after resume", plugtest.Downloading)
	if err := e.q.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	plugtest.WaitState(t, e.q, j.ID, jobs.StateCanceled)
	time.Sleep(time.Second)
	second := other("Installed Before Discard")
	if err := e.q.Discard(context.Background(), j.ID); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if !plugtest.Exists(during) || !plugtest.Exists(first) || !plugtest.Exists(second) {
		t.Fatalf("the discard deleted another game (during the run: kept %v, before the resume: kept %v, before the discard: kept %v)", plugtest.Exists(during), plugtest.Exists(first), plugtest.Exists(second))
	}
	if plugtest.Exists(filepath.Join(e.folder, "UntitledGooseGame")) {
		t.Fatal("the partial folder is still there")
	}
}
