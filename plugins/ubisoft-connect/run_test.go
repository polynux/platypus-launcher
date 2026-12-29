package main

import (
	"bufio"
	"io"
	"testing"
	"time"
)

// A run whose driver returned (a game keeps its client up, say) still holds
// every start until it closed, and keeps none of the events nobody reads.
func TestRunKeepsNoEventOnceItsDriverReturned(t *testing.T) {
	outMu.Lock()
	stdout := out
	out = bufio.NewWriter(io.Discard)
	outMu.Unlock()
	r := &s1Run{id: "r1", launch: "635", signal: make(chan struct{}, 1), playing: map[string]bool{}}
	s1.Lock()
	s1.runs["r1"] = r
	s1.Unlock()
	t.Cleanup(func() {
		s1.Lock()
		delete(s1.runs, "r1")
		s1.Unlock()
		outMu.Lock()
		out = stdout
		outMu.Unlock()
	})
	r.push(s1Item{kind: "cancel"})
	r.drive()
	for range 100 {
		r.push(s1Item{kind: "event", ev: s1Event{Name: "MessageDownloadProgress"}})
	}
	if n := len(r.queue); n != 0 {
		t.Errorf("%d events queued with no reader", n)
	}
	if busy := s1Busy(); busy != "client_finishing" {
		t.Errorf("s1Busy = %q, want the live run to hold starts", busy)
	}
}

// "Arrêter" on a running tool stays polite only if the client quit before the
// core's stop gives up on it, clientEndWait after the tool closed
// (internal/session; copied here, as is the client's quit seen live). This
// only checks the constants, not a stop.
func TestQuitFitsTheCoreStop(t *testing.T) {
	const clientEndWait, clientQuit, margin = 30, 8, 5
	if took := s1Defaults["GONE"] + s1Defaults["PROGRAM"] + clientQuit; took > clientEndWait-margin {
		t.Errorf("the client is gone up to %v s after the tool closed, want %v at most", took, clientEndWait-margin)
	}
}

// A canceled job's client quits by itself only if the pause, the library with
// its settings (settle) and the quit fit the core's wait (clientQuitWait in
// internal/app, copied here).
func TestCancelFitsTheCoreWait(t *testing.T) {
	const clientQuitWait, clientQuit, margin = 20, 8, 5
	if took := 3*s1Defaults["REPLY"] + clientQuit; took > clientQuitWait-margin {
		t.Errorf("a canceled job's client is gone after %v s, want %v at most", took, clientQuitWait-margin)
	}
}

// The core takes any status but "running" for the game's end and never follows
// it again: what the client says before the real end leaves "running" alone.
func TestRunningIsNotTakenBack(t *testing.T) {
	outMu.Lock()
	stdout := out
	out = bufio.NewWriter(io.Discard)
	outMu.Unlock()
	t.Cleanup(func() {
		s1.Lock()
		delete(s1.status, "635")
		s1.Unlock()
		outMu.Lock()
		out = stdout
		outMu.Unlock()
	})
	for _, tc := range []struct {
		name     string
		followed bool // by its programs, without a session
		messages []string
	}{
		{"started again during a session", false, []string{"MessagePlayStart", "MessagePlaySessionStarted", "MessagePlayStart"}},
		{"play ended under a program without a session", true, []string{"MessagePlayStart", "MessagePlayEnd"}},
	} {
		s1.Lock()
		s1.status["635"] = launchState{asked: time.Now()}
		s1.Unlock()
		r := &s1Run{id: "r1", launch: "635", playing: map[string]bool{}}
		for i, name := range tc.messages {
			r.observe(s1Event{Name: name, P: []byte(`{"myGameId":635}`)})
			if i == 0 && tc.followed {
				r.followed = true
				setLaunchStatus("635", "running", "")
			}
		}
		if st, _ := s1LaunchStatus("635", 0); st.State != "running" {
			t.Errorf("%s: status %q, want running", tc.name, st.State)
		}
	}
}

// The client's messages spell one folder in several ways. A drive the prefix
// doesn't map tells nothing apart by itself: the paths do.
func TestSameFolder(t *testing.T) {
	prefix := t.TempDir()
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{`C:\Games\PoP`, `c:/games/pop/`, true},
		{`C:\Games\PoP`, `C:\Games\AC3`, false},
		{`Q:\Games\PoP`, `q:/games/pop/`, true},
		{`Q:\Games\PoP`, `Q:\Games\AC3`, false},
		{`Q:\Games\PoP`, `C:\Games\PoP`, false},
		{`Q:\Games\PoP`, "", false},
	} {
		if got := sameFolder(prefix, tc.a, tc.b); got != tc.same {
			t.Errorf("sameFolder(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.same)
		}
	}
}
