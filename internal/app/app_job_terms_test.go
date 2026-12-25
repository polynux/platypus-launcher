//go:build !windows

package app

import (
	"encoding/json"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/clientns"
	"platypus/internal/jobs"
	"platypus/internal/types"
)

// heldClientRunEnv is echo speaking 1.26 with a clientRun install that
// stays running (no isolation: the command is the fake runner's).
func heldClientRunEnv(t *testing.T, manifest string, env map[string]string) *fixturesEnv {
	t.Helper()
	merged := map[string]string{"ECHO_CLIENT_RUN": "1", "ECHO_CLIENT_RUN_HOLD": "1", "ECHO_CLIENT_RUN_SLEEP": "30"}
	for k, v := range env {
		merged[k] = v
	}
	e := fixturesAppWith(t, merged, manifest, true)
	setupEchoClient(t, e)
	return e
}

func sendJobTerms(e *fixturesEnv, jobID string, terms ...types.JobTerm) {
	params, _ := json.Marshal(map[string]any{"jobId": jobID, "terms": terms})
	e.a.pluginNotify("echo", "job.terms", params)
}

// termsAcceptedFor counts the job.termsAccepted echo heard for a job.
func termsAcceptedFor(t *testing.T, e *fixturesEnv, jobID string) int {
	t.Helper()
	n := 0
	for _, note := range bridgeSeen(t, e) {
		var p struct {
			JobID string `json:"jobId"`
		}
		if note.Method == "job.termsAccepted" && json.Unmarshal(note.Params, &p) == nil && p.JobID == jobID {
			n++
		}
	}
	return n
}

func waitTermsAccepted(t *testing.T, e *fixturesEnv, jobID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for termsAcceptedFor(t, e, jobID) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("echo never heard job.termsAccepted for %s", jobID)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func jobNow(e *fixturesEnv, id string) types.Job {
	for _, j := range e.a.jobs.List() {
		if j.ID == id {
			return j
		}
	}
	return types.Job{}
}

func waitJobTerms(t *testing.T, e *fixturesEnv, id string) types.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if j := jobNow(e, id); len(j.Terms) > 0 {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s never showed its terms", id)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitClientRunOver waits for a canceled job's client command to be gone:
// until then the next one is refused.
func waitClientRunOver(t *testing.T, e *fixturesEnv) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for e.a.clientRunHolding("echo") {
		if time.Now().After(deadline) {
			t.Fatal("the canceled client command never ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A licence the client shows mid-install (job.terms, protocol 1.26) waits
// on the user: the job carries it until AnswerJobTerms. Accepting records
// it for the game and tells the plugin; the same version is then answered
// at once on the next install; a new version asks again, and refusing
// cancels the job.
func TestJobTermsAcceptAndRemember(t *testing.T) {
	e := heldClientRunEnv(t, wineClientIsolationManifest, nil)
	game := tinyInstallGame()
	eula := types.JobTerm{ID: "eula", Title: "EULA", Version: "3", Text: "Be nice."}

	j, err := e.a.InstallGame(game)
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	waitRunning(t, e, j.ID)
	sendJobTerms(e, j.ID, eula)
	got := waitJobTerms(t, e, j.ID)
	if len(got.Terms) != 1 || got.Terms[0] != eula {
		t.Fatalf("job terms = %+v, want the EULA as sent", got.Terms)
	}
	if n := termsAcceptedFor(t, e, j.ID); n != 0 {
		t.Fatal("the plugin heard an acceptance before the user answered")
	}
	if err := e.a.AnswerJobTerms(j.ID, true); err != nil {
		t.Fatalf("AnswerJobTerms: %v", err)
	}
	waitTermsAccepted(t, e, j.ID)
	if j := jobNow(e, j.ID); len(j.Terms) != 0 || j.State != jobs.StateRunning {
		t.Fatalf("after the acceptance: %+v, want a running job without terms", j)
	}
	if acc := e.a.settings.AcceptedTerms(game.ID); len(acc) != 1 || acc[0].ID != "eula" || acc[0].Version != "3" {
		t.Fatalf("accepted terms = %+v, want eula@3", acc)
	}
	if err := e.a.AnswerJobTerms(j.ID, true); apperr.CodeOf(err) != "terms.noJobTerms" {
		t.Fatalf("a second answer: %v, want terms.noJobTerms", err)
	}
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	e.waitJob(t, j.ID, jobs.StateCanceled)
	waitClientRunOver(t, e)

	// The same licence on the next install: answered without asking.
	j2, err := e.a.InstallGame(game)
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	waitRunning(t, e, j2.ID)
	sendJobTerms(e, j2.ID, eula)
	waitTermsAccepted(t, e, j2.ID)
	if j := jobNow(e, j2.ID); len(j.Terms) != 0 {
		t.Fatalf("an accepted licence was asked again: %+v", j.Terms)
	}
	if err := e.a.CancelJob(j2.ID); err != nil {
		t.Fatal(err)
	}
	e.waitJob(t, j2.ID, jobs.StateCanceled)
	waitClientRunOver(t, e)

	// A new version asks again; refusing cancels the job.
	j3, err := e.a.InstallGame(game)
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	waitRunning(t, e, j3.ID)
	next := eula
	next.Version = "4"
	sendJobTerms(e, j3.ID, eula, next)
	if got := waitJobTerms(t, e, j3.ID); len(got.Terms) != 2 {
		t.Fatalf("job terms = %+v, want both (one is new)", got.Terms)
	}
	if err := e.a.AnswerJobTerms(j3.ID, false); err != nil {
		t.Fatalf("refusing: %v", err)
	}
	e.waitJob(t, j3.ID, jobs.StateCanceled)
	if n := termsAcceptedFor(t, e, j3.ID); n != 0 {
		t.Fatal("a refused licence reached the plugin as accepted")
	}
	if acc := e.a.settings.AcceptedTerms(game.ID); len(acc) != 1 {
		t.Fatalf("accepted terms = %+v, want only eula@3 (4 was refused)", acc)
	}
	if j := jobNow(e, j3.ID); len(j.Terms) != 0 {
		t.Fatalf("a canceled job keeps its terms: %+v", j.Terms)
	}
}

// Terms Platypus can't show fail the job, which would otherwise wait for
// an answer nobody can give; a 1.23 plugin's job.terms is ignored.
func TestJobTermsRefusedOrIgnored(t *testing.T) {
	e := heldClientRunEnv(t, wineClientIsolationManifest, nil)
	j, err := e.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	waitRunning(t, e, j.ID)
	sendJobTerms(e, j.ID, types.JobTerm{ID: "eula", Title: "EULA", Text: "no version"})
	deadline := time.Now().Add(10 * time.Second)
	for jobNow(e, j.ID).State != jobs.StateFailed {
		if time.Now().After(deadline) {
			t.Fatalf("job = %+v, want it failed on unreadable terms", jobNow(e, j.ID))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := jobNow(e, j.ID); got.ErrorCode != "terms.unshowable" || !strings.Contains(got.Error, "licence") {
		t.Fatalf("job error = %q %q, want it coded and naming the licence", got.Error, got.ErrorCode)
	}

	old := heldClientRunEnv(t, wineClientRunManifest, map[string]string{"ECHO_PROTOCOLS": clientRunProtocols})
	j2, err := old.a.InstallGame(tinyInstallGame())
	if err != nil {
		t.Fatalf("InstallGame: %v", err)
	}
	waitRunning(t, old, j2.ID)
	sendJobTerms(old, j2.ID, types.JobTerm{ID: "eula", Version: "1"})
	time.Sleep(200 * time.Millisecond)
	if got := jobNow(old, j2.ID); len(got.Terms) != 0 || got.State != jobs.StateRunning {
		t.Fatalf("a 1.23 plugin's job.terms reached the job: %+v", got)
	}
	if err := old.a.CancelJob(j2.ID); err != nil {
		t.Fatal(err)
	}
}

// client.bridgeStop (protocol 1.26) stops a run whose client didn't quit:
// the run's process group is stopped and the call is answered. The stand-in
// run is a plain sleep in its own process group: no namespace.
func TestBridgeStopKillsTheRun(t *testing.T) {
	var checks atomic.Int32
	e := isolationEnv(t, wineClientIsolationManifest, nil, nil, &checks)
	bridgeSeen(t, e) // starts echo

	cmd := exec.Command("sleep", "30")
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	run := e.a.bridges.add("echo", "")
	run.proc = newClientProc(cmd, isolatedStopGrace)
	t.Cleanup(func() { run.proc.stop(true) })
	run.setBox(&clientns.Box{Cmd: cmd})

	e.a.bridgeRequest("echo", "client.bridgeStop", json.RawMessage(`{"callId":"stop","run":"`+run.id+`"}`))
	select {
	case <-run.proc.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("client.bridgeStop left the run's process running")
	}
	results, _ := waitBridge(t, e, 1, 0)
	if r, ok := results["stop"]; !ok || r.Error != nil {
		t.Fatalf("bridgeStop result = %+v, want a plain answer", r)
	}
	e.a.closeBridgeRun(run, "")
	e.a.bridgeRequest("echo", "client.bridgeStop", json.RawMessage(`{"callId":"again","run":"`+run.id+`"}`))
	results, _ = waitBridge(t, e, 2, 1)
	if r := results["again"]; r.Error == nil || r.Error.Code != codeUnavailable {
		t.Fatalf("bridgeStop on a closed run = %+v, want %d", r, codeUnavailable)
	}
}
