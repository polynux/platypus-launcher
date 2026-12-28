package main

import (
	"bufio"
	"io"
	"testing"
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

// "Arrêter" pressed on a tool that just ended finds no program to close: the
// core ends the run 4 s later (internal/session, noGameWait), and the client
// must have been asked to quit by then.
func TestQuitAskedBeforeTheCoreStops(t *testing.T) {
	if asked := s1Defaults["GONE"] + s1Defaults["PROGRAM"]; asked > 4 {
		t.Errorf("the client is asked to quit up to %v s after the last program ended, want 4 at most", asked)
	}
}
