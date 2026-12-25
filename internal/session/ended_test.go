package session

import (
	"os/exec"
	"sync"
	"testing"
	"time"

	"platypus/internal/types"
)

// What a session held is undone before its last event, however it ends.
func TestOnEndRunsBeforeTheLastEvent(t *testing.T) {
	for name, start := range map[string]func(t *testing.T, tr *Tracker, opt StartOption){
		"a game that quits": func(t *testing.T, tr *Tracker, opt StartOption) {
			if _, err := tr.StartDirect("g", exec.Command("true"), "true", nil, opt); err != nil {
				t.Fatal(err)
			}
		},
		"a game that fails": func(t *testing.T, tr *Tracker, opt StartOption) {
			if _, err := tr.StartDirect("g", exec.Command("false"), "false", nil, opt); err != nil {
				t.Fatal(err)
			}
		},
		"a client that never starts its game": func(t *testing.T, tr *Tracker, opt StartOption) {
			tr.WatchClient("g", "Client", func() int { return 0 }, 50*time.Millisecond, opt)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			undone := false
			last := make(chan bool, 1)
			tr := NewTracker(func(e types.SessionEvent) {
				if e.State == "stopped" || e.State == "failed" {
					mu.Lock()
					defer mu.Unlock()
					last <- undone
				}
			})
			tr.SetLogDir(t.TempDir())
			start(t, tr, WithOnEnd(func(ran bool) {
				mu.Lock()
				undone = ran == (name != "a client that never starts its game")
				mu.Unlock()
			}))
			select {
			case ok := <-last:
				if !ok {
					t.Fatal("the last event came first")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the session never ended")
			}
		})
	}
}
