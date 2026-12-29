// Stage-1 state-machine tests (issue #217, protocol 1.26): the built plugin
// through the real plugin path, with this file playing the core's side of
// the page bridge. The bridge traffic is synthetic: message names from
// docs/research/ubisoft-light-client.md, payloads made up here (no real
// capture, no ticket, no account). No namespace, no Wine, no network: the
// isolation tools the plugin looks for are stand-ins on PATH it never runs.
package main_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"platypus/internal/jsonrpc"
	"platypus/internal/plugins"
	"platypus/internal/plugtest"
	"platypus/internal/testenv"
)

// sentMsg is one message the plugin sent the client through __pbSend.
type sentMsg struct {
	Name    string
	Payload map[string]any
}

type seenNote struct {
	Method string
	Params json.RawMessage
}

type outNote struct {
	method string
	params any
	sent   chan struct{} // closed once written, when set
}

// fakeCore answers the plugin's bridge requests as the core would and
// records everything the plugin sent. Its notifications reach the plugin
// in order, from one goroutine.
type fakeCore struct {
	t    *testing.T
	sess *plugtest.Session

	outMu   sync.Mutex
	out     chan outNote
	outShut bool

	mu     sync.Mutex
	notes  []seenNote
	sends  []sentMsg
	taken  map[string]int // sends already matched by waitSend, by name
	swaps  int
	stops  int
	silent map[string]bool // __pbSend names the core never answers
	leaves string          // the __pbSend name the client exits on, into its updater
	drops  string          // the __pbSend name the page goes away on, before it answers
	stuck  bool            // a stop doesn't end the run
	frozen bool            // the page answers nothing at all
	runs   map[string]bool // runs closed by a stop
	// library answers QueryGetConnectGameStateInfo by itself, unless nil: the
	// test then sends the answer (manual).
	library map[string]any
}

// manual leaves the library's answer to the test.
func (fc *fakeCore) manual() {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.library = nil
}

func newFakeCore(t *testing.T) *fakeCore {
	return &fakeCore{t: t, out: make(chan outNote, 256), taken: map[string]int{},
		silent: map[string]bool{}, runs: map[string]bool{}, library: map[string]any{"myGamesMap": map[string]any{}}}
}

func (fc *fakeCore) start(sess *plugtest.Session) {
	fc.sess = sess
	done := make(chan struct{})
	go func() {
		defer close(done)
		for n := range fc.out {
			_ = sess.Notify(n.method, n.params)
			if n.sent != nil {
				close(n.sent)
			}
		}
	}()
	fc.t.Cleanup(func() {
		fc.outMu.Lock()
		fc.outShut = true
		close(fc.out)
		fc.outMu.Unlock()
		<-done
	})
}

// send queues one notification for the plugin; none once the test ended
// (the plugin may still be talking while the session closes).
func (fc *fakeCore) send(method string, params any) {
	fc.outMu.Lock()
	defer fc.outMu.Unlock()
	if !fc.outShut {
		fc.out <- outNote{method: method, params: params}
	}
}

func (fc *fakeCore) onNotify(method string, params json.RawMessage) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.notes = append(fc.notes, seenNote{method, params})
	var req struct {
		CallID   string            `json:"callId"`
		Run      string            `json:"run"`
		Function string            `json:"function"`
		Args     []json.RawMessage `json:"args"`
	}
	_ = json.Unmarshal(params, &req)
	switch method {
	case "client.bridgeCall":
		if fc.frozen {
			return
		}
		if req.Function == "__pbSend" && len(req.Args) >= 2 {
			var msg sentMsg
			_ = json.Unmarshal(req.Args[0], &msg.Name)
			_ = json.Unmarshal(req.Args[1], &msg.Payload)
			fc.sends = append(fc.sends, msg)
			if fc.silent[msg.Name] {
				return
			}
			if msg.Name == fc.drops {
				fc.send("client.bridgeResult", map[string]any{"callId": req.CallID,
					"error": map[string]any{"code": -32002, "message": "the DevTools connection closed"}})
				return
			}
			if msg.Name == fc.leaves {
				fc.send("client.bridgeState", map[string]any{"run": req.Run, "state": "finishing"})
				fc.send("client.bridgeResult", map[string]any{"callId": req.CallID,
					"error": map[string]any{"code": -32002, "message": "the client exited"}})
				return
			}
		}
		fc.send("client.bridgeResult", map[string]any{"callId": req.CallID, "value": nil})
		if n := len(fc.sends); req.Function == "__pbSend" && fc.library != nil && fc.sends[n-1].Name == "QueryGetConnectGameStateInfo" {
			fc.event(req.Run, "QueryResultGetConnectGameStateInfo", fc.library)
		}
	case "client.bridgeSwap":
		fc.swaps++
		fc.send("client.bridgeResult", map[string]any{"callId": req.CallID})
	case "client.bridgeStop":
		fc.stops++
		fc.send("client.bridgeResult", map[string]any{"callId": req.CallID})
		if !fc.stuck {
			fc.send("client.bridgeState", map[string]any{"run": req.Run, "state": "closed"})
		}
	}
}

// state, event: the core's bridge notifications for a run. A state is on
// its way to the plugin before the test's next call.
func (fc *fakeCore) state(run, state, jobID string) {
	p := map[string]any{"run": run, "state": state}
	if jobID != "" {
		p["jobId"] = jobID
	}
	sent := make(chan struct{})
	fc.out <- outNote{method: "client.bridgeState", params: p, sent: sent}
	<-sent
}

func (fc *fakeCore) event(run, name string, payload map[string]any) {
	data, _ := json.Marshal(map[string]any{"d": "n", "n": name, "p": payload})
	fc.send("client.bridgeEvent", map[string]any{"run": run, "data": string(data)})
}

// login plays a run's start: started, attached, a successful sign-in.
func (fc *fakeCore) login(run, jobID string) {
	fc.state(run, "started", jobID)
	fc.state(run, "attached", jobID)
	fc.event(run, "QueryResultPassAuthenticate", map[string]any{"myIsSuccess": true})
}

func waitFor(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitSend waits for the plugin's next unmatched send of name.
func (fc *fakeCore) waitSend(name string) sentMsg {
	fc.t.Helper()
	var got sentMsg
	waitFor(fc.t, "the plugin to send "+name, 10*time.Second, func() bool {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		n := 0
		for _, s := range fc.sends {
			if s.Name == name {
				if n == fc.taken[name] {
					fc.taken[name]++
					got = s
					return true
				}
				n++
			}
		}
		return false
	})
	return got
}

func (fc *fakeCore) sendCount(name string) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	n := 0
	for _, s := range fc.sends {
		if s.Name == name {
			n++
		}
	}
	return n
}

func (fc *fakeCore) counts() (swaps, stops int) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.swaps, fc.stops
}

func (fc *fakeCore) sendNames() []string {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	var out []string
	for _, s := range fc.sends {
		out = append(out, s.Name)
	}
	return out
}

// logs are the plugin's log lines so far (the core keeps `log`
// notifications in the plugin's log file).
func (fc *fakeCore) logs() []string {
	data, _ := os.ReadFile(fc.sess.Log)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// jobNotes are the plugin's notifications of one method for one job.
func (fc *fakeCore) jobNotes(method, jobID string) []json.RawMessage {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	var out []json.RawMessage
	for _, n := range fc.notes {
		var p struct {
			JobID string `json:"jobId"`
		}
		if n.Method == method && json.Unmarshal(n.Params, &p) == nil && p.JobID == jobID {
			out = append(out, n.Params)
		}
	}
	return out
}

func (fc *fakeCore) waitJobNote(method, jobID string) json.RawMessage {
	fc.t.Helper()
	var got json.RawMessage
	waitFor(fc.t, method+" for "+jobID, 10*time.Second, func() bool {
		notes := fc.jobNotes(method, jobID)
		if len(notes) > 0 {
			got = notes[len(notes)-1]
			return true
		}
		return false
	})
	return got
}

// jobError waits for the job's job.failed and returns its error.
func (fc *fakeCore) jobError(jobID string) string {
	fc.t.Helper()
	var p struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(fc.waitJobNote("job.failed", jobID), &p)
	return p.Error
}

const stage1UserReg = "WINE REGISTRY Version 2\n;; All keys relative to \\\\User\\\\S-1-5-21-0-0-0-1000\n\n#arch=win64\n"

// stage1Env is a machine where stage 1 can run: isolation tools on PATH
// (stand-ins), user namespaces allowed, no wineserver, short timeouts.
func stage1Env(t *testing.T, extra map[string]string) (map[string]string, map[string]string) {
	t.Helper()
	data := fakeInstaller()
	srv, _ := pinServer(t, data)
	env := pinEnv(srv, data)
	for k, v := range map[string]string{
		"PLATYPUS_UBISOFT_PROC_SYS":         t.TempDir(),
		"PLATYPUS_UBISOFT_WINE_TMP":         t.TempDir(),
		"PLATYPUS_UBISOFT_WINESERVER_GRACE": "0",
		"PLATYPUS_UBISOFT_T_ATTACH":         "10",
		"PLATYPUS_UBISOFT_T_LOGIN":          "3",
		"PLATYPUS_UBISOFT_T_SWAP":           "0.05",
		"PLATYPUS_UBISOFT_T_PING":           "0.2",
		"PLATYPUS_UBISOFT_T_FROZEN":         "30",
		"PLATYPUS_UBISOFT_T_STEP":           "4",
		"PLATYPUS_UBISOFT_T_CALL":           "2",
		"PLATYPUS_UBISOFT_T_GRACE":          "1",
		"PLATYPUS_UBISOFT_T_SHUTDOWN":       "1.5",
		"PLATYPUS_UBISOFT_T_TERMS":          "10",
		"PLATYPUS_UBISOFT_T_IDLE":           "10",
		"PLATYPUS_UBISOFT_T_POLL":           "0.4",
		"PLATYPUS_UBISOFT_T_DISK":           "3",
		"PLATYPUS_UBISOFT_T_PROGRAM":        "0.1",
		"PLATYPUS_UBISOFT_T_GONE":           "0.5",
		"PLATYPUS_UBISOFT_WATCH_POLL":       "0.05",
		"PLATYPUS_UBISOFT_WATCH_TIMEOUT":    "10",
		"PLATYPUS_UBISOFT_SIGNIN_GRACE":     "30",
		"PLATYPUS_UBISOFT_INSTALLER_SIZE":   env["PLATYPUS_UBISOFT_INSTALLER_SIZE"],
		"PLATYPUS_UBISOFT_INSTALLER_SHA256": env["PLATYPUS_UBISOFT_INSTALLER_SHA256"],
		"PLATYPUS_UBISOFT_INSTALLER_URL":    env["PLATYPUS_UBISOFT_INSTALLER_URL"],
	} {
		env[k] = v
	}
	for k, v := range extra {
		env[k] = v
	}
	tool := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return env, map[string]string{"unshare": tool, "pasta": tool}
}

// stage1Start runs the plugin with the fake core on a stage-1-ready
// prefix: the client (stub and upc.exe), a user.reg, and game 635 in the
// catalogue.
func stage1Start(t *testing.T, extra map[string]string) (*plugtest.Session, *fakeCore, string) {
	t.Helper()
	env, tools := stage1Env(t, extra)
	fc := newFakeCore(t)
	s := suite(env)
	s.FakeCLI = tools
	s.OnNotify = fc.onNotify
	sess := s.Start(t)
	fc.start(sess)
	prefix := filepath.Join(t.TempDir(), "client")
	setupPrefix(t, sess, prefix)
	plantHelper(t, sess, "the helper")
	plantClient(t, prefix, "drive_c", "upc.exe")
	if err := os.WriteFile(filepath.Join(prefix, "user.reg"), []byte(stage1UserReg), 0o644); err != nil {
		t.Fatal(err)
	}
	plantCaches(t, prefix, [][]byte{configRecord(635, 0, gameYAML("Game", "Game.exe"))}, 635)
	return sess, fc, prefix
}

const upcExe = `C:\Program Files (x86)\Ubisoft\Ubisoft Game Launcher\upc.exe`

var stage1Args = []string{"-uplay_silent", "-upc_enable_dev_ui_tools"}

// The hidden client starts through the helper that keeps its windows unmapped.
const hideExe = `C:\Program Files (x86)\Ubisoft\Ubisoft Game Launcher\platypus-hide.exe`

var hiddenArgs = append([]string{upcExe}, stage1Args...)

// wantStage1Run checks a clientRun answer is the isolated upc.exe, started
// through the helper.
func wantStage1Run(t *testing.T, ans plugins.InstallAnswer) {
	t.Helper()
	run := ans.ClientRun
	if run == nil || run.Exe != hideExe || !slices.Equal(run.Args, hiddenArgs) || !ans.ClientOwnsLocation {
		t.Fatalf("answer = %+v, want the isolated %s with %v", ans, hideExe, hiddenArgs)
	}
	iso := run.Isolation
	if iso == nil || iso.Network != "private" || iso.Wine != "plain" || iso.Bridge == nil || iso.Bridge.Port != 9222 ||
		iso.Bridge.Target != "https://connect.cdn.ubisoft.com/overlay/" || iso.Bridge.Page == nil ||
		iso.Bridge.Page.URL != "https://connect.cdn.ubisoft.com/overlay/platypus/min.html" ||
		!strings.Contains(iso.Bridge.Observer, "__platypus") || iso.Bridge.Page.HTML == "" {
		t.Fatalf("isolation = %+v, want the private network and the Ubisoft bridge", iso)
	}
}

func payloadNum(m sentMsg, key string) float64 {
	f, _ := m.Payload[key].(float64)
	return f
}

// The install walks the client's own flow on the bridge page: language,
// folder, the licence shown in Platypus and accepted only once the user
// agreed, progress mapped onto the job, then shutdown and the on-disk
// check. The prefix was prepared first (per-exe settings in user.reg).
func TestStage1InstallWithLicence(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	var ans plugins.InstallAnswer
	call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-1"}, &ans)
	wantStage1Run(t, ans)
	reg, err := os.ReadFile(filepath.Join(prefix, "user.reg"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`[Software\\Wine\\AppDefaults\\UplayWebCore.exe\\DllOverrides]`, `"d3d11"=""`,
		`[Software\\Wine\\AppDefaults\\upc.exe\\Direct3D]`, `"renderer"="gdi"`} {
		if !strings.Contains(string(reg), want) {
			t.Errorf("user.reg lacks %s:\n%s", want, reg)
		}
	}
	if _, err := os.Stat(filepath.Join(prefix, "user.reg.platypus-bak")); err != nil {
		t.Errorf("no user.reg backup: %v", err)
	}

	fc.login("r1", "install-1")
	waitFor(t, "the bridge page swap", 10*time.Second, func() bool { s, _ := fc.counts(); return s == 1 })
	dl := fc.waitSend("MessageDownloadGame")
	if payloadNum(dl, "myGameId") != 635 {
		t.Fatalf("MessageDownloadGame = %+v, want game 635", dl.Payload)
	}
	fc.event("r1", "MessageDownloadSetupLanguageRequired", map[string]any{"myGameId": 635, "myLanguages": []string{"de-DE", "en-US", "fr-FR"}})
	lang := fc.waitSend("MessageDownloadSetupLanguageSelected")
	if lang.Payload["myLanguage"] != "en-US" {
		t.Errorf("language = %v, want en-US (the user's locale)", lang.Payload["myLanguage"])
	}
	fc.event("r1", "MessageDownloadSetupInstallDirRequired", map[string]any{"myGameId": 635,
		"myRequiredDiskSpaceInBytes": 1000, "myAvailableDiskSpaceInBytes": 5000})
	dir := fc.waitSend("MessageDownloadSetupInstallDirSelected")
	if dir.Payload["myCreateDesktopShortcut"] != false {
		t.Errorf("install dir answer = %+v, want no desktop shortcut", dir.Payload)
	}
	fc.event("r1", "MessageDownloadSetupLicensesAcceptanceRequired", map[string]any{"myGameId": 635,
		"myLicenses": []any{map[string]any{"myIdentifier": "eula", "myVersion": 3, "myFormat": "html",
			"myLocales": []any{map[string]any{"myLanguage": "en-US", "myText": "<p>Be &amp; nice</p>"}}}}})
	var terms struct {
		Terms []struct {
			ID, Title, Version, Text string
		} `json:"terms"`
	}
	_ = json.Unmarshal(fc.waitJobNote("job.terms", "install-1"), &terms)
	if len(terms.Terms) != 1 || terms.Terms[0].ID != "eula" || terms.Terms[0].Version != "3" ||
		terms.Terms[0].Text != "Be & nice" || terms.Terms[0].Title == "" {
		t.Fatalf("job.terms = %+v, want the EULA as text", terms)
	}
	time.Sleep(300 * time.Millisecond)
	if fc.sendCount("MessageDownloadSetupLicensesAccepted") != 0 {
		t.Fatal("the licence was accepted before the user agreed")
	}
	fc.send("job.termsAccepted", map[string]any{"jobId": "install-1"})
	fc.waitSend("MessageDownloadSetupLicensesAccepted")

	fc.event("r1", "MessageDownloadProgress", map[string]any{"myGameId": 635,
		"myProgress": map[string]any{"myBytesDownloaded": 500, "myBytesToDownload": 1000, "mySessionBytesPerSecond": 250}})
	var prog plugins.JobUpdate
	_ = json.Unmarshal(fc.waitJobNote("job.progress", "install-1"), &prog)
	if prog.Bytes != 500 || prog.Total != 1000 || prog.Speed != 250 || prog.Phase != "downloading" {
		t.Errorf("progress = %+v, want 500/1000 at 250 B/s", prog)
	}
	// No push for a while: the plugin asks for the progress.
	fc.waitSend("QueryDownloadProgress")
	fc.event("r1", "QueryResultDownloadProgress", map[string]any{"myGameId": 635,
		"myProgress": map[string]any{"myBytesDownloaded": 800, "myBytesToDownload": 1000}})
	waitFor(t, "the pulled progress", 10*time.Second, func() bool {
		notes := fc.jobNotes("job.progress", "install-1")
		_ = json.Unmarshal(notes[len(notes)-1], &prog)
		return prog.Bytes == 800
	})

	fc.event("r1", "MessageInstallCompleted", map[string]any{"myGameId": 635})
	fc.waitSend("MessageShutdown")
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	fc.state("r1", "closed", "install-1")
	fc.waitJobNote("job.done", "install-1")
	if len(fc.jobNotes("job.failed", "install-1")) != 0 {
		t.Fatal("the install also failed")
	}
	if _, stops := fc.counts(); stops != 0 {
		t.Errorf("bridgeStop sent %d times for a client that quit", stops)
	}
	logs := fc.logs()
	if !slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "sent MessageDownloadSetupLicensesAccepted") }) {
		t.Errorf("the log doesn't name the messages sent: %q", logs)
	}
	for _, l := range logs {
		if strings.Contains(l, "nice") || strings.Contains(l, "myBytes") || strings.Contains(l, "{") {
			t.Errorf("a log line carries a payload: %q", l)
		}
	}
}

// Refusing the licence cancels the job: the core cancels it and stops the
// run; the plugin never accepts the licence and says nothing more.
func TestStage1InstallLicenceRefused(t *testing.T) {
	sess, fc, _ := stage1Start(t, nil)
	var ans plugins.InstallAnswer
	call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-2"}, &ans)
	wantStage1Run(t, ans)
	fc.login("r1", "install-2")
	fc.waitSend("MessageDownloadGame")
	fc.event("r1", "MessageDownloadSetupLanguageRequired", map[string]any{"myGameId": 635, "myLanguages": []string{"en-US"}})
	fc.waitSend("MessageDownloadSetupLanguageSelected")
	fc.event("r1", "MessageDownloadSetupInstallDirRequired", map[string]any{"myGameId": 635})
	fc.waitSend("MessageDownloadSetupInstallDirSelected")
	fc.event("r1", "MessageDownloadSetupLicensesAcceptanceRequired", map[string]any{"myGameId": 635,
		"myLicenses": []any{map[string]any{"myIdentifier": "eula", "myVersion": "1",
			"myLocales": []any{map[string]any{"myLanguage": "en-US", "myText": "Terms."}}}}})
	fc.waitJobNote("job.terms", "install-2")
	call(t, sess, "job.cancel", map[string]any{"jobId": "install-2"}, nil)
	fc.state("r1", "closed", "install-2")
	time.Sleep(500 * time.Millisecond)
	if fc.sendCount("MessageDownloadSetupLicensesAccepted") != 0 {
		t.Fatal("a refused licence was accepted")
	}
	if len(fc.jobNotes("job.failed", "install-2"))+len(fc.jobNotes("job.done", "install-2")) != 0 {
		t.Fatal("a canceled job got an outcome from the plugin")
	}
}

// A session that needs a new sign-in (the client deletes a stored item
// before it wrote any back, the sign-in fails, or no sign-in result comes)
// stops the run and fails the job with a message pointing to the client's
// visible open action. A client that doesn't quit when asked is stopped
// through the core. The deletion is told at once, well before the login
// timeout.
func TestStage1NeedsLogin(t *testing.T) {
	for _, tc := range []struct {
		name  string
		login string
		event func(fc *fakeCore)
	}{
		{"session deleted", "60", func(fc *fakeCore) {
			fc.event("r1", "QueryResultDeleteSecureStorageItem", nil)
		}},
		{"failed sign-in", "1", func(fc *fakeCore) {
			fc.event("r1", "QueryResultPassAuthenticate", map[string]any{"myIsSuccess": false})
		}},
		{"password form", "60", func(fc *fakeCore) {
			fc.event("r1", "PlatypusSignInForm", nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, fc, _ := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_T_LOGIN": tc.login})
			var ans plugins.InstallAnswer
			call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-3"}, &ans)
			wantStage1Run(t, ans)
			fc.state("r1", "started", "install-3")
			fc.state("r1", "attached", "install-3")
			tc.event(fc)
			fc.waitSend("MessageShutdown")
			msg := fc.jobError("install-3")
			if !strings.Contains(msg, "sign in again") || !strings.Contains(msg, "Open Ubisoft Connect") {
				t.Fatalf("job error = %q, want the sign-in message pointing to the card's open action", msg)
			}
			if swaps, stops := fc.counts(); swaps != 0 || stops != 1 {
				t.Errorf("swaps, stops = %d, %d; want no swap and one stop of the client that didn't quit", swaps, stops)
			}
			if fc.sendCount("MessageDownloadGame") != 0 {
				t.Error("the install went on without a session")
			}
		})
	}
}

// Once the hidden shell wrote the refreshed session back
// (QueryResultSetSecureStorageItem), the session is good: the client's own
// product and ownership step after it took ~2 min in live runs (#217
// slice D). The run waits for the sign-in result past the login timeout, as
// long as the page answers pings. A client that still never answers, or
// whose page froze, stalled: that is never "sign in again".
func TestStage1SlowSignIn(t *testing.T) {
	t.Run("answers late", func(t *testing.T) {
		sess, fc, _ := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_T_LOGIN": "0.5", "PLATYPUS_UBISOFT_T_PASSAUTH": "10", "PLATYPUS_UBISOFT_T_FROZEN": "0.6"})
		var ans plugins.InstallAnswer
		call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-slow"}, &ans)
		fc.state("r1", "started", "install-slow")
		fc.state("r1", "attached", "install-slow")
		fc.event("r1", "QueryResultSetSecureStorageItem", nil)
		time.Sleep(1500 * time.Millisecond)
		if n := fc.sendCount("MessageShutdown"); n != 0 {
			t.Fatalf("the client was shut down %d time(s) while it was still signing in", n)
		}
		fc.event("r1", "QueryResultPassAuthenticate", map[string]any{"myIsSuccess": true})
		fc.waitSend("MessageDownloadGame")
	})
	t.Run("deletes after the refresh", func(t *testing.T) {
		sess, fc, _ := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_T_LOGIN": "5", "PLATYPUS_UBISOFT_T_PASSAUTH": "10"})
		var ans plugins.InstallAnswer
		call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-del"}, &ans)
		fc.state("r1", "started", "install-del")
		fc.state("r1", "attached", "install-del")
		fc.event("r1", "QueryResultSetSecureStorageItem", nil)
		fc.event("r1", "QueryResultDeleteSecureStorageItem", nil)
		fc.event("r1", "QueryResultPassAuthenticate", map[string]any{"myIsSuccess": true})
		fc.waitSend("MessageDownloadGame")
	})
	t.Run("never answers", func(t *testing.T) {
		sess, fc, _ := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_T_LOGIN": "0.5", "PLATYPUS_UBISOFT_T_PASSAUTH": "1"})
		var ans plugins.InstallAnswer
		call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-stuck"}, &ans)
		fc.state("r1", "started", "install-stuck")
		fc.state("r1", "attached", "install-stuck")
		fc.event("r1", "QueryResultSetSecureStorageItem", nil)
		fc.waitSend("MessageShutdown")
		fc.state("r1", "closed", "install-stuck")
		msg := fc.jobError("install-stuck")
		wantStalled(t, msg)
	})
	t.Run("never writes the session back", func(t *testing.T) {
		sess, fc, _ := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_T_LOGIN": "0.5"})
		var ans plugins.InstallAnswer
		call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-mute"}, &ans)
		fc.state("r1", "started", "install-mute")
		fc.state("r1", "attached", "install-mute")
		fc.waitSend("MessageShutdown")
		fc.state("r1", "closed", "install-mute")
		wantStalled(t, fc.jobError("install-mute"))
	})
	for _, wrote := range []bool{false, true} {
		t.Run("page freezes, session written back: "+strconv.FormatBool(wrote), func(t *testing.T) {
			sess, fc, _ := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_T_LOGIN": "60", "PLATYPUS_UBISOFT_T_PASSAUTH": "60",
				"PLATYPUS_UBISOFT_T_FROZEN": "0.6", "PLATYPUS_UBISOFT_T_GRACE": "0.1"})
			var ans plugins.InstallAnswer
			call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-frozen"}, &ans)
			fc.state("r1", "started", "install-frozen")
			fc.state("r1", "attached", "install-frozen")
			if wrote {
				fc.event("r1", "QueryResultSetSecureStorageItem", nil)
			}
			fc.mu.Lock()
			fc.frozen = true
			fc.mu.Unlock()
			wantStalled(t, fc.jobError("install-frozen")) // within 10 s, far under the timeouts
			if _, stops := fc.counts(); stops != 1 || fc.sendCount("MessageShutdown") != 0 {
				t.Errorf("stops = %d, sends = %v; want the frozen client stopped at once", stops, fc.sendNames())
			}
		})
	}
}

// wantStalled wants the message of a client that stalled while signing in.
func wantStalled(t *testing.T, msg string) {
	t.Helper()
	if strings.Contains(msg, "sign in again") || !strings.Contains(msg, "isn't answering: try again") || !strings.Contains(msg, "signing in") {
		t.Fatalf("job error = %q, want the client that isn't answering, at the sign-in", msg)
	}
}

// The French message names the card's action as the French UI does.
func TestStage1NeedsLoginFrench(t *testing.T) {
	sess, fc, _ := stage1Start(t, nil)
	if err := sess.Notify("locale.changed", map[string]string{"locale": "fr-FR"}); err != nil {
		t.Fatal(err)
	}
	var ans plugins.InstallAnswer
	call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-fr"}, &ans)
	fc.state("r1", "started", "install-fr")
	fc.state("r1", "attached", "install-fr")
	fc.event("r1", "QueryResultDeleteSecureStorageItem", nil)
	fc.waitSend("MessageShutdown")
	fc.state("r1", "closed", "install-fr")
	if msg := fc.jobError("install-fr"); !strings.Contains(msg, "« Ouvrir Ubisoft Connect »") || !strings.Contains(msg, "Extensions") {
		t.Fatalf("job error = %q, want the French sign-in message", msg)
	}
}

// The uninstall confirms with both ids the client's confirmation names,
// then ends on MessageGameUninstalled and the install key being gone.
func TestStage1Uninstall(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	var ans plugins.InstallAnswer
	call(t, sess, "game.uninstall", map[string]any{"id": "635", "jobId": "uninstall-1"}, &ans)
	wantStage1Run(t, ans)
	fc.login("r1", "uninstall-1")
	fc.waitSend("MessageUninstallGame")
	fc.event("r1", "MessageConfirmUninstallGame", map[string]any{"myGameId": 635, "myUplayId": 46})
	conf := fc.waitSend("MessageUninstallGameConfirmed")
	if payloadNum(conf, "myUplayId") != 46 || payloadNum(conf, "myGameId") != 635 {
		t.Fatalf("confirmation = %+v, want uplay id 46 and game 635", conf.Payload)
	}
	fc.event("r1", "MessageGameUninstalled", map[string]any{"myGameId": 635, "myUplayId": 46})
	fc.waitSend("MessageShutdown")
	plantInstalls(t, prefix, map[string]string{})
	fc.state("r1", "closed", "uninstall-1")
	fc.waitJobNote("job.done", "uninstall-1")
}

// A launch sends MessagePlayGame and follows the game from the client's
// play messages alone (no process check, no find): launching on
// MessagePlayStart, running on MessagePlaySessionStarted, idle on
// MessagePlaySessionEnded. The client shuts down on MessagePlayEnd, and the
// run waits when the client refuses because a game still runs: never a stop
// while a game runs.
func TestStage1LaunchAndShutdown(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	var spec struct {
		Exe       string   `json:"exe"`
		Args      []string `json:"args"`
		Isolation *struct {
			Network string `json:"network"`
			Wine    string `json:"wine"`
		} `json:"isolation"`
		Find json.RawMessage `json:"find"`
	}
	call(t, sess, "game.launchSpec", map[string]any{"id": "635", "preview": false}, &spec)
	if spec.Exe != hideExe || !slices.Equal(spec.Args, hiddenArgs) || spec.Isolation == nil ||
		spec.Isolation.Network != "private" || spec.Isolation.Wine != "plain" || spec.Find != nil {
		t.Fatalf("launch spec = %+v, want the isolated upc.exe on plain Wine, with no find", spec)
	}
	reg, _ := os.ReadFile(filepath.Join(prefix, "user.reg"))
	if !strings.Contains(string(reg), `[Software\\Wine\\DllOverrides]`) ||
		!strings.Contains(string(reg), `"dxgi"="native,builtin"`) || strings.Contains(string(reg), `Game.exe`) {
		t.Errorf("user.reg lacks the prefix-wide DXVK overrides, or names the game:\n%s", reg)
	}
	since := time.Now().Unix()
	status := func() string {
		var st struct {
			State string `json:"state"`
			Label string `json:"label"`
		}
		call(t, sess, "game.clientStatus", map[string]any{"id": "635", "since": since}, &st)
		return st.State
	}
	if s := status(); s != "updating" {
		t.Errorf("clientStatus before the run = %q, want updating", s)
	}
	fc.login("r1", "")
	play := fc.waitSend("MessagePlayGame")
	want := map[string]any{"myGameId": 635.0, "myExeIndex": 0.0, "myExeArguments": "", "myLaunchSource": "SHELL", "myProtocolSource": "BETACLIENT"}
	for k, v := range want {
		if play.Payload[k] != v {
			t.Errorf("MessagePlayGame %s = %v, want %v", k, play.Payload[k], v)
		}
	}
	// The game's state is the client's word: no game process runs here, and
	// the game still counts as running until the client says it ended.
	fc.event("r1", "MessagePlayStart", map[string]any{"myGameId": 635})
	waitFor(t, "clientStatus launching", 10*time.Second, func() bool { return status() == "launching" })
	if _, label := launchStatus(t, sess); label != "Starting Game in Ubisoft Connect" {
		t.Errorf("launching label = %q, want the game's title, not its number", label)
	}
	fc.event("r1", "MessagePlaySessionStarted", map[string]any{"myGameId": 635})
	waitFor(t, "clientStatus running", 10*time.Second, func() bool { return status() == "running" })
	time.Sleep(500 * time.Millisecond)
	if s := status(); s != "running" || fc.sendCount("MessageShutdown") != 0 {
		t.Fatalf("status %q, %d shutdowns while the client says the game runs", s, fc.sendCount("MessageShutdown"))
	}
	fc.event("r1", "MessagePlaySessionEnded", map[string]any{"myGameId": 635})
	waitFor(t, "clientStatus idle", 10*time.Second, func() bool { return status() == "idle" })
	time.Sleep(300 * time.Millisecond)
	if fc.sendCount("MessageShutdown") != 0 {
		t.Fatal("the client was asked to quit before its play ended (cloud saves sync then)")
	}
	fc.event("r1", "MessagePlayEnd", map[string]any{"myGameId": 635})
	fc.waitSend("MessageShutdown")
	fc.event("r1", "MessageShutdownFailedGameRunning", nil)
	time.Sleep(2500 * time.Millisecond) // past the shutdown timeout
	if _, stops := fc.counts(); stops != 0 {
		t.Fatal("the run was stopped while the client says a game runs")
	}
	fc.event("r1", "MessagePlayEnd", map[string]any{"myGameId": 635})
	fc.waitSend("MessageShutdown")
	fc.state("r1", "closed", "")
	time.Sleep(200 * time.Millisecond)
	if _, stops := fc.counts(); stops != 0 {
		t.Fatal("a client that quit was stopped")
	}
}

// launchStatus asks the plugin for game 635's launch.
func launchStatus(t *testing.T, sess *plugtest.Session) (state, label string) {
	t.Helper()
	var st struct {
		State string `json:"state"`
		Label string `json:"label"`
	}
	call(t, sess, "game.clientStatus", map[string]any{"id": "635", "since": 0}, &st)
	return st.State, st.Label
}

// A launch never leaves the client idle: a game that gets no session, or
// whose session ends with no MessagePlayEnd, has the client asked to quit
// after a while. The client's refusal keeps it (a game runs after all), and
// one that says nothing is stopped.
func TestStage1LaunchWithNoGameQuits(t *testing.T) {
	start := func(t *testing.T) (*plugtest.Session, *fakeCore) {
		sess, fc, prefix := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_T_GAME": "0.6", "PLATYPUS_UBISOFT_T_SHUTDOWN": "0.6"})
		plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
		call(t, sess, "game.launchSpec", map[string]any{"id": "635"}, nil)
		fc.login("r1", "")
		fc.waitSend("MessagePlayGame")
		fc.event("r1", "MessagePlayStart", map[string]any{"myGameId": 635})
		return sess, fc
	}
	t.Run("no session", func(t *testing.T) {
		sess, fc := start(t)
		fc.waitSend("MessageShutdown")
		// Why is known before the run ends: the core reads it then.
		if state, label := launchStatus(t, sess); state != "idle" || !strings.Contains(label, "didn't start the game") {
			t.Errorf("status = %s %q, want idle with what never came", state, label)
		}
		fc.state("r1", "closed", "")
		time.Sleep(200 * time.Millisecond)
		if state, label := launchStatus(t, sess); state != "idle" || !strings.Contains(label, "didn't start the game") {
			t.Errorf("status after the run = %s %q, want idle with what never came", state, label)
		}
		if _, stops := fc.counts(); stops != 0 {
			t.Errorf("a client that quit was stopped")
		}
	})
	// The game went before it had a session, with or without its client:
	// the launch says so, not that the client closed.
	for _, end := range []string{"the client says so", "the client goes too"} {
		t.Run("game closed at startup, "+end, func(t *testing.T) {
			sess, fc := start(t)
			if end == "the client says so" {
				fc.event("r1", "MessagePlayEnd", map[string]any{"myGameId": 635})
				fc.waitSend("MessageShutdown")
			}
			fc.state("r1", "closed", "")
			waitFor(t, "why the launch failed", 5*time.Second, func() bool {
				state, label := launchStatus(t, sess)
				return state == "idle" && strings.Contains(label, "game closed or crashed")
			})
		})
	}
	t.Run("client says nothing", func(t *testing.T) {
		_, fc := start(t)
		fc.waitSend("MessageShutdown")
		waitFor(t, "the core to stop the client", 5*time.Second, func() bool { _, stops := fc.counts(); return stops == 1 })
	})
	t.Run("not even the core ends it", func(t *testing.T) {
		sess, fc := start(t)
		fc.mu.Lock()
		fc.stuck = true
		fc.mu.Unlock()
		waitFor(t, "the core's stop", 5*time.Second, func() bool { _, stops := fc.counts(); return stops == 1 })
		time.Sleep(time.Second) // past the wait for the run to close
		if state, label := launchStatus(t, sess); state != "idle" || !strings.Contains(label, "didn't start the game") {
			t.Errorf("status = %s %q, want idle with what never came: no game runs", state, label)
		}
		waitFor(t, "the stuck run", 5*time.Second, func() bool {
			var raw json.RawMessage
			err := sess.Call("game.launchSpec", map[string]any{"id": "635"}, &raw)
			return err != nil && strings.Contains(err.Error(), "doesn't stop")
		})
		startsRefused(t, sess, "doesn't stop")
	})
	t.Run("a game runs after all", func(t *testing.T) {
		sess, fc := start(t)
		fc.waitSend("MessageShutdown")
		fc.event("r1", "MessageShutdownFailedGameRunning", nil)
		waitFor(t, "clientStatus running", 5*time.Second, func() bool { state, _ := launchStatus(t, sess); return state == "running" })
		// Asked again later, until the client agrees.
		fc.waitSend("MessageShutdown")
		if _, stops := fc.counts(); stops != 0 {
			t.Fatal("the run was stopped while the client says a game runs")
		}
		fc.state("r1", "closed", "")
		waitFor(t, "clientStatus idle", 5*time.Second, func() bool { state, _ := launchStatus(t, sess); return state == "idle" })
	})
	t.Run("session ended, no play end", func(t *testing.T) {
		_, fc := start(t)
		fc.event("r1", "MessagePlaySessionStarted", map[string]any{"myGameId": 635})
		time.Sleep(time.Second)
		if n := fc.sendCount("MessageShutdown"); n != 0 {
			t.Fatal("the client was asked to quit while the game runs")
		}
		// A launcher handing over to the game: a new session goes on.
		fc.event("r1", "MessagePlaySessionEnded", map[string]any{"myGameId": 635})
		fc.event("r1", "MessagePlaySessionStarted", map[string]any{"myGameId": 635})
		time.Sleep(time.Second)
		if n := fc.sendCount("MessageShutdown"); n != 0 {
			t.Fatal("the client was asked to quit during the game's second session")
		}
		fc.event("r1", "MessagePlaySessionEnded", map[string]any{"myGameId": 635})
		fc.waitSend("MessageShutdown")
		waitFor(t, "the core to stop the client", 5*time.Second, func() bool { _, stops := fc.counts(); return stops == 1 })
	})
	// A refusal before the game's session doesn't outlive it: once the
	// session ended with no play end and the client stays silent, the run
	// is stopped as above.
	t.Run("refused, then the session ended", func(t *testing.T) {
		_, fc := start(t)
		fc.waitSend("MessageShutdown")
		fc.event("r1", "MessageShutdownFailedGameRunning", nil)
		fc.event("r1", "MessagePlaySessionStarted", map[string]any{"myGameId": 635})
		time.Sleep(300 * time.Millisecond)
		fc.event("r1", "MessagePlaySessionEnded", map[string]any{"myGameId": 635})
		waitFor(t, "the core to stop the client", 10*time.Second, func() bool { _, stops := fc.counts(); return stops == 1 })
	})
	// Another game's session ending doesn't lift a refusal about a game the
	// run never tracked.
	t.Run("refused, another game's session ended", func(t *testing.T) {
		_, fc := start(t)
		fc.waitSend("MessageShutdown")
		fc.event("r1", "MessageShutdownFailedGameRunning", nil)
		fc.event("r1", "MessagePlaySessionEnded", map[string]any{"myGameId": 999})
		waitFor(t, "the client asked again", 10*time.Second, func() bool { return fc.sendCount("MessageShutdown") >= 2 })
		time.Sleep(time.Second) // past its shutdown timeout
		if _, stops := fc.counts(); stops != 0 {
			t.Fatal("the run was stopped while the client says a game runs")
		}
		fc.state("r1", "closed", "")
	})
}

// A client that exits by itself may have handed over to its updater
// ("finishing"): from then on no timer of the plugin counts. It asks for no
// stop, doesn't call the session expired, and ends the job once the run
// closed.
func TestStage1ClientLeavesItsUpdater(t *testing.T) {
	short := map[string]string{"PLATYPUS_UBISOFT_T_ATTACH": "0.5", "PLATYPUS_UBISOFT_T_LOGIN": "0.5", "PLATYPUS_UBISOFT_T_SHUTDOWN": "0.5"}
	for _, tc := range []struct {
		name string
		upTo func(fc *fakeCore, prefix string) // where the client is when it exits
		want string                            // the job's error, "" for done
	}{
		{"before its DevTools", func(fc *fakeCore, _ string) { fc.state("r1", "started", "up-1") }, "closed before it finished"},
		{"during the sign-in", func(fc *fakeCore, _ string) {
			fc.state("r1", "started", "up-1")
			fc.state("r1", "attached", "up-1")
		}, "closed before it finished"},
		{"asked to quit", func(fc *fakeCore, prefix string) {
			fc.login("r1", "up-1")
			fc.waitSend("MessageUninstallGame")
			fc.event("r1", "MessageConfirmUninstallGame", map[string]any{"myGameId": 635, "myUplayId": 46})
			fc.waitSend("MessageUninstallGameConfirmed")
			plantInstalls(fc.t, prefix, map[string]string{})
			fc.event("r1", "MessageGameUninstalled", map[string]any{"myGameId": 635, "myUplayId": 46})
			fc.waitSend("MessageShutdown")
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, fc, prefix := stage1Start(t, short)
			plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
			call(t, sess, "game.uninstall", map[string]any{"id": "635", "jobId": "up-1"}, nil)
			tc.upTo(fc, prefix)
			asked := fc.sendCount("MessageShutdown")
			fc.state("r1", "finishing", "up-1")
			time.Sleep(1500 * time.Millisecond) // past every timer
			if _, stops := fc.counts(); stops != 0 || fc.sendCount("MessageShutdown") != asked {
				t.Fatalf("%d stops, sends %v while the client's updater runs", stops, fc.sendNames())
			}
			if n := len(fc.jobNotes("job.failed", "up-1")) + len(fc.jobNotes("job.done", "up-1")); n != 0 {
				t.Fatal("the job ended before the run did")
			}
			fc.state("r1", "closed", "up-1")
			if tc.want == "" {
				fc.waitJobNote("job.done", "up-1")
			} else if msg := fc.jobError("up-1"); !strings.Contains(msg, tc.want) {
				t.Fatalf("job error = %q, want %q", msg, tc.want)
			}
		})
	}
}

// startsRefused checks every start is refused with want in its message.
func startsRefused(t *testing.T, sess *plugtest.Session, want string) {
	t.Helper()
	for method, params := range map[string]map[string]any{
		"game.launchSpec": {"id": "635"},
		"game.install":    {"id": "111", "jobId": "open-1"},
		"game.uninstall":  {"id": "635", "jobId": "open-2"},
	} {
		var raw json.RawMessage
		if err := sess.Call(method, params, &raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s = %s, %v; want an error with %q", method, raw, err, want)
		}
	}
}

// visibleRefused checks what starts the visible client is refused too, with
// want in the message: an update, and the card's Open as "unavailable right
// now" (the client still reads as set up).
func visibleRefused(t *testing.T, sess *plugtest.Session, prefix, want string) {
	t.Helper()
	for method, tc := range map[string]struct {
		code   int
		params map[string]any
	}{
		"client.openSpec": {-32002, map[string]any{"prefix": prefix}},
		"game.update":     {-32000, map[string]any{"id": "635", "jobId": "open-3"}},
	} {
		err := sess.Call(method, tc.params, nil)
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != tc.code || !strings.Contains(rpcErr.Message, want) {
			t.Errorf("%s: %v; want %d with %q", method, err, tc.code, want)
		}
	}
}

// A hidden run refuses every start until it closed, though no client
// process shows (none does here), even while its updater has upc.exe out of
// the way. The message says what to do: stop the game or the job the run is
// at, or wait for what it finishes.
func TestStage1HiddenRunHoldsStarts(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	if err := sess.Notify("locale.changed", map[string]string{"locale": "fr-FR"}); err != nil {
		t.Fatal(err)
	}
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	const game, job, finishing = "Un jeu est en cours via Ubisoft Connect", "travaille sur un jeu", "termine encore sa session précédente"

	call(t, sess, "game.launchSpec", map[string]any{"id": "635"}, nil)
	fc.login("r1", "")
	fc.waitSend("MessagePlayGame")
	fc.event("r1", "MessagePlayStart", map[string]any{"myGameId": 635})
	fc.event("r1", "MessagePlaySessionStarted", map[string]any{"myGameId": 635})
	waitFor(t, "clientStatus running", 5*time.Second, func() bool { state, _ := launchStatus(t, sess); return state == "running" })
	startsRefused(t, sess, game)
	visibleRefused(t, sess, prefix, game)
	// The game is over, its saves sync: nothing to stop any more.
	fc.event("r1", "MessagePlaySessionEnded", map[string]any{"myGameId": 635})
	waitFor(t, "clientStatus idle", 5*time.Second, func() bool { state, _ := launchStatus(t, sess); return state == "idle" })
	startsRefused(t, sess, finishing)
	visibleRefused(t, sess, prefix, "jusqu'à quelques minutes")
	fc.event("r1", "MessagePlayEnd", map[string]any{"myGameId": 635})
	fc.waitSend("MessageShutdown")
	fc.state("r1", "finishing", "")
	upc := filepath.Join(prefix, "drive_c", "Program Files (x86)", "Ubisoft", "Ubisoft Game Launcher", "upc.exe")
	if err := os.Rename(upc, upc+".old"); err != nil {
		t.Fatal(err)
	}
	startsRefused(t, sess, finishing)
	if err := os.Rename(upc+".old", upc); err != nil {
		t.Fatal(err)
	}
	fc.state("r1", "closed", "")

	var ans plugins.InstallAnswer
	call(t, sess, "game.uninstall", map[string]any{"id": "635", "jobId": "hold-1"}, &ans)
	wantStage1Run(t, ans)
	fc.login("r2", "hold-1")
	fc.waitSend("MessageUninstallGame")
	startsRefused(t, sess, job)
	visibleRefused(t, sess, prefix, job)
	// Canceled: the plugin has the run stopped, which takes a moment.
	fc.mu.Lock()
	fc.stuck = true
	fc.mu.Unlock()
	call(t, sess, "job.cancel", map[string]any{"jobId": "hold-1"}, nil)
	waitFor(t, "the canceled job to let go", 5*time.Second, func() bool {
		err := sess.Call("game.launchSpec", map[string]any{"id": "635"}, nil)
		return err != nil && !strings.Contains(err.Error(), job)
	})
	startsRefused(t, sess, finishing)
	fc.state("r2", "closed", "hold-1")
	call(t, sess, "client.openSpec", map[string]any{"prefix": prefix}, nil)
	call(t, sess, "game.launchSpec", map[string]any{"id": "635"}, nil)
}

// A call the client left unanswered because it exited reads as the client
// having closed, not as a client that doesn't answer, once the run closed.
func TestStage1ClientLeavesDuringACall(t *testing.T) {
	const want = "s'est fermé avant d'avoir terminé"
	start := func(t *testing.T, on string) (*plugtest.Session, *fakeCore) {
		sess, fc, prefix := stage1Start(t, nil)
		if err := sess.Notify("locale.changed", map[string]string{"locale": "fr-FR"}); err != nil {
			t.Fatal(err)
		}
		plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
		fc.mu.Lock()
		fc.leaves = on
		fc.mu.Unlock()
		return sess, fc
	}
	t.Run("job", func(t *testing.T) {
		sess, fc := start(t, "MessageUninstallGame")
		call(t, sess, "game.uninstall", map[string]any{"id": "635", "jobId": "left-1"}, nil)
		fc.login("r1", "left-1")
		fc.waitSend("MessageUninstallGame")
		time.Sleep(300 * time.Millisecond)
		if n := len(fc.jobNotes("job.failed", "left-1")); n != 0 {
			t.Fatal("the job ended before the run did")
		}
		fc.state("r1", "closed", "left-1")
		if msg := fc.jobError("left-1"); !strings.Contains(msg, want) {
			t.Fatalf("job error = %q, want %q", msg, want)
		}
	})
	for _, on := range []string{"MessagePlayGame", ""} {
		t.Run("launch, exits on "+on, func(t *testing.T) {
			sess, fc := start(t, on)
			call(t, sess, "game.launchSpec", map[string]any{"id": "635"}, nil)
			fc.login("r1", "")
			fc.waitSend("MessagePlayGame")
			if on == "" {
				fc.state("r1", "finishing", "") // while it waits for the game
			}
			fc.state("r1", "closed", "")
			waitFor(t, "why the launch ended", 5*time.Second, func() bool {
				state, label := launchStatus(t, sess)
				return state == "idle" && strings.Contains(label, want)
			})
			if n := fc.sendCount("MessageShutdown"); n != 0 {
				t.Errorf("MessageShutdown sent %d times to a client that was gone", n)
			}
		})
	}
}

// An uninstall the client finished is done only once the client quit: with
// a game running it waits for the game, and a client nothing stops fails it.
func TestStage1JobWaitsForTheClientToQuit(t *testing.T) {
	uninstalled := func(t *testing.T, extra ...string) *fakeCore {
		env := map[string]string{"PLATYPUS_UBISOFT_T_SHUTDOWN": "0.5"}
		for i := 0; i+1 < len(extra); i += 2 {
			env[extra[i]] = extra[i+1]
		}
		sess, fc, prefix := stage1Start(t, env)
		plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
		call(t, sess, "game.uninstall", map[string]any{"id": "635", "jobId": "quit-1"}, nil)
		fc.login("r1", "quit-1")
		fc.waitSend("MessageUninstallGame")
		fc.event("r1", "MessageConfirmUninstallGame", map[string]any{"myGameId": 635, "myUplayId": 46})
		fc.waitSend("MessageUninstallGameConfirmed")
		plantInstalls(t, prefix, map[string]string{})
		fc.mu.Lock()
		fc.stuck = true
		fc.mu.Unlock()
		fc.event("r1", "MessageGameUninstalled", map[string]any{"myGameId": 635, "myUplayId": 46})
		fc.waitSend("MessageShutdown")
		return fc
	}
	t.Run("nothing stops it", func(t *testing.T) {
		fc := uninstalled(t)
		if msg := fc.jobError("quit-1"); !strings.Contains(msg, "hidden client doesn't stop") {
			t.Errorf("job error = %q, want the client that doesn't stop", msg)
		}
		if n := len(fc.jobNotes("job.done", "quit-1")); n != 0 {
			t.Error("the job is done with its client still up")
		}
	})
	t.Run("a game runs", func(t *testing.T) {
		fc := uninstalled(t)
		fc.event("r1", "MessageShutdownFailedGameRunning", nil)
		time.Sleep(time.Second) // past the shutdown timeout
		if n := len(fc.jobNotes("job.done", "quit-1")) + len(fc.jobNotes("job.failed", "quit-1")); n != 0 {
			t.Fatal("the job ended with its client still up")
		}
		fc.event("r1", "MessagePlayEnd", map[string]any{"myGameId": 111})
		fc.waitSend("MessageShutdown")
		fc.state("r1", "closed", "quit-1")
		fc.waitJobNote("job.done", "quit-1")
		if _, stops := fc.counts(); stops != 0 {
			t.Error("the run was stopped while the client says a game runs")
		}
	})
	// The client said a game runs, with no session seen: asked again once
	// the game bound passed, its silence never turns into a stop.
	t.Run("a game runs past the game bound", func(t *testing.T) {
		fc := uninstalled(t, "PLATYPUS_UBISOFT_T_GAME", "1")
		fc.event("r1", "MessageShutdownFailedGameRunning", nil)
		waitFor(t, "the second MessageShutdown", 10*time.Second, func() bool { return fc.sendCount("MessageShutdown") >= 2 })
		time.Sleep(time.Second) // past its shutdown timeout
		if _, stops := fc.counts(); stops != 0 {
			t.Fatal("the run was stopped while the client says a game runs")
		}
		if n := len(fc.jobNotes("job.done", "quit-1")) + len(fc.jobNotes("job.failed", "quit-1")); n != 0 {
			t.Fatal("the job ended with its client still up")
		}
		fc.event("r1", "MessagePlayEnd", map[string]any{"myGameId": 111})
		fc.state("r1", "closed", "quit-1")
		fc.waitJobNote("job.done", "quit-1")
	})
}

// While the client still runs, a start is refused with what to do about it:
// quit the visible one, wait for the last hidden run. Never the catalogue
// error of the visible path (the client's caches are encrypted here), and
// never a second client.
func TestStage1ClientStillRuns(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	if err := sess.Notify("locale.changed", map[string]string{"locale": "fr-FR"}); err != nil {
		t.Fatal(err)
	}
	encryptCaches(t, sess, prefix)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	cmd := exec.Command("bash", "-c", "exec -a upc.exe sleep 30")
	cmd.Env = append(os.Environ(), "WINEPREFIX="+prefix)
	if err := cmd.Start(); err != nil {
		t.Skipf("can't spawn the fake client: %v", err)
	}
	quit := func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
	t.Cleanup(quit)
	time.Sleep(200 * time.Millisecond) // bash becomes the client
	startsRefused(t, sess, "Ubisoft Connect est ouvert : quittez-le (depuis son icône dans la zone de notification aussi)")

	fc.state("r1", "started", "") // a hidden run, not over yet
	waitFor(t, "the hidden run", 5*time.Second, func() bool {
		return strings.Contains(strings.Join(fc.logs(), "\n"), "stage 1 run r1")
	})
	startsRefused(t, sess, "termine encore sa session précédente")
	fc.state("r1", "closed", "")

	// Gone: the next start runs, with no stale process list in the way.
	quit()
	var spec struct {
		Exe string `json:"exe"`
	}
	call(t, sess, "game.launchSpec", map[string]any{"id": "635"}, &spec)
	if spec.Exe != hideExe {
		t.Fatalf("launch spec = %+v, want the isolated client", spec)
	}
}

// The core's launch time is taken once its run started, which can be well
// after launchSpec (a slow wrap or namespace start): the launch's status
// still answers, counted from the run that claimed it.
func TestStage1StatusAfterASlowStart(t *testing.T) {
	testenv.RequireSlow(t)
	sess, fc, prefix := stage1Start(t, nil)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	call(t, sess, "game.launchSpec", map[string]any{"id": "635", "preview": false}, nil)
	time.Sleep(6 * time.Second) // past the status's 5 s slack
	fc.login("r1", "")
	fc.waitSend("MessagePlayGame")
	since := time.Now().Unix()
	fc.event("r1", "MessagePlaySessionStarted", map[string]any{"myGameId": 635})
	waitFor(t, "clientStatus running", 10*time.Second, func() bool {
		var got struct {
			State string `json:"state"`
		}
		call(t, sess, "game.clientStatus", map[string]any{"id": "635", "since": since}, &got)
		return got.State == "running"
	})
}

// A stage-1 launch needs no game exe name: a game the client's registry
// lists as installed launches though the catalogue names no exe; one it
// doesn't list is refused.
func TestStage1LaunchWithoutExeName(t *testing.T) {
	sess, _, prefix := stage1Start(t, nil)
	wantCode(t, sess, "game.launchSpec", map[string]any{"id": "635", "preview": true}, -32000)
	plantCaches(t, prefix, [][]byte{configRecord(635, 0, gameYAML("Game", ""))}, 635)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	var spec struct {
		Exe  string   `json:"exe"`
		Args []string `json:"args"`
	}
	// The preview can be copied into a terminal: it never opens the
	// client's DevTools port there.
	call(t, sess, "game.launchSpec", map[string]any{"id": "635", "preview": true}, &spec)
	if spec.Exe != upcExe || !slices.Equal(spec.Args, stage1Args[:1]) {
		t.Fatalf("launch spec = %+v, want upc.exe with no DevTools flag", spec)
	}
}

// The client closing in the middle of an install fails the job with a
// readable message; nothing is sent to the closed run.
func TestStage1ClientExitsMidInstall(t *testing.T) {
	sess, fc, _ := stage1Start(t, nil)
	var ans plugins.InstallAnswer
	call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-4"}, &ans)
	fc.login("r1", "install-4")
	fc.waitSend("MessageDownloadGame")
	fc.state("r1", "closed", "install-4")
	if msg := fc.jobError("install-4"); !strings.Contains(msg, "closed before it finished") {
		t.Fatalf("job error = %q, want the client-closed message", msg)
	}
	if n := fc.sendCount("MessageShutdown"); n != 0 {
		t.Errorf("MessageShutdown sent %d times to a closed run", n)
	}
}

// A bridge call the core never answers, and a step the client never
// answers, each end the job after their timeout, naming what didn't come.
func TestStage1Timeouts(t *testing.T) {
	t.Run("call", func(t *testing.T) {
		sess, fc, _ := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_T_CALL": "0.5", "PLATYPUS_UBISOFT_T_GRACE": "0.5"})
		fc.mu.Lock()
		fc.silent["MessageDownloadGame"] = true
		fc.mu.Unlock()
		var ans plugins.InstallAnswer
		call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-5"}, &ans)
		fc.login("r1", "install-5")
		if msg := fc.jobError("install-5"); !strings.Contains(msg, "isn't answering: try again (it stalled at: MessageDownloadGame)") {
			t.Fatalf("job error = %q, want the call timeout", msg)
		}
		if fc.sendCount("MessageShutdown") != 1 {
			t.Errorf("sends = %v, want one MessageShutdown", fc.sendNames())
		}
	})
	t.Run("step", func(t *testing.T) {
		sess, fc, _ := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_T_STEP": "0.5"})
		var ans plugins.InstallAnswer
		call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-6"}, &ans)
		fc.login("r1", "install-6")
		fc.waitSend("MessageDownloadGame")
		fc.waitSend("MessageShutdown")
		fc.state("r1", "closed", "install-6")
		if msg := fc.jobError("install-6"); !strings.Contains(msg, "(it stalled at: MessageDownloadSetupLanguageRequired)") {
			t.Fatalf("job error = %q, want the step timeout", msg)
		}
	})
}

// Without isolation (user namespaces off, an older core, an unprepared
// prefix) the plugin keeps today's visible client commands, says why in
// one log line, and never sends the DevTools flag.
func TestStage1Fallback(t *testing.T) {
	legacyInstall := func(t *testing.T, sess *plugtest.Session, jobID string) {
		t.Helper()
		var raw json.RawMessage
		call(t, sess, "game.install", map[string]any{"id": "635", "jobId": jobID}, &raw)
		if strings.Contains(string(raw), "upc_enable_dev_ui_tools") || strings.Contains(string(raw), "isolation") {
			t.Fatalf("game.install = %s, want no isolation and no DevTools flag", raw)
		}
		var ans clientRunAnswer
		_ = json.Unmarshal(raw, &ans)
		if !slices.Equal(ans.ClientRun.Args, []string{"uplay://install/635"}) {
			t.Fatalf("game.install = %s, want the visible uplay:// command", raw)
		}
		call(t, sess, "job.cancel", map[string]any{"jobId": jobID}, nil)
	}
	wantLog := func(t *testing.T, fc *fakeCore, why string) {
		t.Helper()
		waitFor(t, "the fallback log line", 5*time.Second, func() bool {
			return slices.ContainsFunc(fc.logs(), func(l string) bool {
				return strings.Contains(l, "stage 1 off") && strings.Contains(l, why)
			})
		})
	}

	t.Run("user namespaces off", func(t *testing.T) {
		procSys := t.TempDir()
		os.MkdirAll(filepath.Join(procSys, "user"), 0o755)
		os.WriteFile(filepath.Join(procSys, "user", "max_user_namespaces"), []byte("0\n"), 0o644)
		sess, fc, prefix := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_PROC_SYS": procSys})
		legacyInstall(t, sess, "fb-1")
		wantLog(t, fc, "the system blocks the isolation Platypus needs")
		plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
		var raw json.RawMessage
		call(t, sess, "game.launchSpec", map[string]any{"id": "635"}, &raw)
		if strings.Contains(string(raw), "upc_enable_dev_ui_tools") || strings.Contains(string(raw), "isolation") ||
			!strings.Contains(string(raw), "uplay://launch/635/0") {
			t.Fatalf("launchSpec = %s, want the visible uplay:// launch", raw)
		}
		reg, _ := os.ReadFile(filepath.Join(prefix, "user.reg"))
		if string(reg) != stage1UserReg {
			t.Error("the fallback edited user.reg")
		}
	})
	t.Run("older core", func(t *testing.T) {
		sess, fc, _ := stage1Start(t, nil)
		var init struct {
			Protocol string `json:"protocol"`
		}
		call(t, sess, "initialize", map[string]any{"api": 1, "protocols": []string{"1.20", "1.23", "1.25"}}, &init)
		legacyInstall(t, sess, "fb-2")
		wantLog(t, fc, "older protocol")
	})
	t.Run("no user.reg yet", func(t *testing.T) {
		sess, fc, prefix := stage1Start(t, nil)
		os.Remove(filepath.Join(prefix, "user.reg"))
		legacyInstall(t, sess, "fb-3")
		wantLog(t, fc, "no user.reg")
	})
}

// encryptCaches swaps the prefix's plaintext caches for the 2026 .vdat
// container: the library can't be read from disk.
func encryptCaches(t *testing.T, sess *plugtest.Session, prefix string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(cacheDir(prefix), "cache")); err != nil {
		t.Fatal(err)
	}
	plantEncryptedCache(t, prefix)
	wantCode(t, sess, "library.list", nil, -32002)
}

// keptFile is the library the plugin keeps in its data folder.
func keptFile(sess *plugtest.Session) string {
	return filepath.Join(filepath.Dir(filepath.Dir(sess.Log)), "data", id, "library.json")
}

// gameStates is a QueryResultGetConnectGameStateInfo payload as the
// observer passes it (synthetic titles and folders).
var gameStates = map[string]any{"myGamesMap": map[string]any{
	"111": map[string]any{"myName": "Prince of Persia: The Sands of Time™", "myState": 3,
		"myInstallationFolder": `C:\Games\PoP`, "myExecutableList": []any{
			map[string]any{"myIndex": 2, "myDescription": "Prince of Persia Sands of Time"},
			map[string]any{"myIndex": 3, "myDescription": "Safe mode"}}},
	"635": map[string]any{"myName": "Assassin's Creed® III", "myState": 1, "myInstallationFolder": ""},
	"x":   map[string]any{"myName": "not a game id", "myState": 1},
}}

func listGames(t *testing.T, sess *plugtest.Session) string {
	t.Helper()
	var lib struct {
		Games json.RawMessage `json:"games"`
	}
	call(t, sess, "library.list", nil, &lib)
	return string(lib.Games)
}

// A run no job or launch claims refreshes the library: after the login it
// asks QueryGetConnectGameStateInfo, keeps the answer (catalogue data and
// install state only) and asks the client to quit. library.list answers
// from it while the client's own caches are encrypted.
func TestStage1RefreshRunKeepsTheLibrary(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	fc.manual()
	encryptCaches(t, sess, prefix)
	fc.login("r1", "")
	fc.waitSend("QueryGetConnectGameStateInfo")
	if fc.sendCount("MessageShutdown") != 0 {
		t.Fatal("the refresh run quit before the client answered its library")
	}
	fc.event("r1", "QueryResultGetConnectGameStateInfo", gameStates)
	fc.waitSend("MessageShutdown")
	fc.state("r1", "closed", "")

	got, err := os.ReadFile(keptFile(sess))
	var kept struct {
		RefreshedAt int64 `json:"refreshedAt"`
	}
	_ = json.Unmarshal(got, &kept)
	if since := time.Now().Unix() - kept.RefreshedAt; since < 0 || since > 60 {
		t.Errorf("refreshedAt = %d, want now", kept.RefreshedAt)
	}
	want := `{
  "prefix": ` + mustJSON(t, prefix) + `,
  "refreshedAt": ` + mustJSON(t, kept.RefreshedAt) + `,
  "games": [
    {
      "id": "635",
      "title": "Assassin's Creed® III",
      "state": 1
    },
    {
      "id": "111",
      "title": "Prince of Persia: The Sands of Time™",
      "state": 3,
      "installDir": "C:\\Games\\PoP",
      "exes": [
        {
          "index": 2,
          "name": "Prince of Persia Sands of Time"
        },
        {
          "index": 3,
          "name": "Safe mode"
        }
      ]
    }
  ]
}
`
	if err != nil || string(got) != want {
		t.Fatalf("kept library = %s (%v), want:\n%s", got, err, want)
	}
	pop := filepath.Join(prefix, "drive_c", "Games", "PoP")
	wantList := `[{"id":"635","title":"Assassin's Creed® III","installed":false,"installable":true,"clientLaunch":true},` +
		`{"id":"111","title":"Prince of Persia: The Sands of Time™","installed":true,"installable":true,"clientLaunch":true,"installPath":` + mustJSON(t, pop) + `}]`
	if got := listGames(t, sess); got != wantList {
		t.Fatalf("library.list = %s\nwant %s", got, wantList)
	}

	// An empty answer (a client not signed in yet) keeps the library.
	fc.login("r2", "")
	fc.waitSend("QueryGetConnectGameStateInfo")
	fc.event("r2", "QueryResultGetConnectGameStateInfo", map[string]any{"myGamesMap": map[string]any{}})
	fc.waitSend("MessageShutdown")
	fc.state("r2", "closed", "")
	if got := listGames(t, sess); got != wantList {
		t.Fatalf("library.list after an empty answer = %s", got)
	}
}

// A refresh whose sign-in fails asks the client to quit and keeps the
// plugin up: there is no job to fail.
func TestStage1RefreshRunNeedsLogin(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	encryptCaches(t, sess, prefix)
	fc.state("r1", "started", "")
	fc.state("r1", "attached", "")
	fc.event("r1", "QueryResultDeleteSecureStorageItem", nil)
	fc.waitSend("MessageShutdown")
	fc.state("r1", "closed", "")
	if fc.sendCount("QueryGetConnectGameStateInfo") != 0 {
		t.Fatal("the library was asked without a sign-in")
	}
	time.Sleep(300 * time.Millisecond)
	if logs := strings.Join(fc.logs(), "\n"); !strings.Contains(logs, "stopped (login)") || strings.Contains(logs, "panic") {
		t.Fatalf("the refresh didn't end cleanly:\n%s", logs)
	}
	wantCode(t, sess, "library.list", nil, -32002)
}

// The kept library follows the client: every run asks it again, a
// MessageGameStateUpdated push updates a game's install state, a game it
// reports installed launches though the install registry doesn't list it,
// and the launch picks the first executable the client lists.
func TestStage1KeptLibraryFollowsTheClient(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	fc.manual()
	encryptCaches(t, sess, prefix)
	fc.login("r1", "")
	fc.waitSend("QueryGetConnectGameStateInfo")
	fc.event("r1", "QueryResultGetConnectGameStateInfo", gameStates)
	fc.waitSend("MessageShutdown")
	fc.state("r1", "closed", "")

	call(t, sess, "game.launchSpec", map[string]any{"id": "111", "preview": false}, nil)
	fc.login("r2", "")
	fc.waitSend("QueryGetConnectGameStateInfo")
	if play := fc.waitSend("MessagePlayGame"); play.Payload["myExeIndex"] != 2.0 {
		t.Errorf("MessagePlayGame myExeIndex = %v, want 2 (the client's first executable)", play.Payload["myExeIndex"])
	}
	fc.event("r2", "MessageGameStateUpdated", map[string]any{"myGameId": 635, "myState": 3, "myInstallDir": `C:\Games\AC3`})
	fc.event("r2", "MessageGameStateUpdated", map[string]any{"myGameId": 111, "myState": 1})
	ac3 := filepath.Join(prefix, "drive_c", "Games", "AC3")
	want := `[{"id":"635","title":"Assassin's Creed® III","installed":true,"installable":true,"clientLaunch":true,"installPath":` + mustJSON(t, ac3) + `},` +
		`{"id":"111","title":"Prince of Persia: The Sands of Time™","installed":false,"installable":true,"clientLaunch":true}]`
	waitFor(t, "the pushed install states", 10*time.Second, func() bool { return listGames(t, sess) == want })
	fc.event("r2", "MessagePlayStart", map[string]any{"myGameId": 111})
	fc.event("r2", "MessagePlayEnd", map[string]any{"myGameId": 111})
	fc.waitSend("MessageShutdown")
	fc.state("r2", "closed", "")
	wantCode(t, sess, "game.launchSpec", map[string]any{"id": "111", "preview": true}, -32000)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// "Forcer l'arrêt" on a stage-1 launch: the core stops the isolated run, the
// game with it. The run closing ends the launch: its status goes idle, and the
// plugin sends the client nothing more (no shutdown, no second stop).
func TestStage1StopEndsTheLaunch(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	call(t, sess, "game.launchSpec", map[string]any{"id": "635", "preview": false}, nil)
	since := time.Now().Unix()
	status := func() string {
		var st struct {
			State string `json:"state"`
		}
		call(t, sess, "game.clientStatus", map[string]any{"id": "635", "since": since}, &st)
		return st.State
	}
	fc.login("r1", "")
	fc.waitSend("MessagePlayGame")
	fc.event("r1", "MessagePlayStart", map[string]any{"myGameId": 635})
	fc.event("r1", "MessagePlaySessionStarted", map[string]any{"myGameId": 635})
	waitFor(t, "clientStatus running", 10*time.Second, func() bool { return status() == "running" })
	fc.state("r1", "closed", "")
	waitFor(t, "clientStatus idle", 10*time.Second, func() bool { return status() == "idle" })
	time.Sleep(300 * time.Millisecond)
	if _, stops := fc.counts(); fc.sendCount("MessageShutdown") != 0 || stops != 0 {
		t.Fatalf("after the core stopped the run: %v, %d stops", fc.sendNames(), stops)
	}
}
