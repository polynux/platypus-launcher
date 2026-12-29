// Library refreshes (protocol 1.27) through the built plugin, with the fake
// core of stage1_test.go on the other side of the page bridge.
package main_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"platypus/internal/jsonrpc"
	"platypus/internal/plugins"
	"platypus/internal/plugtest"
)

// refreshStart is stage1Start on a prefix whose caches are encrypted: the
// library can only come from a client run.
func refreshStart(t *testing.T, extra map[string]string) (*plugtest.Session, *fakeCore, string) {
	t.Helper()
	sess, fc, prefix := stage1Start(t, extra)
	fc.manual()
	encryptCaches(t, sess, prefix)
	return sess, fc, prefix
}

func refreshSpec(t *testing.T, sess *plugtest.Session, prefix, jobID string) {
	t.Helper()
	var run plugins.ClientRunSpec
	call(t, sess, "client.refreshSpec", map[string]any{"prefix": prefix, "jobId": jobID}, &run)
	wantStage1Run(t, plugins.InstallAnswer{ClientRun: &run, ClientOwnsLocation: true})
}

// refreshRefused checks client.refreshSpec answers code with want in its message.
func refreshRefused(t *testing.T, sess *plugtest.Session, prefix string, code int, want string) {
	t.Helper()
	err := sess.Call("client.refreshSpec", map[string]any{"prefix": prefix, "jobId": "refused"}, nil)
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != code || !strings.Contains(rpcErr.Message, want) {
		t.Fatalf("client.refreshSpec: %v; want %d with %q", err, code, want)
	}
}

func refreshedAt(t *testing.T, sess *plugtest.Session) *int64 {
	t.Helper()
	var lib plugins.LibraryList
	call(t, sess, "library.list", nil, &lib)
	return lib.RefreshedAt
}

// The core asks for a run and gets the hidden isolated client. Its run reads
// the library, quits the client, and ends the core's job once it is gone;
// library.list then says when that was. A launch that was answered and never
// started doesn't claim the run: a refresh must not start a game.
func TestRefreshReadsTheLibrary(t *testing.T) {
	sess, fc, prefix := refreshStart(t, nil)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	call(t, sess, "game.launchSpec", map[string]any{"id": "635"}, nil)

	refreshSpec(t, sess, prefix, "refresh-1")
	fc.login("r1", "refresh-1")
	fc.waitSend("QueryGetConnectGameStateInfo")
	startsRefused(t, sess, "reading your library")
	visibleRefused(t, sess, prefix, "reading your library")
	refreshRefused(t, sess, prefix, -32002, "reading your library")
	fc.event("r1", "QueryResultGetConnectGameStateInfo", gameStates)
	fc.waitSend("MessageShutdown")
	if n := fc.jobNotes("job.done", "refresh-1"); len(n) != 0 {
		t.Fatal("the refresh ended before the client quit")
	}
	fc.state("r1", "closed", "refresh-1")
	fc.waitJobNote("job.done", "refresh-1")
	if slices.Contains(fc.sendNames(), "MessagePlayGame") {
		t.Fatal("the refresh started a game")
	}
	at := refreshedAt(t, sess)
	if at == nil || time.Since(time.Unix(*at, 0)) > time.Minute || time.Since(time.Unix(*at, 0)) < -time.Second {
		t.Fatalf("refreshedAt = %v, want now", at)
	}
	refreshSpec(t, sess, prefix, "refresh-2") // the client is free again
}

// An expired session ends the refresh with the code for it, a client that
// stalls without one; the kept library stays, as old as it was.
func TestRefreshThatFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		want string
		fail func(fc *fakeCore)
	}{
		{"expired session", plugins.CodeAuthRequired, "sign in again", func(fc *fakeCore) {
			fc.event("r1", "QueryResultDeleteSecureStorageItem", nil)
		}},
		{"stalled client", 0, "isn't answering", func(*fakeCore) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, fc, prefix := refreshStart(t, map[string]string{"PLATYPUS_UBISOFT_T_LOGIN": "0.5"})
			kept := `{"prefix": ` + mustJSON(t, prefix) + `, "games": [{"id": "111", "title": "PoP", "state": 1}]}`
			if err := os.WriteFile(keptFile(sess), []byte(kept), 0o644); err != nil {
				t.Fatal(err)
			}
			refreshSpec(t, sess, prefix, "refresh-1")
			fc.state("r1", "started", "refresh-1")
			fc.state("r1", "attached", "refresh-1")
			tc.fail(fc)
			fc.waitSend("MessageShutdown")
			fc.state("r1", "closed", "refresh-1")
			var u plugins.JobUpdate
			_ = json.Unmarshal(fc.waitJobNote("job.failed", "refresh-1"), &u)
			if u.Code != tc.code || !strings.Contains(u.Error, tc.want) {
				t.Fatalf("job.failed = %+v, want code %d with %q", u, tc.code, tc.want)
			}
			// A library kept before 0.6.0 has no date: it reads as old.
			if at := refreshedAt(t, sess); at == nil || *at != 0 {
				t.Fatalf("refreshedAt = %v, want 0", at)
			}
		})
	}
}

// The client may quit on MessageShutdown before its page answered the call:
// that is a normal end. One that stays up didn't get it, and the log says so.
func TestRefreshShutdownUnanswered(t *testing.T) {
	const warning = "MessageShutdown wasn't delivered"
	for _, quits := range []bool{true, false} {
		t.Run("client quits: "+strconv.FormatBool(quits), func(t *testing.T) {
			sess, fc, prefix := refreshStart(t, map[string]string{"PLATYPUS_UBISOFT_T_SHUTDOWN": "0.5"})
			fc.drops = "MessageShutdown"
			refreshSpec(t, sess, prefix, "refresh-1")
			fc.login("r1", "refresh-1")
			fc.waitSend("QueryGetConnectGameStateInfo")
			fc.event("r1", "QueryResultGetConnectGameStateInfo", gameStates)
			fc.waitSend("MessageShutdown")
			if quits {
				fc.state("r1", "closed", "refresh-1")
			}
			fc.waitJobNote("job.done", "refresh-1")
			if warned := strings.Contains(strings.Join(fc.logs(), "\n"), warning); warned == quits {
				t.Errorf("warned = %v; log:\n%s", warned, strings.Join(fc.logs(), "\n"))
			}
			if _, stops := fc.counts(); (stops == 0) != quits {
				t.Errorf("%d stops", stops)
			}
		})
	}
}

// The core asks for the opening spec each time the card reads the client's
// state: the refusal is logged once per run.
func TestRefusedOpeningLoggedOncePerRun(t *testing.T) {
	sess, fc, prefix := refreshStart(t, nil)
	for i, run := range []string{"r1", "r2"} {
		job := "refresh-" + run
		refreshSpec(t, sess, prefix, job)
		fc.state(run, "started", job)
		for range 3 {
			visibleRefused(t, sess, prefix, "reading your library")
		}
		if n := strings.Count(strings.Join(fc.logs(), "\n"), "the client's opening waits"); n != i+1 {
			t.Fatalf("%d refused openings logged after run %d, want one per run", n, i+1)
		}
		fc.state(run, "closed", job)
		fc.waitJobNote("job.failed", job)
	}
}

// What a run can't change is "unavailable right now", with why: the core
// tries again later instead of counting a failure.
func TestRefreshRefused(t *testing.T) {
	sess, _, prefix := refreshStart(t, nil)
	wantCode(t, sess, "client.refreshSpec", map[string]any{"prefix": prefix}, jsonrpc.CodeInvalidParams)
	refreshRefused(t, sess, filepath.Join(t.TempDir(), "none"), -32002, "isn't set up yet")

	// The caches the client writes itself need no refresh, and no date.
	plantCaches(t, prefix, [][]byte{configRecord(635, 0, gameYAML("Game", "Game.exe"))}, 635)
	if at := refreshedAt(t, sess); at != nil {
		t.Fatalf("refreshedAt = %d over the client's own caches, want none", *at)
	}

	// Nobody signed in to this client yet: the hidden one would only show
	// its password form.
	if err := os.RemoveAll(filepath.Join(cacheDir(prefix), "cache")); err != nil {
		t.Fatal(err)
	}
	refreshRefused(t, sess, prefix, -32002, "sign in")
}

// Without isolation there is no refresh, and nothing starts: the plugin says
// why, without a spec the core's own check might let through beside a client
// that still runs in the prefix it didn't ready.
func TestRefreshWithoutIsolation(t *testing.T) {
	for _, tc := range []struct{ sysctl, value, why string }{
		{"user/max_user_namespaces", "0", "(user.max_user_namespaces = 0)"},
		{"kernel/apparmor_restrict_unprivileged_userns", "1", "(AppArmor: kernel.apparmor_restrict_unprivileged_userns = 1)"},
	} {
		t.Run(tc.sysctl, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, tc.sysctl)
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(tc.value+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			sess, _, prefix := refreshStart(t, map[string]string{"PLATYPUS_UBISOFT_PROC_SYS": root})
			client := exec.Command("bash", "-c", "exec -a upc.exe sleep 30")
			client.Env = append(os.Environ(), "WINEPREFIX="+prefix)
			if err := client.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Process.Kill(); _ = client.Wait() }()
			refreshRefused(t, sess, prefix, -32000, "can't run in the background: the system blocks the isolation Platypus needs "+tc.why+", so Ubisoft games can't be read or started hidden.")
			refreshRefused(t, sess, prefix, -32000, "issue #10")
			if err := sess.Notify("locale.changed", map[string]string{"locale": "fr-FR"}); err != nil {
				t.Fatal(err)
			}
			refreshRefused(t, sess, prefix, -32000, "le système bloque l'isolation dont Platypus a besoin "+tc.why+", donc les jeux Ubisoft ne peuvent être ni lus ni lancés de façon cachée.")
			refreshRefused(t, sess, prefix, -32000, "ticket #10")
			if reg, err := os.ReadFile(filepath.Join(prefix, "user.reg")); err != nil || string(reg) != stage1UserReg {
				t.Fatalf("user.reg = %s (%v), want it untouched", reg, err)
			}
		})
	}
}
