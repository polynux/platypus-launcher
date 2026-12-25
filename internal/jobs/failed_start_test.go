package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/plugins"
	"platypus/internal/types"
)

// A failed install leaves no empty folder: the one the queue made for it
// goes, up to the first folder that was there before (#217). A folder
// something landed in stays, and so does one that was already there.
func TestFailedInstallDropsItsEmptyFolder(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(dir string) error
		made  bool // the install folder exists before the job
		stays bool
	}{
		{"nothing landed", nil, false, false},
		{"something landed", func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "part"), []byte("x"), 0o644)
		}, false, true},
		{"already there", nil, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			games := t.TempDir()
			dir := filepath.Join(games, "ubisoft", "game")
			if tc.made {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			b := &landingBackend{land: tc.start, err: errors.New("the client prefix is unknown")}
			q, _ := newQueue(t, b)
			ended := endedJobs(q)
			if _, err := q.Add(KindInstall, "p", "p.p.1", "1", "Game", dir); err != nil {
				t.Fatal(err)
			}
			waitEnded(t, ended)
			if _, err := os.Stat(dir); (err == nil) != tc.stays {
				t.Errorf("install folder there = %v, want %v", err == nil, tc.stays)
			}
			if _, err := os.Stat(filepath.Dir(dir)); (err == nil) != tc.stays {
				t.Errorf("its parent there = %v, want %v", err == nil, tc.stays)
			}
			if _, err := os.Stat(games); err != nil {
				t.Errorf("the games folder went too: %v", err)
			}
		})
	}
}

// A coded core error keeps its code and params on the job, so the UI can
// translate it; a retry drops them with the text.
func TestFailedJobKeepsTheErrorCode(t *testing.T) {
	b := &landingBackend{err: apperr.New("savebackup.noPaths", "Platypus knows no save paths for Game", map[string]string{"title": "Game"})}
	q, _ := newQueue(t, b)
	j, err := q.Add(KindUninstall, "p", "p.p.1", "1", "Game", "")
	if err != nil {
		t.Fatal(err)
	}
	got := waitState(t, q, j.ID, StateFailed)
	if got.Error == "" || got.ErrorCode != "savebackup.noPaths" || got.ErrorParams["title"] != "Game" {
		t.Fatalf("job = %q %q %v, want the coded error", got.Error, got.ErrorCode, got.ErrorParams)
	}
	b.setErr(nil)
	if err := q.Retry(j.ID); err != nil {
		t.Fatal(err)
	}
	if got := waitState(t, q, j.ID, StateRunning); got.ErrorCode != "" || got.ErrorParams != nil {
		t.Errorf("a retried job keeps %q %v", got.ErrorCode, got.ErrorParams)
	}
}

// An install whose plugin keeps crashing ends like any failed one: coded, no
// empty folder left, and its end is told.
func TestCrashLimitEndsLikeAFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ubisoft", "game")
	b := &fakeBackend{}
	q, _ := newQueue(t, b)
	ended := endedJobs(q)
	j, err := q.Add(KindInstall, "echo", "g", "g", "G", dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= maxAttempts; i++ {
		waitState(t, q, j.ID, StateRunning)
		b.waitStarts(i, 3*time.Second)
		q.PluginExited("echo", errors.New("signal: killed"))
	}
	got := waitState(t, q, j.ID, StateFailed)
	if got.ErrorCode != "jobs.pluginCrashed" || got.ErrorParams["count"] != "4" {
		t.Errorf("job = %q %q %v, want the coded crash limit", got.Error, got.ErrorCode, got.ErrorParams)
	}
	waitEnded(t, ended)
	if _, err := os.Stat(filepath.Dir(dir)); err == nil {
		t.Error("the empty folder the queue made stayed")
	}
}

// A job paused while its start still runs keeps the folder for its resume,
// whatever that start answers.
func TestPausedMidStartKeepsItsFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ubisoft", "game")
	started, answer := make(chan struct{}, 1), make(chan struct{})
	b := &landingBackend{err: errors.New("stopped"), land: func(string) error {
		started <- struct{}{}
		<-answer
		return nil
	}}
	q, _ := newQueue(t, b)
	j, err := q.Add(KindInstall, "p", "p.p.1", "1", "Game", dir)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := q.Pause(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	close(answer)
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("the paused job lost its folder: %v", err)
	}
	// Failing for good later still cleans up what the first start made.
	ended := endedJobs(q)
	if err := q.Resume(j.ID); err != nil {
		t.Fatal(err)
	}
	waitEnded(t, ended)
	if _, err := os.Stat(filepath.Dir(dir)); err == nil {
		t.Error("the folder stayed after the job failed")
	}
}

// A pause racing a failure: whichever wins, a job that ends up paused still
// has its folder. The deep path makes the clean-up long enough to race.
func TestPauseRacingAFailureKeepsItsFolder(t *testing.T) {
	b := &fakeBackend{}
	q, _ := newQueue(t, b)
	paused := 0
	for i := range 50 {
		id := strconv.Itoa(i)
		dir := filepath.Join(t.TempDir(), "new", strings.Repeat("d/", 40))
		j, err := q.Add(KindInstall, "p", "p.p."+id, id, "Game", dir)
		if err != nil {
			t.Fatal(err)
		}
		b.waitStarts(i+1, 3*time.Second) // the folder is made by then
		done := make(chan struct{})
		go func() {
			defer close(done)
			q.Fail("p", j.ID, errors.New("stopped"))
		}()
		time.Sleep(time.Duration(i) * 2 * time.Microsecond)
		if err := q.Pause(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		<-done
		k := slices.IndexFunc(q.List(), func(l types.Job) bool { return l.ID == j.ID })
		if q.List()[k].State != StatePaused {
			continue
		}
		paused++
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("round %d: the paused job lost its folder: %v", i, err)
		}
	}
	t.Logf("%d of 50 rounds ended paused", paused)
}

// A free space that can't be read is one coded failure, wherever it is
// checked; a cause that has its own code keeps it.
func TestFreeSpaceCheckIsCoded(t *testing.T) {
	q, _ := newQueue(t, &fakeBackend{size: plugins.InstallSize{DownloadBytes: 1, DiskBytes: 1}})
	q.freeSpace = func(string) (uint64, error) { return 0, errors.New("input/output error") }
	j, err := q.Add(KindInstall, "p", "p.p.1", "1", "Game", filepath.Join(t.TempDir(), "g"))
	if err != nil {
		t.Fatal(err)
	}
	if got := waitState(t, q, j.ID, StateFailed); got.ErrorCode != "jobs.freeSpaceCheck" || got.ErrorParams["error"] != "input/output error" {
		t.Errorf("job = %q %q %v", got.Error, got.ErrorCode, got.ErrorParams)
	}
	own := FreeSpaceCheck(apperr.New("move.noSpace", "full", nil))
	if apperr.CodeOf(own) != "move.noSpace" {
		t.Errorf("code = %q, want the cause's own", apperr.CodeOf(own))
	}
}

// endedJobs hears the jobs that end: their folders are cleaned up by then.
func endedJobs(q *Queue) <-chan types.Job {
	ended := make(chan types.Job, 1)
	q.SetOnEnded(func(j types.Job) { ended <- j })
	return ended
}

func waitEnded(t *testing.T, ended <-chan types.Job) {
	t.Helper()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("the job's end wasn't told")
	}
}

// A core failure keeps its code through a wrap, and only ends its own
// source's running job.
func TestFailKeepsAWrappedCode(t *testing.T) {
	q, _ := newQueue(t, &fakeBackend{})
	j, err := q.Add(KindInstall, "p", "p.p.1", "1", "Game", filepath.Join(t.TempDir(), "g"))
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, q, j.ID, StateRunning)
	coded := fmt.Errorf("client command: %w", apperr.New("client.isolationTool", "needs pasta", map[string]string{"tool": "pasta"}))
	q.Fail("other", j.ID, coded)
	if got := waitState(t, q, j.ID, StateRunning); got.Error != "" {
		t.Fatalf("another source failed the job: %q", got.Error)
	}
	q.Fail("p", j.ID, coded)
	if got := waitState(t, q, j.ID, StateFailed); got.ErrorCode != "client.isolationTool" || got.ErrorParams["tool"] != "pasta" || got.Error != "client command: needs pasta" {
		t.Errorf("job = %q %q %v", got.Error, got.ErrorCode, got.ErrorParams)
	}
}

// landingBackend's Start puts something in the install folder, then fails.
type landingBackend struct {
	fakeBackend
	land func(dir string) error
	err  error
}

func (b *landingBackend) setErr(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.err = err
}

func (b *landingBackend) Start(ctx context.Context, j types.Job) error {
	if b.land != nil {
		if err := b.land(j.InstallDir); err != nil {
			return err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}
