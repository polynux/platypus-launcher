package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The stage-1 driver (docs/research/ubisoft-light-client.md §3-§5). Each
// isolated client run the core starts (client.bridgeState "started") gets a
// mailbox and one goroutine that plays the run's script:
//
//   - wait for the DevTools ("attached");
//   - login: Ubisoft's hidden shell signs in from the saved session.
//     QueryResultPassAuthenticate {myIsSuccess: true} is the success;
//     a stored item deleted (QueryResultDeleteSecureStorageItem) before any
//     refreshed one was written back, a failed result, or Ubisoft's
//     password form (signInForm, the observer's) means the user has to sign
//     in again: the run stops and the job (or launch) says so. No result in
//     time, or a page that answers no ping any more, only means the client
//     stalled: the message says to try again;
//   - ~1.5 s later, swap ConnectView to the 2 KB bridge page, and ask the
//     client's library (QueryGetConnectGameStateInfo), kept when it comes;
//   - the job: install (MessageDownloadGame ... LicensesAccepted, the
//     licence shown in Platypus first), uninstall (MessageUninstallGame,
//     then ...Confirmed with both ids), update, check or repair
//     (update.go), launch (MessagePlayGame), or, for a library refresh
//     (protocol 1.27) or a run nothing claims, the library alone;
//   - MessageShutdown once the job is done: no idle client. A launch
//     shuts down on MessagePlayEnd, and waits when the client refuses
//     because a game still runs. A client that neither quits nor refuses
//     is stopped through the core, never while a game runs. A program that
//     never gets a session (a settings tool) is followed by its processes.
//
// A client that exits by itself, at any step, may have handed over to its
// updater ("finishing"): the script then only waits for the run to close.
//
// Bridge payloads hold tickets, session ids and emails: the observer
// (bridge/observer.js) passes only the fields the driver reads, and the
// driver logs message names, never payloads.

// Timeouts, in seconds (hooks for tests: PLATYPUS_UBISOFT_T_<NAME>).
var s1Defaults = map[string]float64{
	"ATTACH":   180,  // the client's DevTools come up
	"LOGIN":    90,   // the shell refreshing the saved session after attach
	"PING":     10,   // one ping of the page during the login, and the pause after it
	"FROZEN":   45,   // no ping answered for this long: the page is stuck
	"PASSAUTH": 240,  // QueryResultPassAuthenticate once it did (seen live: ~2 min)
	"SWAP":     1.5,  // delay between the login and the swap
	"STEP":     60,   // the client's reply to one install/uninstall/launch step
	"CALL":     15,   // one bridge call (the core's timeoutMs)
	"GRACE":    10,   // past CALL before the plugin gives up on the core's answer
	"SHUTDOWN": 30,   // MessageShutdown to the run closing
	"REPLY":    2,    // the client's word on a pause, its download queue or a setting, before the run goes on without it
	"TERMS":    1800, // the user reading the licence
	"ATONCE":   0.5,  // the core's answer for a licence accepted before, within TERMS
	"IDLE":     1800, // an install, uninstall, update or check with no news from the client
	"POLL":     10,   // pull QueryDownloadProgress when no push came for this long
	"DISK":     15,   // the install registry catching up after the run closed
	"GAME":     600,  // a launch with no game session (starting, or saves syncing after it) and no news
	"START":    180,  // a launch the client accepted, with no session, no program of the game's and no installer (seen live: 47 s at most)
	"PROGRAM":  1,    // between two looks at the game's processes while it has no session
	"GONE":     10,   // none of them left for this long (a launcher starting its game from a cold disk): an entry other than the default ended
	"INSTALL":  120,  // no install news for this long: the install is over, unsaid (seen live: 25 s from its first message to the game's launch)
}

func s1Timeout(name string) time.Duration {
	return seconds(envSeconds("PLATYPUS_UBISOFT_T_"+name, s1Defaults[name]))
}

// s1Event is one message the observer relayed.
type s1Event struct {
	Dir  string          `json:"d"`
	Name string          `json:"n"`
	P    json.RawMessage `json:"p"`
}

// field is one payload field as raw JSON (nil when absent).
func (e s1Event) field(name string) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(e.P, &m) != nil {
		return nil
	}
	return m[name]
}

// game is the payload's game id as text ("" when absent).
func (e s1Event) game() string {
	for _, key := range []string{"myGameId", "myId"} {
		if raw := bytes.TrimSpace(e.field(key)); len(raw) > 0 {
			return strings.Trim(string(raw), `"`)
		}
	}
	return ""
}

type s1Item struct {
	kind string // "event", "attached", "finishing", "closed", "terms", "cancel", "frozen"
	ev   s1Event
}

type s1Job struct {
	key      string          // the jobId's canonical JSON
	id       json.RawMessage // the jobId as sent
	app      string          // "" for a refresh
	action   string          // "install", "uninstall", "update", "verify", "repair" or "refresh"
	prefix   string
	at       time.Time
	run      *s1Run
	canceled bool
}

type s1Run struct {
	id     string
	job    *s1Job // a job on a game, or a library refresh
	launch string // the game of a launch
	choice string // the launch entry the user picked for it, if any
	prefix string

	mu     sync.Mutex
	queue  []s1Item
	done   bool // the driver returned: nothing reads the queue any more
	signal chan struct{}

	// finishing: the client exited by itself, and what it left still runs.
	finishing atomic.Bool
	// stuck: nothing ended the run, not even the core's stop.
	stuck atomic.Bool
	// held is what the log already said waits for this run (under s1's lock).
	held []string
	// refused: the client refused to quit because a game runs, until every
	// game it tracks ended (MessagePlayEnd), or a tracked session ended
	// with none left. No stop goes through then, whether or not a game
	// session was seen.
	refused bool

	closed bool
	// attached: the client's page is up and can be asked. ready: signed in
	// and past the page swap, so the run may steer the client.
	attached, ready bool
	// downloads are the client's unfinished downloads by game, with their
	// state, active the one it is at, and paused says its queue is. own is
	// the game this run's job downloads, fetching once it asked for it.
	downloads map[string]int
	active    string
	paused    bool
	queueRead bool // the client told its queue
	own       string
	fetching  bool
	steers    int
	// listed: the client answered its library since the page swap. hurried:
	// the run failed or was canceled, and waits only a moment for that.
	listed, hurried bool
	owed            int // library queries the client hasn't answered yet
	// updates is what this run learnt of games' updates (markUpdate), asked
	// the games whose auto-patch setting the client still has to confirm.
	updates map[string]bool
	asked   map[string]bool
	// checking: a check runs. report is what a verify job found.
	checking bool
	report   *verifyReport
	// told: the launch already says why it ended.
	told bool
	// frozen: the page answered no ping any more. It can't be asked to quit.
	frozen bool
	// signedIn: the sign-in succeeded, so the page wasn't stuck after all.
	signedIn bool
	// started: the client said it starts the launched game. launching: it is
	// at the game itself, past its updates and installers.
	started, launching bool
	// session: the launched game had a session, so the client tells its end.
	session bool
	// other: the user picked another launch entry than the default: it may be
	// a tool that never gets a session.
	other bool
	// running: the launch was reported running. The core takes any other
	// status for the game's end: only "idle" may follow.
	running bool
	// installing is the client's last word on the game's install scripts and
	// dependency installers, which can be in the game's folder and run before
	// the game ("" when none run), and installSeen when it came (zero again
	// once the client launches the game).
	installing  string
	installSeen time.Time
	// followed: with no session, a program from dir, the launched game's
	// folder, was seen running; program is its pid, and programSeen when one
	// last ran (zero once they ended).
	followed    bool
	dir         string
	program     string
	programSeen time.Time
	// playing holds the games between MessagePlayStart and MessagePlayEnd
	// (a key is enough: none left means every game ended), true while their
	// session runs.
	playing map[string]bool
}

type s1Launch struct {
	app, prefix, choice string
	at                  time.Time
}

// launchState is what clientStatus answers for a stage-1 launch, and when
// that launch was asked.
type launchState struct {
	status
	asked time.Time
}

type bridgeResult struct {
	CallID string          `json:"callId"`
	Value  json.RawMessage `json:"value"`
	Error  *rpcError       `json:"error"`
}

var s1 = struct {
	sync.Mutex
	jobs     map[string]*s1Job
	runs     map[string]*s1Run
	calls    map[string]chan bridgeResult
	launches []s1Launch
	status   map[string]launchState
	seq      int
}{
	jobs: map[string]*s1Job{}, runs: map[string]*s1Run{},
	calls: map[string]chan bridgeResult{}, status: map[string]launchState{},
}

// s1AddJob records a job or refresh answered with a stage-1 spec; its run
// claims it by jobId when the core starts the client.
func s1AddJob(key string, id json.RawMessage, app, action, prefix string) {
	s1.Lock()
	defer s1.Unlock()
	for k, j := range s1.jobs {
		if j.run == nil && time.Since(j.at) > time.Hour {
			delete(s1.jobs, k)
		}
	}
	s1.jobs[key] = &s1Job{key: key, id: id, app: app, action: action, prefix: prefix, at: time.Now()}
}

// s1AddLaunch records a launch answered with a stage-1 spec; the next run
// without a jobId claims the newest one.
func s1AddLaunch(app, prefix, choice string) {
	s1.Lock()
	defer s1.Unlock()
	kept := s1.launches[:0]
	for _, l := range s1.launches {
		if time.Since(l.at) < 10*time.Minute {
			kept = append(kept, l)
		}
	}
	s1.launches = append(kept, s1Launch{app: app, prefix: prefix, choice: choice, at: time.Now()})
	s1.status[app] = launchState{status{"updating", tr("status_starting")}, time.Now()}
}

// s1Pending says whether a hidden start was answered in the last ten minutes
// and its run hasn't come yet: the core may be starting the client.
func s1Pending() bool {
	s1.Lock()
	defer s1.Unlock()
	for _, l := range s1.launches {
		if time.Since(l.at) < 10*time.Minute {
			return true
		}
	}
	for _, j := range s1.jobs {
		if j.run == nil && !j.canceled && time.Since(j.at) < 10*time.Minute {
			return true
		}
	}
	return false
}

// s1ForgetLaunch drops app's stage-1 launch status: its newest launch
// runs the visible client, whose status comes from the prefix.
func s1ForgetLaunch(app string) {
	s1.Lock()
	delete(s1.status, app)
	s1.Unlock()
}

func setLaunchStatus(app, state, label string) {
	s1.Lock()
	if st, ok := s1.status[app]; ok {
		s1.status[app] = launchState{status{state, label}, st.asked}
	}
	s1.Unlock()
}

// s1LaunchStatus is the status of a stage-1 launch asked since since (the
// core's launch time, Unix seconds), if the newest launch of app is one.
func s1LaunchStatus(app string, since float64) (status, bool) {
	s1.Lock()
	defer s1.Unlock()
	st, ok := s1.status[app]
	if !ok || float64(st.asked.Unix()) < since-5 {
		return status{}, false
	}
	return st.status, true
}

// s1Cancel is job.cancel for a stage-1 job: the driver sends nothing more
// for the job, and ends its run (cancel).
func s1Cancel(key string) {
	s1.Lock()
	var run *s1Run
	if j := s1.jobs[key]; j != nil && !j.canceled {
		j.canceled = true
		run = j.run
	}
	s1.Unlock()
	if run != nil {
		run.push(s1Item{kind: "cancel"})
	}
}

// stage1Notify takes the core's bridge notifications (protocol 1.26) and
// the licence answer, in order, without blocking the read loop.
func stage1Notify(method string, p params) {
	switch method {
	case "client.bridgeState":
		id, state := p.str("run"), p.str("state")
		if state == "started" {
			s1Start(id, p.str("jobId"))
			return
		}
		r := s1Find(id)
		if r == nil {
			return
		}
		switch state {
		case "finishing":
			r.finishing.Store(true)
		case "closed":
			s1.Lock()
			delete(s1.runs, id) // the next start may go
			s1.Unlock()
		case "attached":
		default:
			return
		}
		r.push(s1Item{kind: state})
	case "client.bridgeEvent":
		r := s1Find(p.str("run"))
		var ev s1Event
		if r == nil || json.Unmarshal([]byte(p.str("data")), &ev) != nil || ev.Name == "" {
			return
		}
		r.push(s1Item{kind: "event", ev: ev})
	case "client.bridgeResult":
		var res bridgeResult
		raw, _ := json.Marshal(p)
		if json.Unmarshal(raw, &res) != nil {
			return
		}
		s1.Lock()
		ch := s1.calls[res.CallID]
		delete(s1.calls, res.CallID)
		s1.Unlock()
		if ch != nil {
			ch <- res
		}
	case "job.termsAccepted":
		key, ok := canonicalJSON(p["jobId"])
		if !ok {
			return
		}
		s1.Lock()
		var run *s1Run
		if j := s1.jobs[string(key)]; j != nil {
			run = j.run
		}
		s1.Unlock()
		if run != nil {
			run.push(s1Item{kind: "terms"})
		}
	}
}

// s1Busy is the message that refuses a start while a hidden run is up,
// whether or not its client still shows ("" without one): to stop the game
// or the job it is at, else to wait for it to finish.
func s1Busy() string {
	s1.Lock()
	defer s1.Unlock()
	msg := ""
	for _, r := range s1.runs {
		st, launch := s1.status[r.launch]
		switch {
		case r.finishing.Load():
		case r.job != nil && s1.jobs[r.job.key] == r.job && !r.job.canceled:
			if r.job.action == "refresh" {
				return "client_refresh"
			}
			return "client_job"
		case launch && st.State != "idle":
			return "client_game"
		case r.stuck.Load():
			return "client_stuck"
		}
		msg = "client_finishing"
	}
	return msg
}

// s1Refuse is the error, with that code, that refuses what while a hidden
// run is up, or nil. Logged once per run and reason: the core asks for the
// client's opening each time the plugin card reads its state.
func s1Refuse(code int, what string) error {
	busy := s1Busy()
	if busy == "" {
		return nil
	}
	s1.Lock()
	first := false
	said := what + " (" + busy + ")" // a new reason is logged too
	for _, r := range s1.runs {
		if !slices.Contains(r.held, said) {
			r.held, first = append(r.held, said), true
		}
	}
	s1.Unlock()
	if first {
		logf("info", "stage 1: the "+what+" waits for the last hidden run ("+busy+")")
	}
	return errorf(code, tr(busy))
}

func s1Find(id string) *s1Run {
	s1.Lock()
	defer s1.Unlock()
	return s1.runs[id]
}

// s1Start opens a run's mailbox and starts its driver: the job it names,
// else the newest stage-1 launch from the last ten minutes, else nothing
// (it is shut down once its DevTools are up).
func s1Start(id, jobID string) {
	r := newS1Run(id)
	s1.Lock()
	if _, dup := s1.runs[id]; dup || id == "" {
		s1.Unlock()
		return
	}
	if jobID != "" {
		key, _ := json.Marshal(jobID)
		if j := s1.jobs[string(key)]; j != nil && j.run == nil {
			j.run, r.job, r.prefix = r, j, j.prefix
			if j.action == "install" || j.action == "update" || j.action == "repair" {
				r.own = j.app
			}
			if j.canceled {
				r.push(s1Item{kind: "cancel"}) // before its run started
			}
		}
	} else if n := len(s1.launches); n > 0 && time.Since(s1.launches[n-1].at) < 10*time.Minute {
		l := s1.launches[n-1]
		s1.launches = s1.launches[:n-1]
		r.launch, r.prefix, r.choice = l.app, l.prefix, l.choice
		// The core's launch time comes after its run started, which can
		// be long after launchSpec (a slow wrap, the namespace start): the
		// record counts from the run that claims it.
		if st, ok := s1.status[l.app]; ok {
			s1.status[l.app] = launchState{st.status, time.Now()}
		}
	}
	s1.runs[id] = r
	s1.Unlock()
	go r.drive()
}

func newS1Run(id string) *s1Run {
	return &s1Run{id: id, signal: make(chan struct{}, 1), playing: map[string]bool{},
		downloads: map[string]int{}, updates: map[string]bool{}, asked: map[string]bool{}}
}

func (r *s1Run) push(it s1Item) {
	r.mu.Lock()
	if r.done {
		r.mu.Unlock()
		return
	}
	r.queue = append(r.queue, it)
	r.mu.Unlock()
	select {
	case r.signal <- struct{}{}:
	default:
	}
}

// next is the run's next item, or false at the deadline (zero: none).
func (r *s1Run) next(deadline time.Time) (s1Item, bool) {
	for {
		r.mu.Lock()
		if len(r.queue) > 0 {
			it := r.queue[0]
			r.queue = r.queue[1:]
			r.mu.Unlock()
			return it, true
		}
		r.mu.Unlock()
		if deadline.IsZero() {
			<-r.signal
			continue
		}
		wait := time.Until(deadline)
		if wait <= 0 {
			return s1Item{}, false
		}
		t := time.NewTimer(wait)
		select {
		case <-r.signal:
			t.Stop()
		case <-t.C:
		}
	}
}

// s1Error is why a run's script stopped.
type s1Error struct {
	kind string // "closed", "canceled", "timeout", "frozen", "login", "call", "user"
	msg  string // a localized message for "user"; the step otherwise
}

func (e *s1Error) Error() string { return e.kind + ": " + e.msg }

func s1Fail(kind, msg string) error { return &s1Error{kind: kind, msg: msg} }

func errKind(err error) string {
	var e *s1Error
	if errors.As(err, &e) {
		return e.kind
	}
	return ""
}

// observe keeps what every step needs to know: which games run, and what the
// client downloads.
func (r *s1Run) observe(ev s1Event) {
	r.observeDownload(ev)
	g := ev.game()
	switch ev.Name {
	case "MessagePlayStart":
		if g != "" && !r.playing[g] {
			r.playing[g] = false
		}
		if g == r.launch {
			r.started = true
			if !r.running {
				setLaunchStatus(r.launch, "launching", fmt.Sprintf(tr("status_launching"), gameTitle(r.prefix, g)))
			}
		}
	case "MessageRunningInstallScript", "MessageInstallingDependency":
		if r.installing != ev.Name {
			logf("info", "stage 1 run "+r.id+": the client installs ("+ev.Name+")")
		}
		r.installing, r.installSeen = ev.Name, time.Now()
		r.program, r.programSeen = "", time.Time{} // that was an installer
	case "MessagePlayLaunchingGame":
		logf("info", "stage 1 run "+r.id+": the client launches the game ("+ev.Name+")")
		r.installing, r.installSeen, r.launching = "", time.Time{}, true
	case "MessagePlaySessionStarted":
		if g != "" {
			r.playing[g] = true
		}
		// The launched game runs: the core follows it through
		// game.clientStatus (no process to find, protocol 1.26).
		if g == r.launch {
			r.session = true
			r.statusRunning()
		}
	case "MessagePlaySessionEnded":
		was := r.playing[g]
		if g != "" {
			r.playing[g] = false
		}
		// A refusal from before a tracked session ended is stale once no
		// session is left: the client is asked again and can refuse again.
		if was {
			for _, session := range r.playing {
				was = was && !session
			}
			r.refused = r.refused && !was
		}
		// The label is for a core that never saw the game run: it tells
		// the user why the launch failed.
		if g == r.launch && !r.told {
			setLaunchStatus(r.launch, "idle", tr("game_closed"))
		}
	case "MessagePlayEnd":
		delete(r.playing, g)
		if len(r.playing) == 0 {
			r.refused = false
		}
		// Without a session, its programs tell when it ends (play).
		if g == r.launch && !r.told && (!r.followed || r.session) {
			setLaunchStatus(r.launch, "idle", tr("game_closed"))
		}
	case "QueryResultGetConnectGameStateInfo":
		n, patching, err := keepGameStates(r.prefix, ev.field("myGamesMap"))
		if err != nil {
			logf("warning", "stage 1 run "+r.id+": the client's library wasn't kept ("+err.Error()+")")
		} else if n > 0 {
			logf("info", fmt.Sprintf("stage 1 run %s: kept the client's library (%d games)", r.id, n))
		} else {
			logf("info", "stage 1 run "+r.id+": the client listed no games; the kept library stays")
		}
		if r.ready {
			r.listed, r.owed = true, max(0, r.owed-1)
		}
		r.keepUpdates(0)
		if r.ready {
			for _, app := range patching {
				if !r.autoPatchOff(app) {
					break // the page is gone: each try would wait for it
				}
			}
		}
	case "QueryResultGetGameAutoPatchSettings":
		app := strings.Trim(string(ev.field("myProductId")), `"`)
		if delete(r.asked, app); string(ev.field("myEnabled")) == "true" {
			logf("warning", "stage 1 run "+r.id+": the client still updates "+app+" by itself")
		}
	case "MessageGameStateUpdated":
		if err := keepGameState(r.prefix, g, ev.field("myState"), ev.field("myInstallDir"), string(ev.field("myIsDownloadNeeded")) == "true"); err != nil {
			logf("warning", "stage 1 run "+r.id+": a game's state wasn't kept ("+err.Error()+")")
		}
	case "MessageGameUninstalled":
		if err := keepGameState(r.prefix, g, json.RawMessage("1"), nil, false); err != nil {
			logf("warning", "stage 1 run "+r.id+": a game's state wasn't kept ("+err.Error()+")")
		}
	}
}

func (r *s1Run) statusRunning() {
	r.running = true
	setLaunchStatus(r.launch, "running", "")
}

// installs says whether the client still installs what the game needs, as far
// as it told.
func (r *s1Run) installs() bool {
	if r.installing != "" && time.Since(r.installSeen) >= s1Timeout("INSTALL") {
		logf("info", "stage 1 run "+r.id+": no install news since "+r.installing+"; following the game's programs again")
		r.installing = ""
	}
	return r.installing != ""
}

// wait takes items until done accepts one (and returns it), the run
// closes or the job is canceled (errors), or timeout passes (a timeout
// error naming what); 0 waits forever, and so does a client that exited by
// itself: the core bounds what it left. side sees every other event.
func (r *s1Run) wait(timeout time.Duration, what string, done func(s1Item) bool, side func(s1Event)) (s1Item, error) {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	for {
		if r.finishing.Load() {
			deadline = time.Time{}
		}
		it, ok := r.next(deadline)
		if !ok {
			return s1Item{}, s1Fail("timeout", what)
		}
		if it.kind == "event" {
			r.observe(it.ev)
		}
		if done(it) {
			return it, nil
		}
		switch it.kind {
		case "closed":
			r.closed = true
			return it, s1Fail("closed", what)
		case "cancel":
			return it, s1Fail("canceled", what)
		case "frozen":
			// A client that exited by itself has no page left to answer.
			if !r.finishing.Load() && !r.signedIn {
				return it, s1Fail("frozen", what)
			}
		case "event":
			if side != nil {
				side(it.ev)
			}
		}
	}
}

// waitFor waits for one of the named client messages (for this run's game
// when the message names one).
func (r *s1Run) waitFor(timeout time.Duration, side func(s1Event), names ...string) (s1Event, error) {
	game := r.launch
	if r.job != nil {
		game = r.job.app
	}
	it, err := r.wait(timeout, strings.Join(names, "/"), func(it s1Item) bool {
		if it.kind != "event" {
			return false
		}
		for _, n := range names {
			if it.ev.Name == n && (it.ev.game() == "" || it.ev.game() == game) {
				return true
			}
		}
		return false
	}, side)
	return it.ev, err
}

// call sends one bridge request and waits for its result: the core answers
// every call, within timeoutMs plus its own grace.
func (r *s1Run) call(method string, params map[string]any) (json.RawMessage, error) {
	return r.callFor(s1Timeout("CALL"), method, params)
}

func (r *s1Run) callFor(timeout time.Duration, method string, params map[string]any) (json.RawMessage, error) {
	s1.Lock()
	s1.seq++
	id := "c" + strconv.Itoa(s1.seq)
	ch := make(chan bridgeResult, 1)
	s1.calls[id] = ch
	s1.Unlock()
	params["callId"], params["run"], params["timeoutMs"] = id, r.id, timeout.Milliseconds()
	notify(method, params)
	select {
	case res := <-ch:
		if res.Error != nil {
			return nil, s1Fail("call", fmt.Sprintf("%v (%d)", params["function"], res.Error.Code))
		}
		return res.Value, nil
	case <-time.After(timeout + s1Timeout("GRACE")):
		s1.Lock()
		delete(s1.calls, id)
		s1.Unlock()
		return nil, s1Fail("call", fmt.Sprintf("%v: no answer", params["function"]))
	}
}

// send passes one message to the client through the page's __pbSend
// (queries go with context 1, messages with -1). Only the name is logged.
func (r *s1Run) send(name string, payload map[string]any) error {
	if payload == nil {
		payload = map[string]any{}
	}
	if _, err := r.call("client.bridgeCall", map[string]any{"function": "__pbSend", "args": []any{name, payload, nil}}); err != nil {
		var e *s1Error
		if errors.As(err, &e) {
			e.msg = name
		}
		return err
	}
	logf("info", "stage 1 run "+r.id+": sent "+name)
	return nil
}

// gameNumber is the game id as the client's payloads carry it (a number).
func gameNumber(app string) any {
	if n, err := strconv.ParseInt(app, 10, 64); err == nil {
		return n
	}
	return app
}

// signInForm is the observer's own event: Ubisoft's password form has been
// on the page for a few seconds. The shell shows it when no saved session is
// left, and then sends nothing the driver could read that from.
const signInForm = "PlatypusSignInForm"

// watchPage pings the page until stop closes, and says so once it froze: a
// stuck renderer runs no script, while a page that waits for a slow client
// still answers (even with an error). Only no answer at all counts.
func (r *s1Run) watchPage(stop <-chan struct{}) {
	ping := s1Timeout("PING")
	last := time.Now()
	for {
		asked := time.Now()
		_, err := r.callFor(ping, "client.bridgeCall", map[string]any{"function": "__pbAlive", "args": []any{}})
		if err == nil || time.Since(asked) < ping {
			last = time.Now()
		} else if time.Since(last) >= s1Timeout("FROZEN") {
			r.push(s1Item{kind: "frozen"})
			return
		}
		select {
		case <-stop:
			return
		case <-time.After(max(0, ping-time.Since(asked))):
		}
	}
}

func (r *s1Run) drive() {
	defer func() {
		r.mu.Lock()
		r.done, r.queue = true, nil
		r.mu.Unlock()
		// The run itself is dropped once it closed (stage1Notify): until
		// then it still holds every start (s1Busy).
		s1.Lock()
		if r.job != nil && s1.jobs[r.job.key] == r.job {
			delete(s1.jobs, r.job.key)
		}
		s1.Unlock()
	}()
	switch {
	case r.job != nil && r.job.action == "refresh":
		logf("info", "stage 1 run "+r.id+": library refresh")
	case r.job != nil:
		logf("info", "stage 1 run "+r.id+": "+r.job.action+" of "+r.job.app)
	case r.launch != "":
		logf("info", "stage 1 run "+r.id+": launch of "+r.launch)
	default:
		r.prefix = rememberedPrefix()
		logf("info", "stage 1 run "+r.id+": no job or launch claims it; refreshing the library")
	}
	err := r.login()
	if err == nil {
		switch {
		case r.launch != "":
			err = r.play()
		case r.job == nil || r.job.action == "refresh":
			err = r.refresh()
		case r.job.action == "install":
			err = r.install()
		case r.job.action == "update":
			err = r.update()
		case r.job.action == "verify" || r.job.action == "repair":
			err = r.verify()
		default:
			err = r.uninstall()
		}
	}
	if err != nil {
		r.end(err)
	}
}

// login waits for the DevTools and the hidden shell's sign-in, then swaps
// ConnectView to the bridge page.
func (r *s1Run) login() error {
	if _, err := r.wait(s1Timeout("ATTACH"), "attached", func(it s1Item) bool { return it.kind == "attached" }, nil); err != nil {
		return err
	}
	r.attached = true
	if r.launch != "" {
		setLaunchStatus(r.launch, "updating", tr("status_signing_in"))
	}
	signedIn := make(chan struct{})
	defer close(signedIn)
	go r.watchPage(signedIn)
	// The shell writes the refreshed session back
	// (QueryResultSetSecureStorageItem) before the client's own product and
	// ownership step, which took ~2 min in some live runs: past that write
	// the session is good, so the result gets the longer PASSAUTH wait.
	// A stored item deleted before any was written back
	// (QueryResultDeleteSecureStorageItem) is the expired session dropped,
	// and the password form says there was none. A client that sends none of
	// these stalled (a timeout, or frozen, sooner): that is no reason to
	// send the user signing in again.
	refreshed := false
	timeout, step := s1Timeout("LOGIN"), stepSession
	var it s1Item
	for {
		var err error
		it, err = r.wait(timeout, step, func(it s1Item) bool {
			switch it.ev.Name {
			case "QueryResultPassAuthenticate":
				return true
			case "QueryResultSetSecureStorageItem", "QueryResultDeleteSecureStorageItem", signInForm:
				return !refreshed
			}
			return false
		}, nil)
		if err != nil {
			return err
		}
		if it.ev.Name != "QueryResultSetSecureStorageItem" {
			break
		}
		refreshed = true
		timeout, step = s1Timeout("PASSAUTH"), stepPassAuth
	}
	if it.ev.Name != "QueryResultPassAuthenticate" || string(it.ev.field("myIsSuccess")) != "true" {
		return s1Fail("login", it.ev.Name)
	}
	r.signedIn = true
	logf("info", "stage 1 run "+r.id+": signed in")
	if _, err := r.wait(s1Timeout("SWAP"), "swap delay", func(s1Item) bool { return false }, nil); errKind(err) != "timeout" {
		return err
	}
	if _, err := r.call("client.bridgeSwap", map[string]any{}); err != nil {
		// The shell still carries __pbSend: the run goes on, heavier.
		logf("warning", "stage 1 run "+r.id+": the bridge page swap failed; staying on Ubisoft's shell")
	} else {
		logf("info", "stage 1 run "+r.id+": swapped to the bridge page")
	}
	// The library, kept when the answer comes (observe): every run
	// refreshes it, whatever its job.
	r.askLibrary()
	// What the client downloads by itself since the sign-in (steer).
	r.sent("QueryGetDownloadQueue", nil)
	r.ready = true
	r.steer()
	return nil
}

// refresh waits for the library the login asked for, then asks the client to
// quit, and ends the core's refresh once it did. A run no job or launch claims
// does the same, with nobody to tell.
func (r *s1Run) refresh() error {
	if err := r.settle(s1Timeout("STEP")); err != nil {
		return err
	}
	if r.job == nil {
		r.shutdown()
		return nil
	}
	r.finish(func() bool { return true }, "")
	return nil
}

// The two steps of the login, as the log names them: before and after the
// shell wrote the session back.
const (
	stepSession  = "session refresh"
	stepPassAuth = "QueryResultPassAuthenticate"
)

// noAnswer names the step the client stalled at: the message it never sent,
// or the sign-in in plain words.
func noAnswer(what string) string {
	if what == stepSession || what == stepPassAuth {
		what = tr("step_sign_in")
	}
	return fmt.Sprintf(tr("no_answer"), what)
}

// end turns a stopped script into the job's (or launch's) outcome.
func (r *s1Run) end(err error) {
	var e *s1Error
	errors.As(err, &e)
	kind := errKind(err)
	if kind == "call" && r.finishing.Load() {
		kind = "closed" // no answer: the client was gone
	}
	if kind == "timeout" || kind == "frozen" {
		logf("info", "stage 1 run "+r.id+": stopped ("+kind+" at "+e.msg+")")
	} else {
		logf("info", "stage 1 run "+r.id+": stopped ("+kind+")")
	}
	if kind == "canceled" {
		r.cancel()
		return // the core canceled the job
	}
	var msg string
	switch kind {
	case "login":
		msg = tr("needs_login")
	case "closed":
		msg = tr("client_closed")
		if r.started {
			msg = tr("game_closed") // the client went with the game it was starting
		}
	case "frozen":
		r.frozen = true
		msg = noAnswer(e.msg)
	case "user":
		msg = e.msg
	default:
		msg = noAnswer(e.msg)
	}
	if r.launch != "" {
		// Before the shutdown: the core reads why as soon as the run ends.
		r.told = true
		setLaunchStatus(r.launch, "idle", msg)
	}
	r.hurried = true
	r.shutdown()
	switch {
	case r.job == nil:
	case r.job.action == "refresh" && kind == "login":
		r.failWith(msg, codeAuthRequired) // the core says it in its own words
	default:
		r.fail(msg)
	}
}

func (r *s1Run) fail(msg string) { r.failWith(msg, 0) }

// failWith is fail with a code (protocol 1.27), none when 0.
func (r *s1Run) failWith(msg string, code int) {
	if r.canceled() {
		return
	}
	u := map[string]any{"jobId": r.job.id, "error": msg}
	if code != 0 {
		u["code"] = code
	}
	notify("job.failed", u)
}

func (r *s1Run) canceled() bool {
	s1.Lock()
	defer s1.Unlock()
	return r.job != nil && r.job.canceled
}

// s1Quit is how a shutdown ended.
type s1Quit int

const (
	quitDone    s1Quit = iota // the run closed
	quitRefused               // a game runs
	quitStuck                 // nothing ended it, not even the core
)

// shutdown asks the client to quit and waits for the run to close. A client
// that neither quits nor refuses is stopped through the core
// (client.bridgeStop), never while a game's session runs. Nor is it asked, or
// stopped, while a program of a game without a session runs (look).
func (r *s1Run) shutdown() s1Quit {
	if r.closed {
		return quitDone
	}
	if r.frozen && !r.finishing.Load() {
		return r.stop() // the page would pass no MessageShutdown on
	}
	if r.ready && !r.finishing.Load() {
		bound := s1Timeout("STEP")
		if r.hurried {
			bound = s1Timeout("REPLY")
		}
		err := r.settle(bound)
		if errKind(err) == "canceled" {
			err = r.settle(s1Timeout("REPLY")) // only a moment more, then
		}
		if r.closed {
			return quitDone
		} else if errKind(err) == "timeout" {
			logf("info", "stage 1 run "+r.id+": the client never answered its library")
			r.listed, r.owed = true, 0 // asked to quit again, it isn't waited for again
		}
	}
	// Right before the message: a program may have shown during that wait.
	if r.lookAgain() {
		return quitRefused
	}
	// A client that quits at once takes its page with it before the call is
	// answered: only one that stays up didn't get the message.
	var undelivered error
	if !r.finishing.Load() {
		undelivered = r.send("MessageShutdown", nil)
	}
	it, err := r.wait(s1Timeout("SHUTDOWN"), "shutdown", func(it s1Item) bool {
		return it.kind == "closed" || it.ev.Name == "MessageShutdownFailedGameRunning"
	}, nil)
	if err == nil && it.kind == "closed" {
		r.closed = true
		return quitDone
	}
	if err == nil {
		logf("info", "stage 1 run "+r.id+": the client stays up while a game runs")
		r.refused = true
		return quitRefused
	}
	if undelivered != nil {
		logf("warning", "stage 1 run "+r.id+": MessageShutdown wasn't delivered")
	}
	if errKind(err) == "canceled" {
		return quitStuck // the core is stopping the run
	}
	if r.refused {
		logf("info", "stage 1 run "+r.id+": no answer, but the client last said a game runs")
		return quitRefused
	}
	for _, session := range r.playing {
		if session {
			return quitRefused
		}
	}
	if r.lookAgain() {
		return quitRefused
	}
	return r.stop()
}

// stop ends a client that didn't quit through the core.
func (r *s1Run) stop() s1Quit {
	logf("warning", "stage 1 run "+r.id+": the client didn't quit; stopping it")
	_, _ = r.call("client.bridgeStop", map[string]any{})
	_, err := r.wait(s1Timeout("SHUTDOWN"), "stop", func(it s1Item) bool { return it.kind == "closed" }, nil)
	if r.closed = err == nil; r.closed {
		return quitDone
	}
	logf("warning", "stage 1 run "+r.id+": the client is still up")
	r.stuck.Store(true)
	return quitStuck
}

// finish ends the job once the run is closed and the client's on-disk state
// agrees (the install registry is flushed when its wineserver stops). A
// client that refuses to quit because a game runs is asked again after it,
// the job waiting (its cancel still ends the run). One nothing could stop
// fails the job: it holds every start until the core exits.
func (r *s1Run) finish(onDisk func() bool, missing string) {
	end := r.shutdown()
	for end == quitRefused {
		_, err := r.wait(s1Timeout("GAME"), "MessagePlayEnd", func(it s1Item) bool { return it.ev.Name == "MessagePlayEnd" }, nil)
		if errKind(err) == "canceled" {
			return
		}
		end = r.shutdown()
	}
	if end != quitDone {
		r.fail(tr("client_stuck"))
		return
	}
	deadline := time.Now().Add(s1Timeout("DISK"))
	for !onDisk() {
		if time.Now().After(deadline) {
			r.fail(missing)
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !r.canceled() {
		done := map[string]any{"jobId": r.job.id}
		if r.report != nil {
			done["verify"] = r.report
		}
		notify("job.done", done)
	}
}

// progress maps the client's download progress onto job.progress.
func (r *s1Run) progress(ev s1Event) bool {
	var p struct {
		Done  *int64   `json:"myBytesDownloaded"`
		Total *int64   `json:"myBytesToDownload"`
		Speed *float64 `json:"mySessionBytesPerSecond"`
	}
	if json.Unmarshal(ev.field("myProgress"), &p) != nil || (p.Done == nil && p.Total == nil) {
		return false
	}
	u := map[string]any{"jobId": r.job.id, "phase": "downloading"}
	if p.Done != nil && *p.Done >= 0 {
		u["bytes"] = *p.Done
	}
	if p.Total != nil && *p.Total > 0 {
		u["total"] = *p.Total
	}
	if p.Speed != nil && *p.Speed >= 0 {
		u["speed"] = *p.Speed
	}
	if !r.canceled() {
		notify("job.progress", u)
	}
	return true
}

// install drives the client's install flow (§4): language, folder (the
// client's default; the client owns the location), the licence shown in
// Platypus and accepted only once the user agreed, then progress until
// MessageInstallCompleted. An install paused during its download is in the
// client's queue already, and asks nothing again.
func (r *s1Run) install() error {
	app := r.job.app
	gid := gameNumber(app)
	step := s1Timeout("STEP")
	if err := r.send("MessageDownloadGame", map[string]any{"myGameId": gid, "mySetActive": true}); err != nil {
		return err
	}
	const language = "MessageDownloadSetupLanguageRequired"
	queued := func() bool { _, ok := r.downloads[app]; return ok }
	if !queued() {
		it, err := r.wait(step, language, func(it s1Item) bool {
			return queued() || it.ev.Name == language && (it.ev.game() == "" || it.ev.game() == app)
		}, nil)
		if err != nil {
			return err
		}
		if it.ev.Name == language {
			if err := r.setUp(it.ev); err != nil {
				return err
			}
		}
	}
	if err := r.follow("MessageInstallCompleted", ""); err != nil {
		return err
	}
	logf("info", "stage 1 run "+r.id+": install completed")
	r.autoPatchOff(app)
	r.finish(func() bool { return installDir(r.prefix, app) != "" }, fmt.Sprintf(tr("not_on_disk"), app))
	return nil
}

// setUp answers an install's questions, from its first one.
func (r *s1Run) setUp(ev s1Event) error {
	step := s1Timeout("STEP")
	err := r.answerLanguage(ev)
	if err != nil {
		return err
	}
	if ev, err = r.waitFor(step, nil, "MessageDownloadSetupInstallDirRequired"); err != nil {
		return err
	}
	if err := r.answerFolder(ev); err != nil {
		return err
	}
	if ev, err = r.waitFor(step, nil, "MessageDownloadSetupLicensesAcceptanceRequired"); err != nil {
		return err
	}
	return r.answerLicence(ev)
}

// answerLanguage picks the game's language, among those installed when the
// game already is.
func (r *s1Run) answerLanguage(ev s1Event) error {
	lang := pickLanguage(ev.field("myLanguages"))
	installed := []string{}
	if _ = json.Unmarshal(ev.field("myInstalledLanguages"), &installed); len(installed) == 0 {
		installed = []string{lang}
	} else if !slices.Contains(installed, lang) {
		lang = pickLanguage(ev.field("myInstalledLanguages"))
	}
	return r.send("MessageDownloadSetupLanguageSelected", map[string]any{"myGameId": gameNumber(r.job.app), "myLanguage": lang, "myInstalledLanguages": installed})
}

// answerFolder keeps the client's own folder, when the disk has the room.
func (r *s1Run) answerFolder(ev s1Event) error {
	var need, free int64
	_ = json.Unmarshal(ev.field("myRequiredDiskSpaceInBytes"), &need)
	_ = json.Unmarshal(ev.field("myAvailableDiskSpaceInBytes"), &free)
	if need > 0 && free > 0 && need > free {
		return s1Fail("user", fmt.Sprintf(tr("no_space"), humanBytes(need), humanBytes(free)))
	}
	return r.send("MessageDownloadSetupInstallDirSelected", map[string]any{"myGameId": gameNumber(r.job.app), "myCreateDesktopShortcut": false, "myCreateStartMenuShortcut": false})
}

// answerLicence shows the licence in Platypus and accepts it once the user
// did.
func (r *s1Run) answerLicence(ev s1Event) error {
	if terms := licenceTerms(ev.field("myLicenses")); len(terms) > 0 {
		notify("job.terms", map[string]any{"jobId": r.job.id, "terms": terms})
		answered := func(it s1Item) bool { return it.kind == "terms" }
		limit := s1Timeout("TERMS")
		atOnce := min(s1Timeout("ATONCE"), limit/2)
		_, err := r.wait(atOnce, "licence", answered, nil)
		if errKind(err) == "timeout" {
			logf("info", "stage 1 run "+r.id+": waiting for the user to accept the licence")
			_, err = r.wait(limit-atOnce, "licence", answered, nil)
		}
		if errKind(err) == "timeout" {
			return s1Fail("user", tr("terms_timeout"))
		}
		if err != nil {
			return err
		}
		logf("info", "stage 1 run "+r.id+": licence accepted")
	}
	return r.send("MessageDownloadSetupLicensesAccepted", map[string]any{"myGameId": gameNumber(r.job.app)})
}

// uninstall drives the client's uninstall (§4): the confirmation names
// the uplay id the confirmed message needs with the game id.
func (r *s1Run) uninstall() error {
	app := r.job.app
	gid := gameNumber(app)
	if err := r.send("MessageUninstallGame", map[string]any{"myGameId": gid}); err != nil {
		return err
	}
	ev, err := r.waitFor(s1Timeout("STEP"), nil, "MessageConfirmUninstallGame")
	if err != nil {
		return err
	}
	uplay := ev.field("myUplayId")
	if len(uplay) == 0 {
		return s1Fail("timeout", "MessageConfirmUninstallGame myUplayId")
	}
	if err := r.send("MessageUninstallGameConfirmed", map[string]any{"myUplayId": uplay, "myGameId": gid}); err != nil {
		return err
	}
	if _, err := r.waitFor(s1Timeout("IDLE"), nil, "MessageGameUninstalled"); err != nil {
		return err
	}
	logf("info", "stage 1 run "+r.id+": uninstall completed")
	r.finish(func() bool { return installDir(r.prefix, app) == "" }, fmt.Sprintf(tr("still_on_disk"), app))
	return nil
}

// play launches the game through the client (§4 Launch) and keeps the
// client (and so the isolated run) up while the game runs; it never stops
// a running game. The game counts as running from MessagePlaySessionStarted
// to MessagePlaySessionEnded or MessagePlayEnd (observe), which the core
// reads through game.clientStatus; no game process is checked then: the
// catalogue that names the exe is encrypted, and some games' processes
// don't carry their name. Without a session, the game also counts as running
// from the first program seen in its folder (look) to the client's quit: a
// settings tool, say, never tells the client that it runs. The client is asked
// to quit once the programs of such an entry ended (waitPlay). MessagePlayEnd
// (after the client's cloud save sync) shuts the client down, unless it
// refuses because another game still runs. So does a game that never gets a
// session, or a session's end with no MessagePlayEnd, after a while (GAME): no
// idle client. The client refuses then too if a game runs after all.
// A game with an update to do, by the library the client answers in this run,
// isn't started: the client would ask for it in a window of its own, which
// nobody sees and this page can't answer. An update it offers here is declined,
// or ends the launch when the game needs it (patchAnswer). A launch the client
// accepts and leaves there ends after START (waitPlay).
// myExeIndex is the launch entry the user chose (protocol 1.28), else the
// first one the client lists for the game (kept with its library; 0 without
// it).
func (r *s1Run) play() error {
	app := r.launch
	if err := r.awaitLibrary(s1Timeout("CALL")); err != nil && errKind(err) != "timeout" {
		return err
	}
	g := keptGameOf(r.prefix, app)
	if r.listed && g.Update {
		return s1Fail("user", tr("needs_update"))
	}
	index := exeIndex(g, r.choice, g.firstExe())
	r.other, r.dir = index != g.firstExe(), gameFolder(r.prefix, app)
	err := r.send("MessagePlayGame", map[string]any{"myGameId": gameNumber(app), "myExeIndex": index,
		"myExeArguments": "", "myLaunchSource": "SHELL", "myProtocolSource": "BETACLIENT"})
	if err != nil {
		return err
	}
	ran := false // the game had a session or a program running, or the client says it runs
	bound, what := s1Timeout("STEP"), "MessagePlayStart"
	for {
		it, err := r.waitPlay(bound, what)
		ran = ran || r.followed
		if err == nil && it.ev.Name == "QueryResultGetConnectGameStateInfo" {
			// It came late. With an update pending, the client waits for an
			// answer nobody sees, unless the game is on its way.
			if keptGameOf(r.prefix, app).Update && !r.session && !r.followed && !r.launching && r.installSeen.IsZero() && !r.look() {
				return s1Fail("user", tr("needs_update"))
			}
			continue
		}
		if err == nil && strings.HasPrefix(it.ev.Name, "MessageGamePatch") {
			if err := r.patchAnswer(it.ev); err != nil {
				return err
			}
			continue
		}
		quit := false
		switch errKind(err) {
		case "ended":
			logf("info", "stage 1 run "+r.id+": the game's programs ended; asking the client to quit")
			quit = r.shutdown() == quitDone // until then it counts as running
		case "closed":
			quit = true // or the core stopped the run ("Forcer l'arrêt"), the game with it
		case "timeout":
			logf("info", "stage 1 run "+r.id+": no "+what+"; asking the client to quit")
			if !ran {
				msg := noAnswer(what)
				if r.started {
					msg = tr("launch_stuck")
					if g := keptGameOf(r.prefix, app); r.listed && g.Update || g.updateSettled() {
						// The client calls an update pending: it meant it.
						r.markUpdate(app, true)
						msg = tr("needs_update")
					}
				}
				setLaunchStatus(app, "idle", msg) // before the run ends, see end
				r.told, err = true, s1Fail("user", msg)
			}
			end := r.shutdown()
			quit = end == quitDone
			if end == quitRefused && !ran {
				// The game runs, though the client never said so.
				ran, r.told = true, false
				r.statusRunning()
			}
		case "":
			ran = ran || r.playing[app]
			quit = it.ev.Name == "MessagePlayEnd" && len(r.playing) == 0 && r.shutdown() == quitDone
			err = nil
		default:
			return err
		}
		if quit {
			if !ran {
				return err
			}
			setLaunchStatus(app, "idle", tr("game_closed"))
			return nil
		}
		bound, what = s1Timeout("GAME"), "MessagePlayEnd"
		switch {
		case r.playing[app]:
			bound = 0 // the game runs, as long as it likes
		case !ran:
			what = "MessagePlaySessionStarted"
		}
	}
}

// waitPlay waits for the client's next play message, up to bound. While the
// client started the game and announces no session, it also looks at the game's
// programs: bound counts from the last one seen, and an "ended" error says that
// they are gone for good. That is only told of an entry other than the default,
// or once the client said the play ended: the default is a game that talks to
// the client, and its launcher can be gone long before the game shows. As long
// as nothing of the game showed and nothing installs, START is enough.
func (r *s1Run) waitPlay(most time.Duration, what string) (s1Item, error) {
	began := time.Now()
	for {
		look := r.started && !r.session
		bound := most
		if look && !r.followed && r.installSeen.IsZero() {
			bound = min(most, s1Timeout("START"))
		}
		step := bound
		if look {
			step = min(s1Timeout("PROGRAM"), max(time.Millisecond, bound-time.Since(began)))
		}
		it, err := r.wait(step, what, func(it s1Item) bool {
			return it.kind == "event" && (strings.HasPrefix(it.ev.Name, "MessagePlay") || it.ev.Name == "QueryResultGetConnectGameStateInfo" ||
				it.ev.Name == "MessageGamePatchInfo" || it.ev.Name == "MessageGamePatchAcceptLicenseRequired")
		}, nil)
		if !look || errKind(err) != "timeout" {
			return it, err
		}
		_, playing := r.playing[r.launch]
		installs := r.installs()
		switch {
		case !installs && r.look():
			began = r.programSeen
		case !installs && (r.other || !playing) && !r.programSeen.IsZero() && time.Since(r.programSeen) >= s1Timeout("GONE"):
			r.programSeen = time.Time{}
			return it, s1Fail("ended", what)
		case time.Since(began) >= bound:
			return it, err
		}
	}
}

// look says whether a program of the launched game's runs, while the client
// started it and announces no session; the game then counts as running.
func (r *s1Run) look() bool {
	if !r.started || r.session {
		return false
	}
	if r.program = programIn(r.prefix, r.dir, r.program); r.program == "" {
		return false
	}
	if !r.followed {
		logf("info", "stage 1 run "+r.id+": the game runs without a session; following its programs")
	}
	r.followed, r.programSeen = true, time.Now()
	r.statusRunning()
	return true
}

// lookAgain is look on a fresh scan, for what can't be undone: not even an
// installer is cut.
func (r *s1Run) lookAgain() bool {
	forgetProcesses()
	return r.look()
}

// gameFolder is app's install folder with symlinks resolved, or "" when it
// can't tell the game's programs from the client's.
func gameFolder(prefix, app string) string {
	dir, err := filepath.EvalSymlinks(windowsPath(prefix, clientInstallDir(prefix, app)))
	if err != nil || !filepath.IsAbs(dir) {
		return ""
	}
	client, err := filepath.EvalSymlinks(upcPath(prefix))
	if err != nil || strings.HasPrefix(client, dir+"/") {
		return ""
	}
	return dir
}

// pickLanguage is the install language: the user's locale when the client
// offers it (exactly, then by primary tag), else en-US, else the first
// offered. Offers may be codes or objects naming one.
func pickLanguage(raw json.RawMessage) string {
	var items []json.RawMessage
	_ = json.Unmarshal(raw, &items)
	var codes []string
	for _, it := range items {
		var s string
		if json.Unmarshal(it, &s) == nil && s != "" {
			codes = append(codes, s)
			continue
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(it, &m) == nil {
			for _, k := range []string{"myLanguage", "myCode", "myLocale", "myId"} {
				if json.Unmarshal(m[k], &s) == nil && s != "" {
					codes = append(codes, s)
					break
				}
			}
		}
	}
	return pickLocale(codes, "en-US")
}

// pickLocale is the user's locale among codes (exact, then primary tag),
// else fallback when offered, else the first, else fallback.
func pickLocale(codes []string, fallback string) string {
	stateMu.Lock()
	user := strings.ReplaceAll(strings.ToLower(locale), "_", "-")
	stateMu.Unlock()
	primary := strings.SplitN(user, "-", 2)[0]
	for _, c := range codes {
		if strings.EqualFold(c, user) {
			return c
		}
	}
	for _, c := range codes {
		if strings.EqualFold(strings.SplitN(strings.ReplaceAll(c, "_", "-"), "-", 2)[0], primary) {
			return c
		}
	}
	for _, c := range codes {
		if strings.EqualFold(c, fallback) {
			return c
		}
	}
	if len(codes) > 0 {
		return codes[0]
	}
	return fallback
}

// jobTerm is one licence for job.terms (protocol 1.26): Platypus shows the
// text and answers job.termsAccepted, or cancels the job.
type jobTerm struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Version string `json:"version"`
	Text    string `json:"text"`
}

const maxTermText = 1 << 20

var tagRE = regexp.MustCompile(`(?s)<[^>]*>`)

// licenceTerms reads myLicenses [{myIdentifier, myVersion, myFormat,
// myLocales [{myLanguage, myText}]}] into terms, the text in the user's
// language when offered (HTML reduced to text).
func licenceTerms(raw json.RawMessage) []jobTerm {
	var lics []struct {
		ID      json.RawMessage `json:"myIdentifier"`
		Version json.RawMessage `json:"myVersion"`
		Format  string          `json:"myFormat"`
		Locales []struct {
			Language string `json:"myLanguage"`
			Text     string `json:"myText"`
		} `json:"myLocales"`
	}
	_ = json.Unmarshal(raw, &lics)
	var out []jobTerm
	for i, l := range lics {
		id := strings.Trim(string(bytes.TrimSpace(l.ID)), `"`)
		if id == "" {
			id = "licence-" + strconv.Itoa(i+1)
		}
		version := strings.Trim(string(bytes.TrimSpace(l.Version)), `"`)
		if version == "" {
			version = "1"
		}
		codes := make([]string, len(l.Locales))
		for k, loc := range l.Locales {
			codes[k] = loc.Language
		}
		text := ""
		if pick := pickLocale(codes, "en-US"); len(l.Locales) > 0 {
			for _, loc := range l.Locales {
				if loc.Language == pick {
					text = loc.Text
					break
				}
			}
		}
		if strings.Contains(strings.ToLower(l.Format), "html") {
			text = html.UnescapeString(tagRE.ReplaceAllString(text, ""))
		}
		if len(text) > maxTermText {
			text = text[:maxTermText]
		}
		out = append(out, jobTerm{ID: id, Title: fmt.Sprintf(tr("licence_title"), id), Version: version, Text: text})
	}
	return out
}

// humanBytes is a size for messages (GB/MB, one decimal).
func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d bytes", n)
}
