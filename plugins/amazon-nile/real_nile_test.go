package amazon_test

// What nile does without saying so (checked against nile 1.2.0; the fake in
// testdata copies it): installed games are only in its own file, errors end
// with exit code 0, and files that didn't download count as installed.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
			if got := repairs(t); got != "update verify" {
				t.Fatalf("nile ran %q after the install, want one repair", got)
			}
			// A retry is a repair already: it isn't repeated when it fails.
			if err := q.Retry(j.ID); err != nil {
				t.Fatal(err)
			}
			if j = waitJob(t, q, j.ID); j.State != jobs.StateFailed || repairs(t) != "update verify update verify" {
				t.Fatalf("a retry that fails too: %+v, nile ran %q", j, repairs(t))
			}
			amazonStore(t, map[string]any{})
			if err := q.Retry(j.ID); err != nil {
				t.Fatal(err)
			}
			if j = waitJob(t, q, j.ID); j.State != jobs.StateDone {
				t.Fatalf("retry: %+v", j)
			}
			checkFiles(t, filepath.Join(folder, "Amazon Game"), "v1")
		})
	}
}

// repairs lists the update and verify runs so far.
func repairs(t *testing.T) string {
	t.Helper()
	var ran []string
	for _, line := range strings.Split(calls(t), "\n") {
		if cmd, _, ok := strings.Cut(line, " amzn1.tt.1 --path"); ok {
			ran = append(ran, cmd)
		}
	}
	return strings.Join(ran, " ")
}

// checkFiles wants the files of that version, and nothing else.
func checkFiles(t *testing.T, dir, version string) {
	t.Helper()
	if raw, _ := os.ReadFile(filepath.Join(dir, "bin", "game.exe")); string(raw) != "MZ"+version {
		t.Errorf("game.exe = %q, want version %s", raw, version)
	}
	if st, err := os.Stat(filepath.Join(dir, "data.pak")); err != nil || st.Size() != 3*MIB {
		t.Errorf("data.pak: %v, %v", st, err)
	}
	want := []string{"bin/game.exe", "data.pak", "fuel.json", "unins000.exe"}
	if version == "v1" {
		want = []string{"bin/game.exe", "data.pak", "fuel.json", "old.txt", "unins000.exe"}
	}
	if got := filesIn(t, dir); !slices.Equal(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
}

func filesIn(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A game with missing files ends complete and at the store's version, however
// it got there. nile takes a version for installed once it saw it, so the
// order of its commands matters, and so does remembering what failed.
func TestAmazonIncompleteGamesBecomeCurrent(t *testing.T) {
	incomplete := map[string]any{"drop": []string{"data.pak"}}
	v2 := map[string]any{"version": "v2"}
	for name, c := range map[string]struct {
		install map[string]any // the store during the install
		update  map[string]any // during a first update, if any
		kind    string         // the job that must repair it
	}{
		"an update of an incomplete install": {install: incomplete, kind: jobs.KindUpdate},
		"a retried install, a version later": {install: incomplete, kind: jobs.KindInstall},
		"an update whose repair failed too": {install: map[string]any{}, kind: jobs.KindUpdate, update: map[string]any{
			"version": "v2", "drop": []string{"bin/game.exe"}, "noManifest": []string{"verify"}}},
	} {
		t.Run(name, func(t *testing.T) {
			m, q, store, folder := setup(t)
			login(t, m)
			game := listed(t, store)[0]
			amazonStore(t, c.install)
			last := run(t, q, jobs.KindInstall, game, folder)
			if c.update != nil {
				amazonStore(t, c.update)
				last = run(t, q, jobs.KindUpdate, listed(t, store)[0], folder)
			}
			if last.State != jobs.StateFailed {
				t.Fatalf("with files missing: %+v", last)
			}
			// The next job comes later: what is left on the disk is old by then.
			anHourPasses(folder)
			amazonStore(t, v2)
			if j := run(t, q, c.kind, listed(t, store)[0], folder); j.State != jobs.StateDone {
				t.Fatalf("%s: %+v", c.kind, j)
			}
			if game = listed(t, store)[0]; game.Version != "v2" || game.UpdateAvailable {
				t.Fatalf("afterwards: %+v", game)
			}
			checkFiles(t, game.InstallDir, "v2")
		})
	}
}

func anHourPasses(folder string) {
	_ = filepath.WalkDir(folder, func(p string, _ os.DirEntry, _ error) error {
		old := time.Now().Add(-time.Hour)
		return os.Chtimes(p, old, old)
	})
}

// nile only deletes the game's own files: what a failed download left, maybe
// gigabytes, goes too. The user's own files stay, whatever their name.
func TestAmazonUninstallOfAnIncompleteGame(t *testing.T) {
	m, q, store, folder := setup(t)
	login(t, m)
	game := listed(t, store)[0]
	amazonStore(t, map[string]any{"drop": []string{"data.pak", "bin/game.exe"}})
	if j := run(t, q, jobs.KindInstall, game, folder); j.State != jobs.StateFailed {
		t.Fatalf("install: %+v", j)
	}
	dir := filepath.Join(folder, "Amazon Game")
	if got := filesIn(t, dir); !slices.Contains(got, "data.pak.patch") || !slices.Contains(got, "bin/game.exe.patch") {
		t.Fatalf("files = %v, want two partial ones", got)
	}
	mod := filepath.Join(dir, "mods", "fix.patch")
	if err := os.MkdirAll(filepath.Dir(mod), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mod, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if j := run(t, q, jobs.KindUninstall, game, folder); j.State != jobs.StateDone {
		t.Fatalf("uninstall: %+v", j)
	}
	if got := filesIn(t, dir); !slices.Equal(got, []string{"mods/fix.patch"}) {
		t.Fatalf("left behind: %v, want the user's file alone", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "bin")); !os.IsNotExist(err) {
		t.Fatalf("an empty folder was left: %v", err)
	}
}

// What a download left is known however its job ended, and still when a later
// version made the game complete without that file.
func TestAmazonUninstallAfterBrokenJobs(t *testing.T) {
	for name, jobsBefore := range map[string]func(t *testing.T, q *jobs.Queue, game types.Game, folder string){
		"a canceled update": func(t *testing.T, q *jobs.Queue, game types.Game, folder string) {
			run(t, q, jobs.KindInstall, game, folder)
			amazonStore(t, map[string]any{"version": "v2", "drop": []string{"bin/game.exe"}, "slow": 1})
			j, err := q.Add(jobs.KindUpdate, id, game.ID, game.StoreAppID, game.Title, folder)
			if err != nil {
				t.Fatal(err)
			}
			partial := filepath.Join(folder, "Amazon Game", "bin", "game.exe.patch")
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(partial); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the update left no partial file")
				}
			}
			if err := q.Cancel(context.Background(), j.ID); err != nil {
				t.Fatal(err)
			}
		},
		"a repair that breaks": func(t *testing.T, q *jobs.Queue, game types.Game, folder string) {
			amazonStore(t, map[string]any{"drop": []string{"data.pak"}})
			run(t, q, jobs.KindInstall, game, folder)
			amazonStore(t, map[string]any{"version": "v2", "drop": []string{"bin/game.exe"}, "noManifest": []string{"verify"}})
			run(t, q, jobs.KindUpdate, game, folder)
		},
		"a file the next version doesn't have": func(t *testing.T, q *jobs.Queue, game types.Game, folder string) {
			amazonStore(t, map[string]any{"drop": []string{"old.txt"}})
			run(t, q, jobs.KindInstall, game, folder)
			anHourPasses(folder)
			amazonStore(t, map[string]any{"version": "v2"})
			if j := run(t, q, jobs.KindUpdate, game, folder); j.State != jobs.StateDone {
				t.Fatalf("update: %+v", j)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, q, store, folder := setup(t)
			login(t, m)
			game := listed(t, store)[0]
			jobsBefore(t, q, game, folder)
			dir := filepath.Join(folder, "Amazon Game")
			if got := filesIn(t, dir); !slices.ContainsFunc(got, func(f string) bool { return strings.HasSuffix(f, ".patch") }) {
				t.Fatalf("files = %v, want a partial one", got)
			}
			amazonStore(t, map[string]any{"version": "v2"})
			if j := run(t, q, jobs.KindUninstall, game, folder); j.State != jobs.StateDone {
				t.Fatalf("uninstall: %+v", j)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("left behind: %v", filesIn(t, dir))
			}
		})
	}
}

// nile keeps the login keys until Amazon confirms the logout: say so without
// a connection, but any other failure, as with damaged keys, would come back
// each time and block a new login too, so the keys go all the same.
func TestAmazonLogoutThatFails(t *testing.T) {
	m, _, _, _ := setup(t)
	login(t, m)
	amazonStore(t, map[string]any{"down": true})
	if err := call(t, m, "auth.logout", nil, nil); err == nil || !strings.Contains(err.Error(), "still logged in") {
		t.Fatalf("logout without a connection: %v", err)
	}
	for _, side := range []map[string]any{{"refuseLogout": true}, {"badKeys": true}, {}} {
		amazonStore(t, side)
		var st types.AuthStatus
		if err := call(t, m, "auth.logout", nil, &st); err != nil || st.LoggedIn {
			t.Fatalf("logout with %v: %+v, %v", side, st, err)
		}
		if keys, _ := filepath.Glob(filepath.Join(m.DataDirOf(id), "nile-config", "nile", "*.enc")); len(keys) != 0 {
			t.Fatalf("logout with %v left the keys: %v", side, keys)
		}
		login(t, m)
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
