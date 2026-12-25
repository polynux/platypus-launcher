package app

import (
	"os"
	"path/filepath"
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

// A queue that can't be saved is said once, not at every change, and again
// only after a save worked in between.
func TestAnUnsavedQueueIsToldOnce(t *testing.T) {
	host := &noticeHost{notices: make(chan types.Notice, 10)}
	a := &App{host: host}
	for _, saveErr := range []string{"", "disk full", "disk full", "", "disk full"} {
		a.queueSaved(saveErr)
	}
	if len(host.notices) != 2 {
		t.Fatalf("%d notices, want one per time the saves start failing", len(host.notices))
	}
	if n := <-host.notices; n.Code != "jobs.unsaved" || n.Params["error"] != "disk full" {
		t.Fatalf("notice = %+v", n)
	}
}

// The App listens to its own queue: a data folder that can't be written is
// told at the first change.
func TestTheAppSaysItsQueueIsUnsaved(t *testing.T) {
	host := &noticeHost{notices: make(chan types.Notice, 10)}
	a := &App{host: host}
	dir := filepath.Join(t.TempDir(), "data")
	if err := a.openQueue(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o644); err != nil { // a file where the folder goes
		t.Fatal(err)
	}
	if n := a.QueueNotice(); n.Message != "" {
		t.Fatalf("notice before anything failed = %+v", n)
	}
	if _, err := a.jobs.Add(jobs.KindInstall, "echo", "echo_1", "1", "One", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-host.notices:
		if n.Code != "jobs.unsaved" {
			t.Fatalf("notice = %+v", n)
		}
		// A window that opens later reads it.
		if late := a.QueueNotice(); late.Code != n.Code || late.Params["error"] != n.Params["error"] {
			t.Fatalf("notice for a late window = %+v, want %+v", late, n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no notice about the queue")
	}
}
