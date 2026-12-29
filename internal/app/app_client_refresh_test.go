//go:build !windows

package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/jobs"
	"platypus/internal/netstate"
	"platypus/internal/plugins"
	"platypus/internal/settings"
	"platypus/internal/stores"
	"platypus/internal/types"
)

// wineClientRefreshManifest is wineClientIsolationManifest speaking protocol
// 1.27: library refreshes through the client.
var wineClientRefreshManifest = strings.Replace(wineClientIsolationManifest, `"1.26"`, `"1.26","1.27"`, 1)

// refreshEnv is an echo whose library only its client reads (ECHO_REFRESH_FILE),
// with its client set up. file is that library's.
type refreshEnv struct {
	*fixturesEnv
	file string
	host *diskHost
}

func newRefreshEnv(t *testing.T, manifest string, env map[string]string) refreshEnv {
	t.Helper()
	file := filepath.Join(t.TempDir(), "library")
	merged := map[string]string{"ECHO_REFRESH_FILE": file}
	for k, v := range env {
		merged[k] = v
	}
	e := refreshEnv{fixturesEnv: fixturesAppWith(t, merged, manifest, true), file: file, host: &diskHost{}}
	e.a.host = e.host
	e.a.pluginEndWait = 5 * time.Second
	setupEchoClient(t, e.fixturesEnv)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		e.a.stopRefreshes(ctx, func(string) bool { return true })
	})
	return e
}

// readAgo says the client read the library that long ago.
func (e refreshEnv) readAgo(t *testing.T, ago time.Duration) {
	t.Helper()
	if err := os.WriteFile(e.file, []byte(fmt.Sprint(time.Now().Add(-ago).Unix())), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e refreshEnv) autoUpdates(t *testing.T, on bool) {
	t.Helper()
	if err := e.a.settings.SetAutoUpdate(on); err != nil {
		t.Fatal(err)
	}
}

// endWith picks how the next refresh ends (plugins/echo/refresh.go).
func (e refreshEnv) endWith(t *testing.T, how string) {
	t.Helper()
	if err := os.WriteFile(e.file+".end", []byte(how), 0o644); err != nil {
		t.Fatal(err)
	}
}

// list reads the library past the cache, like a UI read after its TTL.
func (e refreshEnv) list(t *testing.T) types.Library {
	t.Helper()
	e.a.invalidateLibrary("echo")
	return e.read(t)
}

func (e refreshEnv) read(t *testing.T) types.Library {
	t.Helper()
	lib, err := e.a.GetLibrary()
	if err != nil {
		t.Fatalf("GetLibrary: %v", err)
	}
	return lib
}

// specs is how many times the plugin was asked for a refresh run.
func (e refreshEnv) specs(t *testing.T) int {
	t.Helper()
	var calls map[string]int
	if err := e.a.plugins.Call(context.Background(), "echo", "calls", nil, &calls); err != nil {
		t.Fatal(err)
	}
	return calls["client.refreshSpec"]
}

// clientEvents is how many times the UI was told to read the client again.
func (e refreshEnv) clientEvents() int {
	e.host.mu.Lock()
	defer e.host.mu.Unlock()
	return strings.Count(strings.Join(e.host.events, " "), "client")
}

func (e refreshEnv) state(t *testing.T) types.ClientState {
	t.Helper()
	st, err := e.a.ClientState("echo")
	if err != nil {
		t.Fatalf("ClientState: %v", err)
	}
	return st
}

// ran waits until n runs were asked for and none is under way.
func (e refreshEnv) ran(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for e.specs(t) < n || e.state(t).Refreshing || e.a.clientRunHolding("echo") {
		if time.Now().After(deadline) {
			t.Fatalf("%d refresh runs asked for, state %+v; want %d over", e.specs(t), e.state(t), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// refreshing waits for a run to be under way.
func (e refreshEnv) refreshing(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !e.state(t).Refreshing; {
		if time.Now().After(deadline) {
			t.Fatal("no refresh run started")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func warningOf(lib types.Library, source string) *types.SourceWarning {
	for i := range lib.Warnings {
		if lib.Warnings[i].Source == source {
			return &lib.Warnings[i]
		}
	}
	return nil
}

// quiet checks that no refresh run is asked for beyond the n so far.
func (e refreshEnv) quiet(t *testing.T, n int, why string) {
	t.Helper()
	time.Sleep(400 * time.Millisecond)
	if got := e.specs(t); got != n {
		t.Fatalf("%s: %d refresh runs asked for, want %d", why, got, n)
	}
}

// A library the client never read is refreshed by itself: the store says so
// meanwhile, in place of its "nothing to list", then lists its games.
func TestRefreshWithNoLibrary(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	lib := e.list(t)
	if len(lib.Games) != 0 || warningOf(lib, "echo") == nil {
		t.Fatalf("library = %d games, %+v; want none and a warning", len(lib.Games), lib.Warnings)
	}
	e.refreshing(t)
	w := warningOf(e.read(t), "echo")
	if w == nil || !w.Refreshing || w.Unavailable || w.Notice == nil || w.Notice.Code != "client.refreshing" || w.Notice.Params["client"] != "Echo" {
		t.Fatalf("warning during the refresh = %+v, want the library being read", w)
	}
	if st := e.state(t); !st.CanRefresh || st.Refresh == nil || st.Refresh.Code != "client.refreshing" || !st.ClientRunBusy {
		t.Fatalf("client state during the refresh = %+v", st)
	}
	e.ran(t, 1)
	// Listed again without anyone asking: the cache holds it.
	if lib = e.read(t); len(lib.Games) == 0 || warningOf(lib, "echo") != nil {
		t.Fatalf("library after the refresh = %d games, %+v; want the games and no warning", len(lib.Games), lib.Warnings)
	}
	if st := e.state(t); st.Refresh != nil || st.ClientRunBusy {
		t.Fatalf("client state after the refresh = %+v, want nothing left to say", st)
	}
	if changes := e.clientEvents(); changes != 2 {
		t.Fatalf("%d client events, want one as the refresh starts and one as it ends", changes)
	}
	e.list(t)
	e.quiet(t, 1, "a library just read")
}

// Only an old library is refreshed by itself.
func TestRefreshOfAnOldLibrary(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	e.autoUpdates(t, false)
	e.readAgo(t, refreshMaxAge-time.Hour)
	if lib := e.list(t); len(lib.Games) == 0 {
		t.Fatalf("library = %+v, want the kept games", lib.Warnings)
	}
	e.quiet(t, 0, "a library younger than the limit")
	e.readAgo(t, refreshMaxAge+time.Hour)
	if lib := e.list(t); len(lib.Games) == 0 {
		t.Fatalf("library = %+v, want the kept games", lib.Warnings)
	}
	e.ran(t, 1)
	e.list(t)
	e.quiet(t, 1, "a library just read")
}

// With automatic updates on, a day is enough: updates show only once the client
// read the library.
func TestRefreshDailyForAutomaticUpdates(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	e.autoUpdates(t, false)
	e.readAgo(t, 25*time.Hour)
	e.list(t)
	e.quiet(t, 0, "a day-old library without automatic updates")
	e.autoUpdates(t, true)
	e.readAgo(t, 23*time.Hour)
	e.list(t)
	e.quiet(t, 0, "a library read less than a day ago")
	e.readAgo(t, 25*time.Hour)
	e.list(t)
	e.ran(t, 1)
	e.list(t)
	e.quiet(t, 1, "a library just read")
}

// The user's refresh runs whatever the library's age, and works in a fresh
// core whose plugin hasn't started yet.
func TestRefreshOnDemand(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	e.readAgo(t, time.Hour)
	if err := e.a.RefreshClientLibrary("echo"); err != nil {
		t.Fatalf("RefreshClientLibrary: %v", err)
	}
	if err := e.a.RefreshClientLibrary("echo"); apperr.CodeOf(err) != "client.readingLibrary" {
		t.Fatalf("second refresh at once: %v, want client.readingLibrary", err)
	}
	e.ran(t, 1)
	if at, _ := os.ReadFile(e.file); string(at) < fmt.Sprint(time.Now().Add(-time.Minute).Unix()) {
		t.Fatalf("the library was last read at %s, want now", at)
	}
	if err := e.a.RefreshClientLibrary("nope"); err == nil {
		t.Fatal("an unknown source refreshed")
	}
}

// A failed refresh is the last one the core starts by itself. An expired
// session reads as logged out, with where to sign in; the user's next
// refresh, once signed in, settles it.
func TestRefreshOnceAfterAFailure(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	e.endWith(t, "login")
	e.list(t)
	e.ran(t, 1)
	w := warningOf(e.list(t), "echo")
	if w == nil || !w.NeedsAuth || w.Refreshing || w.Unavailable || w.Notice == nil || w.Notice.Code != "client.signIn" || !strings.Contains(w.Message, "sign in again") {
		t.Fatalf("warning after an expired session = %+v, want the sign-in one", w)
	}
	if st := e.state(t); st.Refresh == nil || st.Refresh.Code != "client.signIn" {
		t.Fatalf("client state = %+v, want why the refresh failed", st)
	}
	e.list(t)
	e.quiet(t, 1, "after a failed refresh")

	// Over a library that lists, the expired session still says so.
	e.readAgo(t, refreshMaxAge+time.Hour)
	lib := e.list(t)
	if w := warningOf(lib, "echo"); len(lib.Games) == 0 || w == nil || !w.NeedsAuth {
		t.Fatalf("library = %d games, %+v; want the kept games and the sign-in warning", len(lib.Games), w)
	}
	e.quiet(t, 1, "an old library after a failed refresh")

	e.endWith(t, "")
	if err := e.a.RefreshClientLibrary("echo"); err != nil {
		t.Fatalf("RefreshClientLibrary: %v", err)
	}
	e.ran(t, 2)
	if w := warningOf(e.read(t), "echo"); w != nil || e.state(t).Refresh != nil {
		t.Fatalf("warning after a refresh that worked = %+v", w)
	}
}

// Any run of the client reads the library, a launch's or an install's too:
// one that did since a refresh failed settles it, and the core refreshes by
// itself again.
func TestRefreshFailureIsForgotten(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	e.readAgo(t, time.Minute)
	e.endWith(t, "login")
	if err := e.a.RefreshClientLibrary("echo"); err != nil {
		t.Fatalf("RefreshClientLibrary: %v", err)
	}
	e.ran(t, 1)
	if w := warningOf(e.list(t), "echo"); w == nil || !w.NeedsAuth {
		t.Fatalf("warning = %+v, want the sign-in one: the library is older than it", w)
	}
	told := e.clientEvents()
	e.readAgo(t, -time.Minute) // later than the failure
	if w := warningOf(e.list(t), "echo"); w != nil || e.state(t).Refresh != nil {
		t.Fatalf("warning = %+v, card = %+v; want nothing left of the failure", w, e.state(t).Refresh)
	}
	if n := e.clientEvents() - told; n != 1 {
		t.Fatalf("%d client events, want one for the card", n)
	}
	e.endWith(t, "")
	e.readAgo(t, refreshMaxAge+time.Hour)
	e.list(t)
	e.ran(t, 2)
}

// The plugin's word on a refresh wins over how its client exited, and comes
// after it.
func TestRefreshWordAfterACrash(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	e.endWith(t, "crash")
	if err := e.a.RefreshClientLibrary("echo"); err != nil {
		t.Fatalf("RefreshClientLibrary: %v", err)
	}
	e.ran(t, 1)
	if st := e.state(t); st.Refresh == nil || st.Refresh.Code != "client.signIn" {
		t.Fatalf("client state = %+v, want the plugin's word, not the exit", st.Refresh)
	}
}

// A refresh says how it ended before it frees the client: the next one, which
// starts right then, keeps its own state.
func TestRefreshEndsBeforeTheNext(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	e.a.pluginEndWait = time.Second
	e.readAgo(t, time.Hour)
	e.endWith(t, "silent")
	if err := e.a.RefreshClientLibrary("echo"); err != nil {
		t.Fatalf("RefreshClientLibrary: %v", err)
	}
	e.a.refreshes.mu.Lock() // it can't say how it ended
	time.Sleep(1700 * time.Millisecond)
	free := !e.a.clientRunHolding("echo")
	e.a.refreshes.mu.Unlock()
	if free {
		t.Fatal("the client is free before the refresh said how it ended")
	}
	e.endWith(t, "")
	for deadline := time.Now().Add(10 * time.Second); ; {
		err := e.a.RefreshClientLibrary("echo")
		if err == nil {
			break
		}
		if apperr.CodeOf(err) != "client.readingLibrary" || time.Now().After(deadline) {
			t.Fatalf("the next refresh: %v", err)
		}
	}
	e.ran(t, 2)
	if st := e.state(t); st.Refresh != nil {
		t.Fatalf("client state = %+v, want the second refresh, which worked", st.Refresh)
	}
}

// The card never reads "being refreshed" with a free client: its buttons
// would start what the core refuses.
func TestRefreshingClientIsBusy(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	e.a.refreshes.set("echo", sourceRefresh{job: "refresh-echo-x"}) // it began after the look at the holds
	if st := e.state(t); !st.Refreshing || !st.ClientRunBusy || st.Refresh == nil {
		t.Fatalf("client state = %+v, want a refresh and a busy client", st)
	}
}

// Turning a plugin off waits for its refresh, not forever.
func TestStopRefreshesIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &App{clientRunSource: map[string]clientRunTarget{"stuck": {source: "echo", kind: kindRefresh}}}
		if _, err := a.clientRuns.begin("stuck", func() {}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		start := time.Now()
		a.stopRefreshes(ctx, func(string) bool { return true })
		if waited := time.Since(start); waited != 30*time.Second {
			t.Fatalf("waited %s for a refresh that never stops, want 30s", waited)
		}
	})
}

// Every way a run can go wrong ends it with a coded reason, and none starts
// another by itself. Over a library that still lists, only the card says so.
func TestRefreshFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ end, code, says string }{
		{"fail", "client.refreshFailed", "the fake client stalled"},
		{"silent", "client.runNeverEnded", "the refresh"},
	} {
		t.Run(tc.end, func(t *testing.T) {
			e := newRefreshEnv(t, wineClientRefreshManifest, nil)
			e.a.pluginEndWait = 300 * time.Millisecond
			e.endWith(t, tc.end)
			e.list(t)
			e.ran(t, 1)
			w := warningOf(e.list(t), "echo")
			if w == nil || !w.Unavailable || w.Notice == nil || w.Notice.Code != tc.code || !strings.Contains(w.Message, tc.says) {
				t.Fatalf("warning = %+v, want %s with %q", w, tc.code, tc.says)
			}
			e.readAgo(t, refreshMaxAge+time.Hour)
			if w := warningOf(e.list(t), "echo"); w != nil || e.state(t).Refresh == nil {
				t.Fatalf("warning = %+v, card = %+v; want it on the card only", w, e.state(t).Refresh)
			}
			e.quiet(t, 1, "after a failed refresh")
		})
	}
}

// A spec the core refuses is a failure too, with a code: here one that names
// a program outside the client's prefix.
func TestRefreshWithABadSpec(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	e.endWith(t, "escape")
	if err := e.a.RefreshClientLibrary("echo"); apperr.CodeOf(err) != "client.refreshFailed" || !strings.Contains(err.Error(), "outside its prefix") {
		t.Fatalf("RefreshClientLibrary: %v, want client.refreshFailed", err)
	}
	if st := e.state(t); st.Refresh == nil || st.Refresh.Code != "client.refreshFailed" || st.Refreshing || st.ClientRunBusy {
		t.Fatalf("client state = %+v, want the failure and a free client", st)
	}
	e.list(t)
	e.quiet(t, 1, "after a bad spec")
}

// A run that leaves the library as old as it was doesn't start the next one.
func TestRefreshThatChangesNothing(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	e.endWith(t, "same")
	e.list(t)
	e.ran(t, 1)
	e.list(t)
	e.quiet(t, 1, "after a refresh that changed nothing")
}

// No refresh starts beside a job, a game or the open client, by itself or
// asked for, and none of them is disturbed. Once they are over it goes.
func TestRefreshRefusedWhileBusy(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, map[string]string{"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_HOLD": "1"})
	refused := func(what, code string) {
		t.Helper()
		if err := e.a.RefreshClientLibrary("echo"); apperr.CodeOf(err) != code {
			t.Fatalf("refresh beside %s: %v, want %s", what, err, code)
		}
		e.list(t) // no library: due
		e.quiet(t, 0, "beside "+what)
		if st := e.state(t); st.Refreshing || st.Refresh != nil {
			t.Fatalf("a refused refresh left %+v", st)
		}
	}

	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	waitRunning(t, e.fixturesEnv, j.ID)
	refused("an install", "client.jobPending")
	if got := jobNow(e.fixturesEnv, j.ID); got.State != jobs.StateRunning {
		t.Fatalf("job = %s %q, want it still running", got.State, got.Error)
	}
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	e.waitJob(t, j.ID, jobs.StateCanceled)

	if _, err := e.a.OpenClient("echo"); err != nil {
		t.Fatalf("OpenClient: %v", err)
	}
	refused("the open client", "client.open")
	if !e.state(t).Running {
		t.Fatal("the refused refresh closed the client")
	}
	e.a.stopOpenClient("echo")

	if _, err := e.a.LaunchGame(wineGame()); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	ev := waitSessionState(t, e.fixturesEnv, wineGame().ID, "running")
	parent := parentPid(t, ev.PID)
	refused("a game", "client.gameRunning")
	if !e.a.isRunning(wineGame().ID) {
		t.Fatal("the refused refresh stopped the game")
	}
	if err := e.a.StopGame(wineGame().ID); err != nil {
		t.Fatalf("StopGame: %v", err)
	}
	waitSessionState(t, e.fixturesEnv, wineGame().ID, "stopped")
	_ = killProcess(parent)

	e.list(t)
	e.ran(t, 1)
}

// eventHost notes, at each "client" event, whether the client was held.
type eventHost struct {
	*diskHost
	held func() bool
	seen chan bool
}

func (h eventHost) Emit(event string, data ...any) {
	h.diskHost.Emit(event, data...)
	if event == "client" {
		h.seen <- h.held()
	}
}

// A refresh the plugin refuses as "not now" held the client while it asked:
// the UI is told once it is free again, and what it reads then starts nothing.
func TestRefreshNotNowFreesTheCard(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	client := filepath.Join(stores.ClientPrefixDir("echo", e.a.effectivePrefixesFolder()), "drive_c", "echo-client")
	if err := os.RemoveAll(client); err != nil {
		t.Fatal(err)
	}
	seen := make(chan bool, 10)
	e.a.host = eventHost{e.host, func() bool { return e.a.clientRunHolding("echo") }, seen}
	told := func(what string) {
		t.Helper()
		select {
		case held := <-seen:
			if held {
				t.Fatalf("%s: the UI was told while the client was still held", what)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the UI wasn't told that the client is free", what)
		}
	}
	if err := e.a.RefreshClientLibrary("echo"); !plugins.IsUnavailable(err) {
		t.Fatalf("RefreshClientLibrary: %v, want the plugin's not now", err)
	}
	told("asked for")
	e.list(t) // no library: due, so by itself
	told("by itself")
	e.read(t) // what the UI does at the event
	e.quiet(t, 2, "after a not now")
	if len(seen) != 0 {
		t.Fatalf("%d more client events after a not now", len(seen))
	}
}

// A job that is only queued doesn't keep the library from being read, however
// long it stays there: it waits for the refresh and starts after it.
func TestRefreshBesideAQueuedJob(t *testing.T) {
	t.Setenv("ECHO_CLIENT_RUN_SLEEP", "0")
	e := newRefreshEnv(t, wineClientRefreshManifest, map[string]string{"ECHO_CLIENT_RUN": "1"})
	e.readAgo(t, time.Hour)
	e.endWith(t, "wait")
	at := func(d time.Duration) string { return time.Now().Add(d).Format("15:04") }
	e.a.jobs.SetUpdateWindow(settings.UpdateWindow{Enabled: true, Start: at(2 * time.Hour), End: at(3 * time.Hour)})
	game := tinyInstallGame()
	j, err := e.a.jobs.AddAuto("echo", game.ID, game.StoreAppID, game.Title, filepath.Join(t.TempDir(), "tiny"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A slow scan is under way: no library read can say what the job waits for.
	e.a.scanMu.Lock()
	err = e.a.RefreshClientLibrary("echo")
	why := jobNow(e.fixturesEnv, j.ID).Waiting
	e.a.scanMu.Unlock()
	if err != nil {
		t.Fatalf("RefreshClientLibrary beside a queued job: %v", err)
	}
	if why == nil || why.Code != "client.refreshing" || why.Params["client"] != "Echo" {
		t.Fatalf("the job says it waits for %+v, want the refresh", why)
	}
	e.refreshing(t)
	e.a.jobs.SetUpdateWindow(settings.UpdateWindow{}) // its turn has come
	time.Sleep(400 * time.Millisecond)
	if got := jobNow(e.fixturesEnv, j.ID); got.State != jobs.StateQueued {
		t.Fatalf("job during the refresh = %s %q, want it waiting", got.State, got.Error)
	}
	e.endWith(t, "")
	if got := e.waitJob(t, j.ID, jobs.StateDone); got.Starts != 1 || got.Waiting != nil {
		t.Fatalf("the job started %d times and waits for %+v, want once and nothing", got.Starts, got.Waiting)
	}
	if st := e.state(t); st.Refresh != nil || e.specs(t) != 1 {
		t.Fatalf("after the refresh: %+v, %d runs; want the one that worked", st.Refresh, e.specs(t))
	}
}

// While a refresh runs, Play and Open say why they can't, and jobs wait in
// the queue: they start once it is over, and it is never cut short for them.
func TestRefreshHoldsTheClient(t *testing.T) {
	t.Setenv("ECHO_CLIENT_RUN_SLEEP", "0")
	e := newRefreshEnv(t, wineClientRefreshManifest, map[string]string{"ECHO_CLIENT_RUN": "1"})
	e.endWith(t, "wait")
	e.list(t) // by itself
	e.refreshing(t)
	for _, game := range []types.Game{wineGame(), wineGameDirect()} {
		if _, err := e.a.LaunchGame(game); apperr.CodeOf(err) != "client.readingLibrary" || apperr.ParamsOf(err)["client"] != "Echo" {
			t.Fatalf("LaunchGame during a refresh: %v, want client.readingLibrary", err)
		}
	}
	if _, err := e.a.OpenClient("echo"); apperr.CodeOf(err) != "client.readingLibrary" {
		t.Fatalf("OpenClient during a refresh: %v, want client.readingLibrary", err)
	}
	repair, err := e.a.SetupClient("echo", true)
	if err != nil {
		t.Fatalf("SetupClient: %v", err)
	}
	install, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	time.Sleep(400 * time.Millisecond)
	for _, id := range []string{repair.ID, install.ID} {
		if j := jobNow(e.fixturesEnv, id); j.State != jobs.StateQueued {
			t.Fatalf("%s job during a refresh = %s %q, want it waiting", j.Kind, j.State, j.Error)
		}
	}
	if !e.state(t).Refreshing {
		t.Fatal("what waited ended the refresh")
	}
	e.endWith(t, "")
	for _, id := range []string{repair.ID, install.ID} {
		if j := e.waitJob(t, id, jobs.StateDone); j.Starts != 1 {
			t.Fatalf("%s job started %d times, want once", j.Kind, j.Starts)
		}
	}
	if st := e.state(t); st.Refresh != nil || e.specs(t) != 1 {
		t.Fatalf("after the refresh: %+v, %d runs; want the one that worked", st.Refresh, e.specs(t))
	}
}

// The core refuses Play during a refresh before it asks the plugin, which may
// refuse in its own words (Ubisoft Connect does), flagged game or not (#195).
func TestRefreshRefusesPlayBeforeThePlugin(t *testing.T) {
	e := newRefreshEnv(t, wineClientRefreshManifest, map[string]string{"ECHO_UNAVAILABLE": "game.launchSpec"})
	e.endWith(t, "wait")
	e.list(t) // by itself
	e.refreshing(t)
	for _, game := range []types.Game{wineGame(), wineGameDirect()} {
		if _, err := e.a.LaunchGame(game); apperr.CodeOf(err) != "client.readingLibrary" {
			t.Errorf("LaunchGame during a refresh: %v, want client.readingLibrary", err)
		}
	}
	e.endWith(t, "")
}

// A refresh that gives way to a launch, an Open or a job is never what
// refuses them: they find no hold of it.
func TestRefreshGivesWay(t *testing.T) {
	t.Setenv("ECHO_CLIENT_RUN_SLEEP", "0")
	e := newRefreshEnv(t, wineClientRefreshManifest, map[string]string{"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_DONE_MS": "100"})
	e.readAgo(t, time.Hour)

	// A launch, or an Open, notes itself and then looks at the holds. The
	// lock keeps the refresh at its look for that note.
	e.a.wineMu.Lock()
	launch := &wineNote{"echo"}
	e.a.wineNotes = map[*wineNote]bool{launch: true}
	refreshed, held := make(chan error, 1), make(chan error, 1)
	go func() { refreshed <- e.a.startRefresh("echo") }()
	time.Sleep(200 * time.Millisecond)
	go func() { held <- e.a.launchHeldByClient(wineGame()) }()
	time.Sleep(100 * time.Millisecond)
	e.a.wineMu.Unlock()
	if err := <-held; err != nil {
		t.Fatalf("the launch is refused (%v) by a refresh that then gives way (%v)", err, <-refreshed)
	}
	if err := <-refreshed; apperr.CodeOf(err) != "client.gameRunning" {
		t.Fatalf("refresh beside a launch: %v, want client.gameRunning", err)
	}
	e.a.wineMu.Lock()
	delete(e.a.wineNotes, launch)
	e.a.wineMu.Unlock()

	// A job on its way to its client command, with refreshes asked for all along.
	for range 5 {
		j, err := e.a.InstallGame(tinyInstallGame())
		if err != nil {
			t.Fatalf("InstallGame: %v", err)
		}
		over := make(chan struct{})
		go func() {
			defer close(over)
			for {
				switch jobNow(e.fixturesEnv, j.ID).State {
				case jobs.StateQueued:
				case jobs.StateRunning:
					_ = e.a.startRefresh("echo")
				default:
					return
				}
			}
		}()
		<-over
		e.waitJob(t, j.ID, jobs.StateDone)
		for e.a.clientRunHolding("echo") { // a refresh that came right after the job
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// A refresh that starts by itself between a launch's checks and its client's
// start is seen all the same: the launch starts nothing.
func TestLaunchSeesARefreshThatJustStarted(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	hold, err := e.a.clientRunBegin("refresh-echo-x", "echo", kindRefresh, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer e.a.clientRunEnd("refresh-echo-x", hold)
	cmd := exec.Command("sleep", "30")
	_, err = e.a.startClient(wineGame(), cmd, &stores.ClientLaunch{Client: "Echo", Wine: &stores.WineClientLaunch{}, Find: func() int { return 0 }})
	if apperr.CodeOf(err) != "client.readingLibrary" || cmd.Process != nil || e.a.wineClientRunning("echo") {
		t.Fatalf("startClient beside a refresh: %v (process %v), want client.readingLibrary and nothing started", err, cmd.Process)
	}
}

// Offline, or while a game of another store runs, the core leaves an old
// library alone; the user's own refresh still goes.
func TestRefreshByItselfWaits(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	if _, err := e.a.sessions.StartDirect("other.game", exec.Command("sleep", "30"), "sleep 30", nil); err != nil {
		t.Fatal(err)
	}
	e.list(t)
	e.quiet(t, 0, "during another store's game")
	if err := e.a.sessions.Stop("other.game", true); err != nil {
		t.Fatal(err)
	}
	waitSessionState(t, e.fixturesEnv, "other.game", "stopped")

	e.a.net = netstate.New()
	e.a.net.ObserveError(&net.OpError{Op: "dial", Err: errors.New("no route to host")}, "127.0.0.1:9")
	if e.a.net.Online() {
		t.Fatal("the test isn't offline")
	}
	e.list(t)
	e.quiet(t, 0, "offline")
	if err := e.a.RefreshClientLibrary("echo"); err != nil {
		t.Fatalf("RefreshClientLibrary offline: %v", err)
	}
	e.ran(t, 1)
}

// The run is the isolated client path of a job: refused without isolation,
// never on the host's network, and its bridge states carry the run's jobId.
func TestRefreshIsIsolated(t *testing.T) {
	t.Parallel()
	var checks atomic.Int32
	e := newRefreshEnv(t, wineClientRefreshManifest, map[string]string{"ECHO_ISOLATION": echoIsolation})
	e.a.isolationCheck = func() error { checks.Add(1); return errors.New("no namespaces here") }
	e.endWith(t, "silent")
	e.list(t)
	e.ran(t, 1)
	if w := warningOf(e.list(t), "echo"); checks.Load() != 1 || w == nil || w.Notice == nil || w.Notice.Code != "client.runFailed" {
		t.Fatalf("%d isolation checks, warning = %+v; want the refused start", checks.Load(), w)
	}

	e.a.isolationCheck = func() error { return nil }
	runs := directRuns(t, e.fixturesEnv, "")
	e.endWith(t, "")
	if err := e.a.RefreshClientLibrary("echo"); err != nil {
		t.Fatalf("RefreshClientLibrary: %v", err)
	}
	<-runs
	_, states := waitBridge(t, e.fixturesEnv, 0, 1)
	if len(states) == 0 || states[0].State != "started" || !strings.HasPrefix(states[0].JobID, "refresh-echo-") {
		t.Fatalf("bridge states = %+v, want started with the run's jobId", states)
	}
	e.ran(t, 2)
}

// A plugin that dies, or is turned off, takes its refresh with it.
func TestRefreshWhosePluginGoes(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, map[string]string{"ECHO_ISOLATION": echoIsolation})
	e.a.isolationCheck = func() error { return nil }
	runs := directRuns(t, e.fixturesEnv, "")
	e.endWith(t, "hold")
	e.list(t)
	run := <-runs
	e.refreshing(t)
	_ = e.a.plugins.Call(context.Background(), "echo", "crash", nil, nil)
	if !gone(run.Process.Pid) {
		t.Fatal("the dead plugin's refresh is still running")
	}
	for deadline := time.Now().Add(10 * time.Second); e.state(t).Refreshing; {
		if time.Now().After(deadline) {
			t.Fatal("the refresh never ended")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := e.state(t); st.Refresh == nil || st.Refresh.Code != "client.runPluginStopped" || st.Refresh.Params["actionFr"] != "l'actualisation" {
		t.Fatalf("client state = %+v, want the stopped plugin named", st.Refresh)
	}

	if err := e.a.RefreshClientLibrary("echo"); err != nil {
		t.Fatalf("RefreshClientLibrary: %v", err)
	}
	run = <-runs
	if err := e.a.SetPluginEnabled("echo", false); err != nil {
		t.Fatal(err)
	}
	if !gone(run.Process.Pid) {
		t.Fatal("the disabled plugin's refresh is still running")
	}
	if n := e.a.refreshNotice("echo", e.a.refreshes.of("echo")); n != nil {
		t.Fatalf("a refresh stopped with its plugin left %+v", n)
	}
}

// A plugin below 1.27, or one that doesn't declare the feature, is never
// asked for a refresh run.
func TestRefreshNeedsTheProtocol(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientIsolationManifest, nil)
	e.list(t)
	e.quiet(t, 0, "a 1.26 plugin")
	if err := e.a.RefreshClientLibrary("echo"); err == nil || e.state(t).CanRefresh {
		t.Fatalf("a 1.26 plugin's library refreshed (%v)", err)
	}
	e = newRefreshEnv(t, wineClientRefreshManifest, map[string]string{"ECHO_FEATURES": `{"install":{"x":true}}`})
	e.list(t)
	e.quiet(t, 0, "a plugin without the feature")
}

// A client that isn't set up can't be refreshed, and that is no failure: the
// first listing after its setup starts the refresh.
func TestRefreshBeforeTheSetup(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "library")
	e := refreshEnv{fixturesEnv: fixturesAppWith(t, map[string]string{"ECHO_REFRESH_FILE": file}, wineClientRefreshManifest, true), file: file, host: &diskHost{}}
	e.a.host = e.host
	if err := e.a.RefreshClientLibrary("echo"); !plugins.IsUnavailable(err) {
		t.Fatalf("refresh before the setup: %v, want -32002", err)
	}
	if w := warningOf(e.list(t), "echo"); w == nil || w.Notice != nil {
		t.Fatalf("warning = %+v, want the plugin's own", w)
	}
	e.ran(t, 2) // the listing's own try is refused too: nothing holds the client
	setupEchoClient(t, e.fixturesEnv)
	e.list(t)
	deadline := time.Now().Add(20 * time.Second)
	for len(e.read(t).Games) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the library never came after the setup")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Closing the client the user opened lists the library again: they may have
// signed in, and the refresh that was refused meanwhile can go.
func TestClosedClientListsAgain(t *testing.T) {
	t.Parallel()
	e := newRefreshEnv(t, wineClientRefreshManifest, nil)
	if _, err := e.a.OpenClient("echo"); err != nil {
		t.Fatalf("OpenClient: %v", err)
	}
	e.list(t)
	e.quiet(t, 0, "beside the open client")
	e.a.stopOpenClient("echo")
	pollClientRunning(t, e.fixturesEnv, false)
	e.read(t) // what the UI does on the "client" event
	e.ran(t, 1)
	if lib := e.read(t); len(lib.Games) == 0 {
		t.Fatalf("library = %+v, want the games", lib.Warnings)
	}
}

// A plugin that stopped offering the refresh (it was replaced by an older
// one) is refused in the UI's language.
func TestRefreshOfAPluginWithoutIt(t *testing.T) {
	e := newRefreshEnv(t, wineClientIsolationManifest, nil)
	err := e.a.RefreshClientLibrary("echo")
	if apperr.CodeOf(err) != "client.noRefresh" || apperr.ParamsOf(err)["client"] != "Echo" {
		t.Fatalf("refresh = %v (%v), want client.noRefresh for Echo", err, apperr.ParamsOf(err))
	}
}
