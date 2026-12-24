package jobs

import (
	"context"
	"slices"
	"testing"
	"time"

	"platypus/internal/plugins"
	"platypus/internal/types"
)

// gatedBackend blocks the size probe and Start of game p.echo.a until the
// test lets them go.
type gatedBackend struct {
	fakeBackend
	inSize, sizeGo   chan struct{}
	inStart, startGo chan struct{}
}

func (g *gatedBackend) Size(ctx context.Context, j types.Job) (plugins.InstallSize, error) {
	if g.inSize != nil && j.GameID == "p.echo.a" {
		g.inSize <- struct{}{}
		<-g.sizeGo
	}
	return g.fakeBackend.Size(ctx, j)
}

func (g *gatedBackend) Start(ctx context.Context, j types.Job) error {
	if g.inStart != nil && j.GameID == "p.echo.a" {
		g.inStart <- struct{}{}
		<-g.startGo
	}
	return g.fakeBackend.Start(ctx, j)
}

func (f *fakeBackend) cancels() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.canceled)
}

// waitIdle lets the queue finish the pass it is in: another job only starts
// once the first one's pass is over.
func waitIdle(t *testing.T, q *Queue, b *gatedBackend) {
	t.Helper()
	next, err := q.Add(KindInstall, "echo", "p.echo.next", "next", "Next", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		b.mu.Lock()
		started := slices.Contains(b.started, next.ID)
		b.mu.Unlock()
		if started {
			return
		}
	}
	t.Fatal("the next job never started")
}

// A job canceled or paused during its size check never starts.
func TestStoppedDuringTheSizeCheckNeverStarts(t *testing.T) {
	stops := map[string]func(*Queue, context.Context, string) error{
		StateCanceled: (*Queue).Cancel,
		StatePaused:   (*Queue).Pause,
	}
	for want, stop := range stops {
		b := &gatedBackend{inSize: make(chan struct{}), sizeGo: make(chan struct{})}
		q, _ := newQueue(t, b)
		j, err := q.Add(KindInstall, "echo", "p.echo.a", "a", "A", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		<-b.inSize
		if err := stop(q, context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		close(b.sizeGo)
		waitIdle(t, q, b)
		b.mu.Lock()
		for _, id := range b.started {
			if id == j.ID {
				t.Errorf("the %s job started anyway", want)
			}
		}
		b.mu.Unlock()
		if got := q.List()[0].State; got != want {
			t.Errorf("state = %s, want %s", got, want)
		}
	}
}

// Canceling and resuming during the size check starts the job once, on a
// fresh pass.
func TestResumedDuringTheSizeCheckStartsOnce(t *testing.T) {
	b := &gatedBackend{inSize: make(chan struct{}), sizeGo: make(chan struct{})}
	q, _ := newQueue(t, b)
	j, _ := q.Add(KindInstall, "echo", "p.echo.a", "a", "A", t.TempDir())
	<-b.inSize
	if err := q.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	if err := q.Resume(j.ID); err != nil {
		t.Fatal(err)
	}
	b.sizeGo <- struct{}{}
	<-b.inSize // the fresh pass checks the size again
	if n := b.starts(); n != 0 {
		t.Fatalf("the stale pass started the job (%d starts)", n)
	}
	b.sizeGo <- struct{}{}
	b.waitStarts(1, 5*time.Second)
}

// A cancel that lands while the plugin is being asked to start reaches the
// plugin before it knows the job, so it is sent again once it does. The
// start's context ends too, which stops what runs before the plugin's call.
func TestCanceledDuringStartIsCanceledAgain(t *testing.T) {
	b := &gatedBackend{inStart: make(chan struct{}), startGo: make(chan struct{})}
	q, _ := newQueue(t, b)
	j, _ := q.Add(KindUninstall, "echo", "p.echo.a", "a", "A", t.TempDir())
	<-b.inStart
	if err := q.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	if n := b.cancels(); n != 1 {
		t.Fatalf("cancels before the start returned = %d", n)
	}
	close(b.startGo)
	waitIdle(t, q, b)
	if n := b.cancels(); n != 2 {
		t.Fatalf("cancels after the start returned = %d, want 2", n)
	}
}
