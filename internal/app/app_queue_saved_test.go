package app

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"platypus/internal/jobs"
	"platypus/internal/types"
)

type noticeHost struct {
	stderrHost
	notices chan types.Notice
}

func (h *noticeHost) Emit(event string, data ...any) {
	if event == "notice" {
		h.notices <- data[0].(types.Notice)
	}
}

// The App listens to its own queue: a data folder that can't be written is
// told at the first change and not at the next ones, and again when saves
// fail after one that worked. A window that opens later reads the same notice.
func TestTheAppSaysItsQueueIsUnsaved(t *testing.T) {
	host := &noticeHost{notices: make(chan types.Notice, 10)}
	a := &App{host: host}
	dir := filepath.Join(t.TempDir(), "data")
	if err := a.openQueue(dir); err != nil {
		t.Fatal(err)
	}
	if n := a.QueueNotice(); n.Message != "" {
		t.Fatalf("notice before anything failed = %+v", n)
	}
	change := func(game string) {
		t.Helper()
		if _, err := a.jobs.Add(jobs.KindInstall, "echo", game, game, game, t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	told := func(failure string) {
		t.Helper()
		select {
		case n := <-host.notices:
			if n.Code != "jobs.unsaved" || n.Params["failure"] != failure || !reflect.DeepEqual(n, a.QueueNotice()) {
				t.Fatalf("notice = %+v, want failure %s; a late window reads %+v", n, failure, a.QueueNotice())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no notice about the queue")
		}
	}
	block := func() {
		t.Helper()
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, nil, 0o644); err != nil { // a file where the folder goes
			t.Fatal(err)
		}
	}
	block()
	change("one")
	told("1")
	change("two")
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	change("three")
	if n := a.QueueNotice(); n.Message != "" {
		t.Fatalf("notice after a save that worked = %+v", n)
	}
	block()
	change("four")
	told("2")
	if len(host.notices) != 0 {
		t.Fatalf("one failure was told twice: %+v", <-host.notices)
	}
}
