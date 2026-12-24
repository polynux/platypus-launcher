package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"platypus/internal/apperr"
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
			j, err := q.Add(KindInstall, "p", "p.p.1", "1", "Game", dir)
			if err != nil {
				t.Fatal(err)
			}
			waitState(t, q, j.ID, StateFailed)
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
