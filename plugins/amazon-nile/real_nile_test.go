package amazon_test

// What nile does without saying so (checked against nile 1.2.0; the fake in
// testdata copies it): installed games are only in its own file, errors end
// with exit code 0, and files that didn't download count as installed.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"platypus/internal/jobs"
	"platypus/internal/stores"
	"platypus/internal/types"
)

// amazonStore changes the store's side of the fake nile.
func amazonStore(t *testing.T, side map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(side)
	if err := os.WriteFile(os.Getenv("FAKE_NILE_STATE")+".store", raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func listed(t *testing.T, store *stores.Plugin) []types.Game {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	games, err := store.Library(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return games
}

func run(t *testing.T, q *jobs.Queue, kind string, game types.Game, folder string) types.Job {
	t.Helper()
	j, err := q.Add(kind, id, game.ID, game.StoreAppID, game.Title, folder)
	if err != nil {
		t.Fatal(err)
	}
	return waitJob(t, q, j.ID)
}

func calls(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(os.Getenv("FAKE_NILE_STATE") + ".calls")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAmazonLibraryFollowsTheStore(t *testing.T) {
	m, _, store, _ := setup(t)
	if err := call(t, m, "library.list", nil, nil); err == nil || !strings.Contains(err.Error(), "log in to Amazon first") {
		t.Fatalf("library without a login: %v", err)
	}
	login(t, m)
	if got := len(listed(t, store)); got != 2 {
		t.Fatalf("%d games, want 2", got)
	}
	amazonStore(t, map[string]any{"games": 3})
	if got := len(listed(t, store)); got != 3 {
		t.Fatalf("%d games after claiming one, want 3", got)
	}
	amazonStore(t, map[string]any{"games": 3, "down": true})
	if got := len(listed(t, store)); got != 3 {
		t.Fatalf("%d games with the store down, want the 3 known ones", got)
	}
}

// An update goes into the folder the game is in, not where a new install
// would go.
func TestAmazonUpdateStaysInTheGamesFolder(t *testing.T) {
	m, q, store, folder := setup(t)
	login(t, m)
	elsewhere := filepath.Join(filepath.Dir(folder), "elsewhere")
	if j := run(t, q, jobs.KindInstall, listed(t, store)[0], elsewhere); j.State != jobs.StateDone {
		t.Fatalf("install: %+v", j)
	}
	amazonStore(t, map[string]any{"version": "v2"})
	game := listed(t, store)[0]
	if !game.UpdateAvailable || game.Version != "v1" {
		t.Fatalf("before the update: %+v", game)
	}
	if j := run(t, q, jobs.KindUpdate, game, folder); j.State != jobs.StateDone {
		t.Fatalf("update: %+v", j)
	}
	game = listed(t, store)[0]
	if game.UpdateAvailable || game.Version != "v2" || game.InstallDir != filepath.Join(elsewhere, "Amazon Game") {
		t.Fatalf("after the update: %+v", game)
	}
	if raw, _ := os.ReadFile(filepath.Join(game.InstallDir, "bin", "game.exe")); string(raw) != "MZv2" {
		t.Fatalf("game file = %q, want the new version", raw)
	}
}

func TestAmazonErrorsFailTheJob(t *testing.T) {
	m, q, store, folder := setup(t)
	login(t, m)
	game := listed(t, store)[0]
	amazonStore(t, map[string]any{"noSpace": true})
	if j := run(t, q, jobs.KindInstall, game, folder); j.State != jobs.StateFailed || !strings.Contains(j.Error, "Not enough space available") {
		t.Fatalf("install on a full disk: %+v", j)
	}
	amazonStore(t, map[string]any{})
	if j := run(t, q, jobs.KindInstall, game, folder); j.State != jobs.StateDone {
		t.Fatalf("install: %+v", j)
	}
	amazonStore(t, map[string]any{"noSpace": true, "version": "v2"})
	if j := run(t, q, jobs.KindUpdate, game, folder); j.State != jobs.StateFailed {
		t.Fatalf("update on a full disk: %+v", j)
	}
}

// Files that didn't download, or came damaged, are fetched again once; if that
// fails the job fails, and its retry looks at the files though nile calls the
// game up to date.
func TestAmazonMissingFilesAreRepaired(t *testing.T) {
	for _, problem := range []string{"drop", "corrupt"} {
		t.Run(problem, func(t *testing.T) {
			m, q, store, folder := setup(t)
			login(t, m)
			game := listed(t, store)[0]
			amazonStore(t, map[string]any{problem: []string{"data.pak"}})
			j := run(t, q, jobs.KindInstall, game, folder)
			if j.State != jobs.StateFailed || !strings.Contains(j.Error, "couldn't be downloaded") {
				t.Fatalf("install: %+v", j)
			}
			if got := calls(t); strings.Count(got, "verify amzn1.tt.1") != 1 {
				t.Fatalf("calls, want one repair:\n%s", got)
			}
			amazonStore(t, map[string]any{})
			if err := q.Retry(j.ID); err != nil {
				t.Fatal(err)
			}
			if j = waitJob(t, q, j.ID); j.State != jobs.StateDone {
				t.Fatalf("retry: %+v", j)
			}
			if st, err := os.Stat(filepath.Join(folder, "Amazon Game", "data.pak")); err != nil || st.Size() != 3*MIB {
				t.Fatalf("data.pak after the retry: %v, %v", st, err)
			}
			if left, _ := filepath.Glob(filepath.Join(folder, "Amazon Game", "*.patch")); len(left) != 0 {
				t.Fatalf("left behind: %v", left)
			}
		})
	}
}

// An update of a game with missing files repairs it first: nile would only
// fetch what changed between the versions.
func TestAmazonUpdateOfAnIncompleteGame(t *testing.T) {
	m, q, store, folder := setup(t)
	login(t, m)
	amazonStore(t, map[string]any{"drop": []string{"data.pak"}})
	if j := run(t, q, jobs.KindInstall, listed(t, store)[0], folder); j.State != jobs.StateFailed {
		t.Fatalf("install: %+v", j)
	}
	amazonStore(t, map[string]any{"version": "v2"})
	before := len(calls(t))
	if j := run(t, q, jobs.KindUpdate, listed(t, store)[0], folder); j.State != jobs.StateDone {
		t.Fatalf("update: %+v", j)
	}
	got := calls(t)[before:]
	if v, u := strings.Index(got, "verify amzn1.tt.1"), strings.Index(got, "update amzn1.tt.1"); v < 0 || u < v {
		t.Fatalf("calls, want a repair and then the update:\n%s", got)
	}
	if game := listed(t, store)[0]; game.Version != "v2" || game.UpdateAvailable {
		t.Fatalf("after the update: %+v", game)
	}
}

// A resume waits for the canceled nile to be gone and then runs, instead of
// being taken for that run and never ending.
func TestAmazonResumeWhileStopping(t *testing.T) {
	m, q, store, folder := setup(t)
	login(t, m)
	game := listed(t, store)[0]
	amazonStore(t, map[string]any{"slow": 1})
	j, err := q.Add(jobs.KindInstall, id, game.ID, game.StoreAppID, game.Title, folder)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(calls(t), "install amzn1.tt.1 --base-path") {
		if time.Now().After(deadline) {
			t.Fatal("nile never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := q.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	amazonStore(t, map[string]any{})
	if err := q.Resume(j.ID); err != nil {
		t.Fatal(err)
	}
	if got := waitJob(t, q, j.ID); got.State != jobs.StateDone {
		t.Fatalf("resumed: %+v", got)
	}
}

// A verifier may start with a dash, and nile prints the login keys.
func TestAmazonRegisterArguments(t *testing.T) {
	got := pyRun(t, `
sent = []
ha.send = lambda m: sent.append(str(m))
ha.setup_env = lambda: ""
ha.auth_status = lambda p=None: {"loggedIn": True, "user": "A"}
ha.nile = lambda *a, **k: (seen.extend(a), (1, "SECRET-TOKEN", "KeyError: 'entitlements'"))[1]
seen = []
ha.pending_login.update({"client_id": "c", "code_verifier": "-dash", "serial": "s", "url": "u", "at": ha.time.time()})
st = ha.auth_complete({"fields": {"code": "https://a/?openid.oa2.authorization_code=-CODE1234"}})
print(st["loggedIn"], "--code-verifier=-dash" in seen, "--code=-CODE1234" in seen, "SECRET" in "".join(sent), len(sent))
`)
	if got != "True True True False 1" {
		t.Fatalf("got %q, want a login with --name=value arguments, a warning and no key in it", got)
	}
}
