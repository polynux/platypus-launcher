package jobs

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"platypus/internal/plugins"
	"platypus/internal/settings"
	"platypus/internal/types"
)

func TestWindowOpen(t *testing.T) {
	at := func(hh, mm int) int { return hh*60 + mm }
	cases := []struct {
		start, end, minute int
		want               bool
	}{
		// Same day, inclusive start, exclusive end.
		{at(3, 0), at(6, 0), at(2, 59), false},
		{at(3, 0), at(6, 0), at(3, 0), true},
		{at(3, 0), at(6, 0), at(5, 59), true},
		{at(3, 0), at(6, 0), at(6, 0), false},
		// Overnight.
		{at(22, 0), at(6, 0), at(21, 59), false},
		{at(22, 0), at(6, 0), at(22, 0), true},
		{at(22, 0), at(6, 0), at(0, 0), true},
		{at(22, 0), at(6, 0), at(5, 59), true},
		{at(22, 0), at(6, 0), at(6, 0), false},
		{at(22, 0), at(6, 0), at(12, 0), false},
		// Equal times are all day.
		{at(3, 0), at(3, 0), at(0, 0), true},
		{at(3, 0), at(3, 0), at(15, 0), true},
	}
	for _, c := range cases {
		if got := WindowOpen(c.start, c.end, c.minute); got != c.want {
			t.Errorf("WindowOpen(%d, %d, %d) = %v, want %v", c.start, c.end, c.minute, got, c.want)
		}
	}
}

func TestNextWindowOpen(t *testing.T) {
	loc := time.Local
	at := func(hh, mm int) time.Time { return time.Date(2026, 11, 17, hh, mm, 0, 0, loc) }
	// Closed before today's start: it opens today.
	if got, want := NextWindowOpen(3*60, 6*60, at(1, 0)), at(3, 0); !got.Equal(want) {
		t.Errorf("before window: %v, want %v", got, want)
	}
	// Closed after today's end: tomorrow.
	if got, want := NextWindowOpen(3*60, 6*60, at(10, 0)), at(3, 0).AddDate(0, 0, 1); !got.Equal(want) {
		t.Errorf("after window: %v, want %v", got, want)
	}
	// Overnight, closed in the morning: it opens tonight.
	if got, want := NextWindowOpen(22*60, 6*60, at(10, 0)), at(22, 0); !got.Equal(want) {
		t.Errorf("overnight closed: %v, want %v", got, want)
	}
}

// An auto update queued outside the window waits; an install behind it starts.
func TestUpdateWaitsForWindow(t *testing.T) {
	b := &fakeBackend{size: plugins.InstallSize{DownloadBytes: 100, DiskBytes: 200}}
	q, _ := newQueue(t, b)
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.Local) // outside 03:00–06:00
	q.SetClock(func() time.Time { return now })
	q.SetUpdateWindow(settings.UpdateWindow{Enabled: true, Start: "03:00", End: "06:00"})
	dir := filepath.Join(t.TempDir(), "Games", "echo")
	up, err := q.AddAuto("echo", "p.echo.tiny", "tiny", "Tiny", dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := q.Add(KindInstall, "echo", "p.echo.other", "other", "Other", dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := waitState(t, q, inst.ID, StateRunning); got.Kind != KindInstall {
		t.Fatalf("started job = %+v", got)
	}
	// The update stayed queued while the install ran.
	for _, j := range q.List() {
		if j.ID == up.ID && j.State != StateQueued {
			t.Fatalf("update state = %s, want queued", j.State)
		}
	}
	q.Notify("echo", "job.done", plugins.JobUpdate{JobID: inst.ID})
	waitState(t, q, inst.ID, StateDone)
	// Inside the window it starts.
	q.SetClock(func() time.Time { return time.Date(2026, 11, 17, 4, 0, 0, 0, time.Local) })
	q.SetUpdateWindow(settings.UpdateWindow{Enabled: true, Start: "03:00", End: "06:00"})
	if got := waitState(t, q, up.ID, StateRunning); got.Kind != KindUpdate {
		t.Fatalf("window job = %+v", got)
	}
}

// With the window off, an auto update starts right away.
func TestUpdateStartsWithWindowOff(t *testing.T) {
	b := &fakeBackend{size: plugins.InstallSize{DownloadBytes: 100, DiskBytes: 200}}
	q, _ := newQueue(t, b)
	dir := filepath.Join(t.TempDir(), "Games", "echo")
	up, err := q.AddAuto("echo", "p.echo.tiny", "tiny", "Tiny", dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, q, up.ID, StateRunning)
}

// An update the user started is never held, window or not (issue #207: the
// window is for automatic updates only).
func TestManualUpdateIgnoresWindow(t *testing.T) {
	b := &fakeBackend{size: plugins.InstallSize{DownloadBytes: 100, DiskBytes: 200}}
	q, _ := newQueue(t, b)
	q.SetClock(func() time.Time { return time.Date(2026, 11, 17, 10, 0, 0, 0, time.Local) })
	q.SetUpdateWindow(settings.UpdateWindow{Enabled: true, Start: "03:00", End: "06:00"})
	dir := filepath.Join(t.TempDir(), "Games", "echo")
	up, err := q.Add(KindUpdate, "echo", "p.echo.tiny", "tiny", "Tiny", dir)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, q, up.ID, StateRunning)
}

// The wake timer re-arms after it fires: a single long AfterFunc would miss
// the window after a suspend or a clock change (review finding).
func TestWindowWakeRearms(t *testing.T) {
	old := windowCheck
	windowCheck = 15 * time.Millisecond
	t.Cleanup(func() { windowCheck = old }) // after the queue has stopped
	b := &fakeBackend{size: plugins.InstallSize{DownloadBytes: 100, DiskBytes: 200}}
	q, _ := newQueue(t, b)
	// A one-minute window half an hour from now: the real clock is always
	// outside it.
	startAt := time.Now().Add(30 * time.Minute)
	q.SetUpdateWindow(settings.UpdateWindow{Enabled: true,
		Start: startAt.Format("15:04"), End: startAt.Add(time.Minute).Format("15:04")})
	dir := filepath.Join(t.TempDir(), "Games", "echo")
	_, err := q.AddAuto("echo", "p.echo.tiny", "tiny", "Tiny", dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var first time.Time
	for time.Now().Before(deadline) {
		q.mu.Lock()
		first = q.windowAt
		q.mu.Unlock()
		if !first.IsZero() {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if first.IsZero() {
		t.Fatal("no wake armed for the waiting job")
	}
	time.Sleep(60 * time.Millisecond) // several capped periods
	q.mu.Lock()
	second, timer := q.windowAt, q.windowTimer
	q.mu.Unlock()
	if timer == nil {
		t.Fatal("the wake timer is gone after firing")
	}
	if !second.After(first) {
		t.Fatalf("wake not re-armed: %v then %v", first, second)
	}
}

// An automatic update queued before a session starts waits while the game
// runs and starts when the session ends; a job the user asked for still runs
// (issue #209).
func TestAutoUpdateWaitsForRunningGame(t *testing.T) {
	b := &fakeBackend{size: plugins.InstallSize{DownloadBytes: 100, DiskBytes: 200}}
	q, _ := newQueue(t, b)
	dir := filepath.Join(t.TempDir(), "Games", "echo")
	var running atomic.Bool
	running.Store(true)
	q.SetWaits(func(j types.Job) (bool, *types.Notice) {
		return j.Auto && j.GameID == "p.echo.tiny" && running.Load(), nil
	})
	up, err := q.AddAuto("echo", "p.echo.tiny", "tiny", "Tiny", dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// The waiting auto update doesn't block the user's own update.
	manual, err := q.Add(KindUpdate, "echo", "p.echo.other", "other", "Other", dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := waitState(t, q, manual.ID, StateRunning); got.ID != manual.ID {
		t.Fatalf("started job = %+v, want the manual update", got)
	}
	if got := q.List(); len(got) != 2 {
		t.Fatalf("jobs = %+v", got)
	}
	for _, j := range q.List() {
		if j.ID == up.ID && j.State != StateQueued {
			t.Fatalf("auto update state = %s, want queued while the game runs", j.State)
		}
	}
	q.Notify("echo", "job.done", plugins.JobUpdate{JobID: manual.ID})
	waitState(t, q, manual.ID, StateDone)

	running.Store(false)
	q.Wake()
	if got := waitState(t, q, up.ID, StateRunning); got.Kind != KindUpdate {
		t.Fatalf("window job = %+v", got)
	}
}

// The list says what a queued job waits for as soon as a claim makes it wait,
// and stops saying so at Wake, with no scheduling pass in between: another
// source's job may be running, or the library scan the claim came from.
func TestWaitingReasonIsSentWithTheClaim(t *testing.T) {
	sent := make(chan []types.Job, 100)
	path := filepath.Join(t.TempDir(), "jobs.json")
	q, err := Open(path, &fakeBackend{}, func(l []types.Job) { sent <- l }) // never run: nothing else sends
	if err != nil {
		t.Fatal(err)
	}
	var taken atomic.Bool
	reason := types.Notice{Code: "client.refreshing", Message: "Reading Echo's library"}
	q.SetWaits(func(j types.Job) (bool, *types.Notice) {
		if j.Source != "echo" || !taken.Load() {
			return false, nil
		}
		return true, &reason
	})
	for _, source := range []string{"echo", "gog"} {
		if _, err := q.Add(KindInstall, source, "p."+source+".1", "1", "Game", t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	// until reads the lists sent until the job of echo waits for want.
	until := func(what string, want *types.Notice) {
		t.Helper()
		for {
			select {
			case l := <-sent:
				if len(l) != 2 || l[0].Waiting != want {
					continue
				}
				if l[1].Waiting != nil {
					t.Fatalf("%s: the other source's job waits for %+v", what, l[1].Waiting)
				}
				return
			case <-time.After(5 * time.Second):
				t.Fatalf("%s: no list sent with the reason %v", what, want)
			}
		}
	}
	until("queued", nil)
	q.WhileIdle("echo", func() { taken.Store(true) })
	until("claimed", &reason)
	if got := q.List()[0].Waiting; got != &reason {
		t.Fatalf("List says the job waits for %+v", got)
	}
	taken.Store(false)
	q.Wake()
	until("over", nil)
	if raw, err := os.ReadFile(path); err != nil || strings.Contains(string(raw), "waiting") {
		t.Fatalf("saved queue = %s (%v), want no reason in it", raw, err)
	}
}

// A claim on a source and a running job of it never cross: the claim finds the
// job running, or the job waits for what was claimed, while other sources'
// jobs run. A job that is only queued doesn't stop a claim: it waits too.
func TestWhileIdle(t *testing.T) {
	q, _ := newQueue(t, &fakeBackend{})
	dir := filepath.Join(t.TempDir(), "Games")
	var taken atomic.Bool
	q.SetWaits(func(j types.Job) (bool, *types.Notice) { return j.Source == "echo" && taken.Load(), nil })
	added := make(chan types.Job)
	if !q.WhileIdle("echo", func() {
		go func() {
			j, _ := q.Add(KindInstall, "echo", "p.echo.tiny", "tiny", "Tiny", dir)
			added <- j
		}()
		time.Sleep(50 * time.Millisecond) // long enough to queue and start it, if it could
		taken.Store(true)
	}) {
		t.Fatal("an idle source couldn't be claimed")
	}
	j := <-added
	other, err := q.Add(KindInstall, "gog", "p.gog.1", "1", "Other", dir)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, q, other.ID, StateRunning)
	q.Notify("gog", "job.done", plugins.JobUpdate{JobID: other.ID})
	waitState(t, q, other.ID, StateDone)
	if got := q.List()[0]; got.ID != j.ID || got.State != StateQueued {
		t.Fatalf("job of the claimed source = %+v, want it waiting", got)
	}
	if !q.WhileIdle("echo", func() {}) {
		t.Fatal("a queued job stopped the claim")
	}
	taken.Store(false)
	q.Wake()
	waitState(t, q, j.ID, StateRunning)
	if q.WhileIdle("echo", func() { t.Error("a source with a running job was claimed") }) {
		t.Fatal("claimed beside a running job")
	}
}
