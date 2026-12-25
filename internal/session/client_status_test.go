package session

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"platypus/internal/types"
)

func TestWatchClientBusyThenIdleFailsAfterGrace(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	var polls atomic.Int32
	status := func(time.Time) (*types.ClientStatus, error) {
		if polls.Add(1) == 1 {
			return &types.ClientStatus{State: "downloading"}, nil
		}
		return &types.ClientStatus{State: "idle"}, nil
	}
	if !tr.WatchClient("idle-game", "Steam", func() int { return 0 }, time.Second, WithClientStatus(status)) {
		t.Fatal("WatchClient refused launch")
	}
	ev := rec.waitState(t, "failed", 35*time.Second)
	if !strings.Contains(ev.Message, "finished its work but didn't start the game") {
		t.Fatalf("failure message = %q", ev.Message)
	}
	wantCode(t, ev, "session.clientFinished", "Steam")
}

func TestWatchClientCompletedHandoffWaitsForDelayedProcess(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	var pid atomic.Int32
	time.AfterFunc(20*time.Second, func() { pid.Store(322170) })
	status := func(time.Time) (*types.ClientStatus, error) {
		return &types.ClientStatus{State: "launching"}, nil // Steam's Completed handoff.
	}
	if !tr.WatchClient("delayed-game", "Steam", func() int { return int(pid.Load()) }, 30*time.Second, WithClientStatus(status)) {
		t.Fatal("WatchClient refused launch")
	}
	ev := rec.waitState(t, "running", 25*time.Second)
	if ev.PID != 322170 {
		t.Fatalf("running PID = %d, want delayed game process", ev.PID)
	}
	pid.Store(0)
	rec.waitState(t, "stopped", 5*time.Second)
}

func TestWatchClientWithoutStatusUsesOriginalTimeoutFailure(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	if !tr.WatchClient("no-status-game", "Steam", func() int { return 0 }, 100*time.Millisecond) {
		t.Fatal("WatchClient refused launch")
	}
	ev := rec.waitState(t, "failed", 5*time.Second)
	if !strings.Contains(ev.Message, "never started the game. Check the Steam window") {
		t.Fatalf("failure message = %q", ev.Message)
	}
	wantCode(t, ev, "session.clientNeverStarted", "Steam")
}

func TestClientStatusChangedRequiresStateOrPercentagePoint(t *testing.T) {
	previousProgress := .40
	previous := &types.ClientStatus{State: "downloading", Progress: &previousProgress}
	progress := .405
	if clientStatusChanged(previous, &types.ClientStatus{State: "downloading", Progress: &progress}) {
		t.Fatal("sub-percentage change should not emit")
	}
	progress = .41
	if !clientStatusChanged(previous, &types.ClientStatus{State: "downloading", Progress: &progress}) {
		t.Fatal("one percentage point change should emit")
	}
}

func TestWatchClientSigninExtendsDeadline(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.pollEvery = 50 * time.Millisecond
	var pid atomic.Int32
	status := func(time.Time) (*types.ClientStatus, error) {
		return &types.ClientStatus{State: "signin"}, nil
	}
	if !tr.WatchClient("signin-game", "Ubisoft Connect", func() int { return int(pid.Load()) }, 300*time.Millisecond, WithClientStatus(status)) {
		t.Fatal("WatchClient refused launch")
	}
	// Past the start timeout with no game: still waiting, not failed.
	time.Sleep(600 * time.Millisecond)
	select {
	case e := <-rec.ch:
		if e.State == "failed" {
			t.Fatalf("signin launch failed while the client waits: %q", e.Message)
		}
	default:
	}
	pid.Store(322171)
	ev := rec.waitState(t, "running", 5*time.Second)
	if ev.PID != 322171 {
		t.Fatalf("running PID = %d, want the delayed game process", ev.PID)
	}
	pid.Store(0)
	rec.waitState(t, "stopped", 5*time.Second)
}

func TestWatchClientSigninCeilingFailsLaunch(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.pollEvery = 50 * time.Millisecond
	tr.signinCeiling = 600 * time.Millisecond
	status := func(time.Time) (*types.ClientStatus, error) {
		return &types.ClientStatus{State: "signin"}, nil
	}
	if !tr.WatchClient("signin-ceiling-game", "Ubisoft Connect", func() int { return 0 }, 200*time.Millisecond, WithClientStatus(status)) {
		t.Fatal("WatchClient refused launch")
	}
	ev := rec.waitState(t, "failed", 5*time.Second)
	if !strings.Contains(ev.Message, "never started the game") {
		t.Fatalf("failure message = %q, want the start-timeout failure", ev.Message)
	}
}

// Issue #149 review: a window opened while a store client works reads the
// launch-status snapshot, and that snapshot hides the client's status when the
// user switched the notices off — the polling keeps going, its events don't.
func TestSnapshotHidesClientStatusWhenNoticesOff(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	var polls atomic.Int32
	status := func(time.Time) (*types.ClientStatus, error) {
		polls.Add(1)
		return &types.ClientStatus{State: "idle"}, nil
	}
	if !tr.WatchClient("quiet-game", "Steam", func() int { return 0 }, 5*time.Second,
		WithClientStatus(status), WithClientNotices(false)) {
		t.Fatal("WatchClient refused launch")
	}
	// Polls are 2 s apart: the second one proves the first was stored.
	deadline := time.Now().Add(10 * time.Second)
	for polls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	tr.mu.Lock()
	held := tr.active["quiet-game"] != nil && tr.active["quiet-game"].clientStatus != nil
	tr.mu.Unlock()
	if !held {
		t.Fatal("the status was never polled: the snapshot would hide nothing")
	}
	for _, e := range tr.Snapshot() {
		if e.GameID == "quiet-game" && e.ClientStatus != nil {
			t.Fatalf("snapshot leaked the client status with notices off: %+v", e.ClientStatus)
		}
	}
}

// The same snapshot keeps the status when the notices are on, and the events
// carry it either way (see the poll above): turning the switch off only stops
// what the window shows, never the launch.
func TestSnapshotKeepsClientStatusWhenNoticesOn(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	status := func(time.Time) (*types.ClientStatus, error) {
		return &types.ClientStatus{State: "idle"}, nil
	}
	if !tr.WatchClient("chatty-game", "Steam", func() int { return 0 }, 5*time.Second, WithClientStatus(status)) {
		t.Fatal("WatchClient refused launch")
	}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case e := <-rec.ch:
			if e.State == "starting" && e.ClientStatus != nil {
				found := false
				for _, s := range tr.Snapshot() {
					if s.GameID == "chatty-game" && s.ClientStatus != nil {
						found = true
					}
				}
				if !found {
					t.Fatal("the snapshot dropped the client status with notices on")
				}
				return
			}
		case <-deadline:
			t.Fatal("no event carried the client status")
		}
	}
}

// A note reaches the UI as one "running" event after the start's, whenever it
// was left: just before the game was found, or while it runs. It stays for
// late subscribers.
func TestNoteReachesTheRunningGame(t *testing.T) {
	for _, early := range []bool{true, false} {
		rec := newRecorder()
		tr := NewTracker(rec.emit)
		tr.pollEvery = 10 * time.Millisecond
		var pid atomic.Int32
		if !tr.WatchClient("noted", "Echo", func() int { return int(pid.Load()) }, time.Minute) {
			t.Fatal("WatchClient refused launch")
		}
		if early {
			tr.Note("noted", types.Notice{Message: "press Stop", Code: "session.unfollowed"})
		}
		pid.Store(322170)
		if ev := rec.waitState(t, "running", 5*time.Second); ev.Message != "" {
			t.Fatalf("early %v: the start says %q", early, ev.Message)
		}
		if !early {
			tr.Note("noted", types.Notice{Message: "press Stop", Code: "session.unfollowed"})
		}
		if ev := rec.waitState(t, "running", 5*time.Second); ev.Message != "press Stop" || ev.Code != "session.unfollowed" || ev.PID != 322170 {
			t.Fatalf("early %v: running = %+v, want the note", early, ev)
		}
		if live := tr.Snapshot(); len(live) != 1 || live[0].Message != "press Stop" {
			t.Fatalf("early %v: sessions = %+v, want the note kept", early, live)
		}
		pid.Store(0)
		for stopped := false; !stopped; {
			select {
			case ev := <-rec.ch:
				if ev.State == "running" {
					t.Fatalf("early %v: the note was told twice", early)
				}
				stopped = ev.State == "stopped"
			case <-time.After(10 * time.Second):
				t.Fatal("the game never stopped")
			}
		}
	}
}

// wantCode checks the code and client the UI translates an event with.
func wantCode(t *testing.T, ev types.SessionEvent, code, client string) {
	t.Helper()
	if ev.Code != code || ev.Params["client"] != client {
		t.Errorf("%s event = %q %q %v, want code %s for %s", ev.State, ev.Message, ev.Code, ev.Params, code, client)
	}
}

// What the client does before the game is coded state by state, and so is
// a client run that ends first. A state this core doesn't know, or a pause,
// only says the game is awaited.
func TestStartingEventsAreCoded(t *testing.T) {
	rec := newRecorder()
	tr := NewTracker(rec.emit)
	tr.pollEvery = 5 * time.Millisecond
	states := []struct{ state, code string }{
		{"updating", "session.clientUpdating"}, {"shaders", "session.clientShaders"},
		{"downloading", "session.clientDownloading"}, {"validating", "session.clientValidating"},
		{"launching", "session.clientLaunching"}, {"signin", "session.clientSignin"},
		{"novel", "session.clientWaiting"}, {"idle", "session.clientWaiting"},
	}
	var at atomic.Int32
	status := func(time.Time) (*types.ClientStatus, error) {
		return &types.ClientStatus{State: states[at.Load()].state}, nil
	}
	gone := make(chan struct{})
	if !tr.WatchClient("coded", "Ubisoft Connect", func() int { return 0 }, time.Hour,
		WithClientStatus(status), WithClientRun(gone, func(bool) {}, func() {})) {
		t.Fatal("WatchClient refused")
	}
	wantCode(t, rec.waitState(t, "starting", 5*time.Second), "session.clientWaiting", "Ubisoft Connect")
	for i, s := range states {
		at.Store(int32(i))
		ev := rec.waitState(t, "starting", 5*time.Second)
		if ev.ClientStatus == nil || ev.ClientStatus.State != s.state {
			t.Fatalf("status = %+v, want %s", ev.ClientStatus, s.state)
		}
		wantCode(t, ev, s.code, "Ubisoft Connect")
	}
	close(gone)
	wantCode(t, rec.waitState(t, "failed", 5*time.Second), "session.clientExited", "Ubisoft Connect")
}
