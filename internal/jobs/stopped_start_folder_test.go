package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/types"
)

// startHolder holds game a's Start until it is canceled, or fails it at once.
type startHolder struct {
	fakeBackend
	in   chan struct{}
	fail bool
}

func (b *startHolder) Start(ctx context.Context, j types.Job) error {
	if j.GameID != "p.echo.a" {
		return nil
	}
	if b.fail {
		return errors.New("boom")
	}
	b.in <- struct{}{}
	<-ctx.Done()
	return ctx.Err()
}

// A job stopped while it starts, then resumed, still leaves no empty folder
// when it fails: canceled or paused, the queue remembers the folder it made.
func TestAStoppedStartResumedThenFailedLeavesNoFolder(t *testing.T) {
	for name, stop := range map[string]func(*Queue, context.Context, string) error{"cancel": (*Queue).Cancel, "pause": (*Queue).Pause} {
		t.Run(name, func(t *testing.T) {
			b := &startHolder{in: make(chan struct{})}
			q, _ := newQueue(t, b)
			dir := filepath.Join(t.TempDir(), "Games", "A")
			j, err := q.Add(KindInstall, "echo", "p.echo.a", "a", "A", dir)
			if err != nil {
				t.Fatal(err)
			}
			<-b.in
			if err := stop(q, context.Background(), j.ID); err != nil {
				t.Fatal(err)
			}
			// The next job starting means the stopped start has fully ended.
			n, err := q.Add(KindUninstall, "echo", "p.echo.n", "n", "N", dir)
			if err != nil {
				t.Fatal(err)
			}
			waitState(t, q, n.ID, StateRunning)
			q.finish(n.ID, StateDone, "")
			b.fail = true
			if err := q.Resume(j.ID); err != nil {
				t.Fatal(err)
			}
			waitState(t, q, j.ID, StateFailed)
			// The folder goes just after the job reads as failed.
			deadline := time.Now().Add(2 * time.Second)
			for _, err := os.Stat(dir); !os.IsNotExist(err); _, err = os.Stat(dir) {
				if time.Now().After(deadline) {
					t.Fatalf("the empty install folder is still there (stat err %v)", err)
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
}

// A restore that finishes after its plugin was stopped reads as done, with no
// code left from the failure.
func TestAFinishedPlacementKeepsNoFailureCode(t *testing.T) {
	q, _ := newQueue(t, &fakeBackend{})
	j, err := q.AddRestore("echo", "p.echo.r", "r", "R", t.TempDir(), "b1")
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, q, j.ID, StateRunning)
	q.FailSource("echo", apperr.New("jobs.pluginStopped", "stopped", nil))
	q.FinishPlaced(j.ID)
	for _, g := range q.List() {
		if g.ID == j.ID && (g.State != StateDone || g.ErrorCode != "" || g.ErrorParams != nil) {
			t.Fatalf("state %s, code %q, params %v; want done with no code", g.State, g.ErrorCode, g.ErrorParams)
		}
	}
}
