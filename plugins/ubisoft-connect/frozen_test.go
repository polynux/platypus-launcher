package main

import (
	"testing"
	"time"
)

// The page watch's verdict can sit in the queue behind the sign-in that
// proves it wrong: it ends a run that still signs in, never one that did.
func TestFrozenVerdictAfterTheSignIn(t *testing.T) {
	for _, signedIn := range []bool{false, true} {
		r := &s1Run{id: "r1", signal: make(chan struct{}, 1), playing: map[string]bool{}, signedIn: signedIn}
		r.push(s1Item{kind: "frozen"})
		r.push(s1Item{kind: "event", ev: s1Event{Name: "MessageDownloadSetupLanguageRequired"}})
		_, err := r.wait(time.Second, "step", func(it s1Item) bool { return it.kind == "event" }, nil)
		if want := map[bool]string{false: "frozen", true: ""}[signedIn]; errKind(err) != want {
			t.Errorf("signed in %v: %v, want kind %q", signedIn, err, want)
		}
	}
}
