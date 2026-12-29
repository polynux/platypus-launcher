// Package session tracks launched games and reports real running state.
//
// A PID alone is meaningless for Steam games: `steam -applaunch` only forwards
// the request to the running client and exits. The game itself runs under
// Steam's reaper (`reaper SteamLaunch AppId=<id> -- ...`), so Steam sessions
// are detected by scanning /proc for that marker.
package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"platypus/internal/datadir"
	"platypus/internal/types"
)

const (
	pollEvery = 2 * time.Second
	// How long a store client gets to start the game (Steam's shader
	// pre-caching and updates can take a while) before we report that nothing
	// happened.
	clientStartTimeout = 3 * time.Minute
	clientIdleGrace    = 25 * time.Second
	// A direct launch that exits faster than this is reported as a failure.
	quickExit = 5 * time.Second
	// clientQuickExit is how soon a game a store client started must end, once
	// seen running, to count as a crash. The client owns the process, so no
	// exit code reaches Platypus; a run this short is the signal it has (#46).
	clientQuickExit = time.Minute
	// signinCeiling caps a launch that waits for the user in the client
	// (protocol 1.23 signin state, issue #213): the start deadline keeps
	// extending while signin is reported, but never past this from launch.
	signinCeiling = 30 * time.Minute
)

type Emit func(types.SessionEvent)

type Tracker struct {
	emit   Emit
	grace  time.Duration // how long a game gets to exit after SIGTERM before SIGKILL
	mu     sync.Mutex
	active map[string]*entry // gameID → launch entry (direct process or store-client watch)
	// logDir overrides the session-log folder (issue #41: the App passes
	// <data>/logs so tests need no HOME). Empty means the default.
	logDir string
	// crashed maps a game to the log of its last direct run when that run
	// ended abnormally (issue #46). A clean run or a new launch clears it.
	crashed map[string]string
	// clientCrashed maps a game a store client started to when that launch was
	// asked for, if the run ended within clientQuick. A clean run clears it.
	clientCrashed map[string]time.Time
	clientQuick   time.Duration
	// pollEvery, idleGrace and signinCeiling are per-tracker so tests can
	// use short durations without package globals (never run tests in
	// parallel: entries share the process table).
	pollEvery     time.Duration
	idleGrace     time.Duration
	signinCeiling time.Duration
	clientEnd     time.Duration // see clientEndWait
}

// entry is one tracked launch. cmd is the direct-launch process (nil for
// store-client launches); state/pid/message mirror the last emitted event
// so late subscribers can hydrate via Snapshot (CORE-1).
type entry struct {
	gameID         string
	cmd            *exec.Cmd
	state          string
	pid            int
	message        types.Notice
	note           types.Notice // see Note
	noteTold       bool
	clientStatus   *types.ClientStatus
	clientStatusFn func(time.Time) (*types.ClientStatus, error)
	// clientNotices is whether the client's status reaches the UI (issue
	// #149); the polling above happens either way.
	clientNotices bool

	done     chan struct{} // closed when the launch is no longer tracked
	doneOnce sync.Once
	token    string // PLATYPUS_SESSION value in the game's environment (direct launches)
	hook     func(force bool)
	onExits  []func(ExitInfo)
	onEnd    func(ran bool)
	stopping bool // the user asked to stop it
	forceReq bool // ... and asked for SIGKILL before a pid was known
	canForce bool // ... and may force it now (see offerForce)
	// stopAsked is closed once stopping is set.
	stopAsked chan struct{}
	// events orders a session's events with the state they tell, so that no
	// "starting" or "running" follows "stopping", and nothing the last event:
	// ended is set before it. Taken before the tracker's mu.
	events sync.Mutex
	ended  bool
	// sessLog is an output log the launch writes to besides its own
	// process (a wine-client launch's client command, protocol 1.20);
	// closed when the launch is no longer tracked.
	sessLog io.WriteCloser
	// runExited, runStop and runGiveUp tie a client-watched launch to the
	// client run that starts the game (WithClientRun); nil otherwise.
	runExited <-chan struct{}
	runStop   func(force bool)
	runGiveUp func()
	// clientGame tells the game of such a run from its client; nil when
	// stopping it ends the run (WithClientGame).
	clientGame *ClientGame
}

func NewTracker(emit Emit) *Tracker {
	return &Tracker{emit: emit, grace: defaultGrace, active: map[string]*entry{}, crashed: map[string]string{},
		clientCrashed: map[string]time.Time{}, clientQuick: clientQuickExit,
		pollEvery: pollEvery, idleGrace: clientIdleGrace, signinCeiling: signinCeiling, clientEnd: clientEndWait}
}

// CrashLog returns the log file of gameID's last direct launch when that run
// ended abnormally (a non-zero exit or a very short run, issue #46), "" otherwise.
// The file holds one session: the next launch replaces it.
func (t *Tracker) CrashLog(gameID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.crashed[gameID]
}

// ClientCrash reports when the launch of gameID that a store client started was
// asked for, if that run ended too soon to be a success (see clientQuickExit).
func (t *Tracker) ClientCrash(gameID string) (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	asked, ok := t.clientCrashed[gameID]
	return asked, ok
}

// SetLogDir overrides the folder session logs are written to (issue #41).
// Empty restores the default (<data>/logs under the user's home).
func (t *Tracker) SetLogDir(dir string) {
	t.mu.Lock()
	t.logDir = dir
	t.mu.Unlock()
}

// Running reports whether a game launched by Platypus is still tracked.
func (t *Tracker) Running(gameID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.active[gameID]
	return ok
}

// Snapshot returns the currently tracked sessions for late subscribers
// (second windows, reloads). Entries are copies; the slice is never nil.
func (t *Tracker) Snapshot() []types.SessionEvent {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]types.SessionEvent, 0, len(t.active))
	for gameID, e := range t.active {
		status := e.clientStatus
		if !e.clientNotices {
			status = nil // the user switched the client's notices off (issue #149)
		}
		out = append(out, types.SessionEvent{
			GameID:       gameID,
			State:        e.state,
			PID:          e.pid,
			Message:      e.message.Message,
			Code:         e.message.Code,
			Params:       e.message.Params,
			ClientStatus: status,
			CanForce:     e.canForce,
		})
	}
	return out
}

// ErrAlreadyRunning is returned when a launch is claimed while the game is
// already tracked. LaunchGame maps it to a titled message.
var ErrAlreadyRunning = errors.New("already running")

// tryClaim atomically claims gameID for one launch (CORE-3). It returns nil
// when the game is already tracked, so concurrent launches can't both start.
func (t *Tracker) tryClaim(gameID string, cmd *exec.Cmd) *entry {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.active[gameID]; ok {
		return nil
	}
	e := &entry{gameID: gameID, cmd: cmd, state: "starting", done: make(chan struct{}), stopAsked: make(chan struct{}), clientNotices: true}
	if cmd != nil && cmd.Process != nil {
		e.state = "running"
		e.pid = cmd.Process.Pid
	}
	t.active[gameID] = e
	return e
}

// clearEntry removes gameID only if it still holds this launch's entry, so
// one run's exit can't drop another run's tracking (CORE-3).
func (t *Tracker) clearEntry(gameID string, e *entry) {
	e.events.Lock()
	defer e.events.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	e.ended = true
	if cur, ok := t.active[gameID]; ok && cur == e {
		delete(t.active, gameID)
	}
	if e.sessLog != nil {
		_ = e.sessLog.Close()
		e.sessLog = nil
	}
	e.doneOnce.Do(func() { close(e.done) })
}

// setRunning records the pid of an already-claimed game once a store client
// has handed it over. It reports whether the user asked to stop the game in
// the meantime, and may force it already; the state then stays "stopping".
func (t *Tracker) setRunning(gameID string, pid int) (stopping, canForce bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.active[gameID]; ok {
		e.pid = pid
		if e.stopping {
			return true, e.canForce
		}
		e.state = "running"
		e.message = e.note
	}
	return false, false
}

// setMessage updates the stored message for a tracked game.
func (t *Tracker) setMessage(gameID string, message types.Notice) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.active[gameID]; ok {
		e.message = message
	}
}

// Note leaves message on a game a store client runs, or is about to, for as
// long as it runs. WatchClient tells it with a second "running" event: the
// message it carries, which a start never does, says it is no other start.
func (t *Tracker) Note(gameID string, message types.Notice) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.active[gameID]; ok {
		e.note = message
		if e.state == "running" {
			e.message = message
		}
	}
}

// takeNote is a running game's note, once, or an empty one.
func (t *Tracker) takeNote(e *entry) types.Notice {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e.note.Message == "" || e.noteTold || e.stopping {
		return types.Notice{}
	}
	e.noteTold = true
	return e.note
}

// WithClientStatus polls a store-neutral status source while a client launch is pending.
func WithClientStatus(status func(time.Time) (*types.ClientStatus, error)) StartOption {
	return func(e *entry) { e.clientStatusFn = status }
}

// WithClientNotices says whether the client's status reaches the UI (issue
// #149). The status is polled either way: it drives the launch deadline and
// the idle grace, so a client that updates or compiles shaders for longer than
// the start timeout still starts the game. Off, the launch keeps its plain
// "Waiting for <client> to start the game" message and sends no status.
func WithClientNotices(on bool) StartOption {
	return func(e *entry) { e.clientNotices = on }
}

// StopAll stops every direct launch like Stop does, all at once (on app
// shutdown), and waits for them: the grace period, then SIGKILL and up to
// killWait for what is left to end. Steam games are owned by the Steam client
// and are left alone.
func (t *Tracker) StopAll() {
	t.mu.Lock()
	direct := map[string]*entry{}
	for gameID, e := range t.active {
		if e.cmd != nil {
			direct[gameID] = e
		}
	}
	t.mu.Unlock()
	// ErrNotRunning only means the game ended by itself meanwhile.
	for gameID := range direct {
		_ = t.Stop(gameID, false)
	}
	if waitEnded(direct, t.grace) {
		return
	}
	// Stop's own SIGKILL is due about now; the caller is about to exit, so don't
	// count on it.
	for gameID, e := range direct {
		select {
		case <-e.done:
		default:
			_ = t.Stop(gameID, true)
		}
	}
	waitEnded(direct, killWait)
}

// waitEnded waits until no entry is tracked any more, at most for limit.
func waitEnded(entries map[string]*entry, limit time.Duration) bool {
	timeout := time.After(limit)
	for _, e := range entries {
		select {
		case <-e.done:
		case <-timeout:
			return false
		}
	}
	return true
}

// WatchClient follows a game started through a store's own client (Steam).
// client names it in messages; find returns the game's PID, or 0 while it
// isn't running. It reports false when the game is already tracked. opts
// register on-exit hooks like StartDirect: they run after the final stopped
// event when the game actually ran (not when the client never started it),
// so after-session backups fire for client launches too.
func (t *Tracker) WatchClient(gameID, client string, find func() int, startTimeout time.Duration, opts ...StartOption) bool {
	if startTimeout <= 0 {
		startTimeout = clientStartTimeout
	}
	e := t.tryClaim(gameID, nil)
	if e == nil {
		return false
	}
	asked := time.Now()
	t.mu.Lock()
	for _, o := range opts {
		o(e)
	}
	delete(t.clientCrashed, gameID)
	t.mu.Unlock()
	about := map[string]string{"client": client}
	waiting := types.NewNotice("session.clientWaiting", "Waiting for "+client+" to start the game", about)
	e.events.Lock()
	if !t.userStopped(e) {
		t.setMessage(gameID, waiting)
		t.emit(noticeEvent(gameID, "starting", 0, waiting))
	}
	e.events.Unlock()
	go func() {
		defer t.clearEntry(gameID, e)
		deadline := time.Now().Add(startTimeout)
		capDeadline := time.Now().Add(2 * time.Hour)
		pid := 0
		var started time.Time
		worked := false
		var idleSince time.Time
		looked := time.Now()
		// giveUp ends a launch whose game never appeared. A client run tied
		// to it ends too (nothing else would stop it), and its last status
		// says why better than message. A stop already ended the run.
		giveUp := func(message types.Notice) {
			if t.userStopped(e) {
				t.emitEnd(e, false, types.SessionEvent{GameID: gameID, State: "stopped", Message: stoppedByUserMsg})
				return
			}
			if e.runGiveUp != nil {
				if e.clientStatusFn != nil {
					if st, err := e.clientStatusFn(asked); err == nil && st != nil && st.State == "idle" && st.Label != "" {
						message = types.Notice{Message: st.Label}
					}
				}
				go e.runGiveUp()
			}
			t.emitEnd(e, false, noticeEvent(gameID, "failed", 0, message))
		}
		for pid == 0 {
			if pid = find(); pid != 0 {
				break
			}
			select {
			case <-e.runExited:
				// The client run ended before the game appeared: nothing
				// will start it now.
				giveUp(types.NewNotice("session.clientExited", client+" exited before it started the game.", about))
				return
			default:
			}
			wait, stopAsked := t.pollEvery, e.stopAsked
			if t.userStopped(e) {
				wait, stopAsked = min(wait, stopPoll), nil
			}
			if e.clientStatusFn != nil {
				status, err := e.clientStatusFn(asked)
				// A busy client moves the deadlines by the time it was busy, however
				// often it is looked at.
				since := time.Since(looked)
				looked = looked.Add(since)
				if err == nil && status != nil {
					e.events.Lock()
					t.mu.Lock()
					changed := clientStatusChanged(e.clientStatus, status)
					if changed {
						e.clientStatus = status
					}
					told := e.clientNotices && !e.stopping
					t.mu.Unlock()
					if changed && told {
						ev := noticeEvent(gameID, "starting", 0, clientStatusNotice(client, status.State))
						ev.ClientStatus = status
						t.emit(ev)
					}
					e.events.Unlock()
					switch status.State {
					case "updating", "shaders", "downloading", "validating":
						worked = true
						idleSince = time.Time{}
						next := deadline.Add(since)
						if capDeadline.Before(next) {
							next = capDeadline
						}
						deadline = next
					case "signin":
						// The client is up and waits for the user (protocol
						// 1.23): pause the start deadline like an update,
						// but never past the signin ceiling from launch.
						worked = true
						idleSince = time.Time{}
						next := deadline.Add(since)
						if capDeadline.Before(next) {
							next = capDeadline
						}
						if ceil := asked.Add(t.signinCeiling); ceil.Before(next) {
							next = ceil
						}
						deadline = next
					case "idle":
						if worked && idleSince.IsZero() {
							idleSince = time.Now()
							deadline = idleSince.Add(t.idleGrace)
						}
					default:
						idleSince = time.Time{}
					}
				}
			}
			if worked && !idleSince.IsZero() && time.Since(idleSince) >= t.idleGrace {
				giveUp(types.NewNotice("session.clientFinished", client+" finished its work but didn't start the game. Press Play again.", about))
				return
			}
			if time.Now().After(deadline) {
				giveUp(types.NewNotice("session.clientNeverStarted", client+" never started the game. Check the "+client+" window for an update, a prompt or an error.", about))
				return
			}
			select {
			case <-e.runExited:
			case <-stopAsked:
			case <-time.After(wait):
			}
		}
		started = time.Now()
		e.events.Lock()
		stopping, canForce := t.setRunning(gameID, pid)
		if stopping {
			// Stop was requested while the client was still starting the game.
			t.emit(types.SessionEvent{GameID: gameID, State: "stopping", PID: pid, CanForce: canForce})
		} else {
			t.emit(types.SessionEvent{GameID: gameID, State: "running", PID: pid})
		}
		e.events.Unlock()
		if stopping {
			t.deliverPending(e)
		}
		for find() != 0 {
			e.events.Lock()
			if note := t.takeNote(e); note.Message != "" {
				t.emit(noticeEvent(gameID, "running", pid, note))
			}
			e.events.Unlock()
			// The end of a game being stopped must not wait for the usual look:
			// the user is told of it, and the stop of a client run's game gives
			// up soon after.
			if t.userStopped(e) {
				time.Sleep(stopPoll)
			} else {
				time.Sleep(pollEvery)
			}
		}
		stoppedByUser := t.userStopped(e)
		t.mu.Lock()
		if !stoppedByUser && time.Since(started) < t.clientQuick {
			t.clientCrashed[gameID] = asked
		} else {
			delete(t.clientCrashed, gameID)
		}
		t.mu.Unlock()
		t.mu.Lock()
		hooks := append([]func(ExitInfo){}, e.onExits...)
		t.mu.Unlock()
		t.emitStopped(gameID, e)
		for _, h := range hooks {
			h(ExitInfo{Stopped: stoppedByUser})
		}
	}()
	return true
}

// clientStatusNotice says what a store client does before the game starts.
func clientStatusNotice(client, state string) types.Notice {
	about := map[string]string{"client": client}
	message := client + " is " + state
	switch state {
	case "updating":
		return types.NewNotice("session.clientUpdating", message, about)
	case "shaders":
		return types.NewNotice("session.clientShaders", message, about)
	case "downloading":
		return types.NewNotice("session.clientDownloading", message, about)
	case "validating":
		return types.NewNotice("session.clientValidating", message, about)
	case "launching":
		return types.NewNotice("session.clientLaunching", message, about)
	case "signin":
		return types.NewNotice("session.clientSignin", message, about)
	default: // idle, or a state this core doesn't know
		return types.NewNotice("session.clientWaiting", "Waiting for "+client+" to start the game", about)
	}
}

func noticeEvent(gameID, state string, pid int, n types.Notice) types.SessionEvent {
	return types.SessionEvent{GameID: gameID, State: state, PID: pid, Message: n.Message, Code: n.Code, Params: n.Params}
}

func clientStatusChanged(previous, current *types.ClientStatus) bool {
	if previous == nil || current == nil || previous.State != current.State {
		return true
	}
	if previous.Progress == nil || current.Progress == nil {
		return previous.Progress != current.Progress
	}
	return abs(*previous.Progress-*current.Progress) >= 0.01-1e-9
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// StartDirect runs cmd and follows it until exit. Output goes to a per-game
// log file under ~/.local/share/platypus/logs so failed launches can be diagnosed.
// shown is the command line written to the log, with secrets redacted.
// redact holds the launch spec's secret prefixes; the game's own stdout is
// filtered with the same prefixes so echoed secrets reach neither the log
// file nor the failure message (CORE-4).
// It claims the game before starting so concurrent launches can't both run;
// losers get ErrAlreadyRunning and never start a process.
func (t *Tracker) StartDirect(gameID string, cmd *exec.Cmd, shown string, redact []string, opts ...StartOption) (int, error) {
	e := t.tryClaim(gameID, cmd)
	if e == nil {
		return 0, fmt.Errorf("game %s %w", gameID, ErrAlreadyRunning)
	}
	t.mu.Lock()
	for _, o := range opts {
		o(e)
	}
	delete(t.crashed, gameID)
	t.mu.Unlock()
	prepareForStop(cmd, e)
	tail := &tailBuffer{}
	log, logPath, logErr := t.openLog(gameID)
	var out io.Writer
	var flush func()
	if len(redact) == 0 {
		if logErr == nil {
			fmt.Fprintf(log, "\n=== %s · %s\n", time.Now().Format(time.RFC3339), shown)
			out = io.MultiWriter(&limitWriter{w: log, left: maxSessionLog}, tail)
		} else {
			out = tail
		}
	} else {
		var lw, tw *redactWriter
		if logErr == nil {
			fmt.Fprintf(log, "\n=== %s · %s\n", time.Now().Format(time.RFC3339), shown)
			lw = &redactWriter{w: &limitWriter{w: log, left: maxSessionLog}, prefixes: redact}
			tw = &redactWriter{w: tail, prefixes: redact}
			out = io.MultiWriter(lw, tw)
		} else {
			tw = &redactWriter{w: tail, prefixes: redact}
			out = tw
		}
		flush = func() {
			if lw != nil {
				lw.Flush()
			}
			tw.Flush()
		}
	}
	cmd.Stdout = out
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		if log != nil {
			_ = log.Close()
		}
		t.clearEntry(gameID, e)
		return 0, err
	}
	pid := cmd.Process.Pid
	assignGameJob(pid)
	e.events.Lock()
	t.mu.Lock()
	e.cmd = cmd
	e.pid = pid
	if !e.stopping {
		e.state = "running"
	}
	stopping := e.stopping
	t.mu.Unlock()
	if stopping {
		// Stop arrived between the claim and the process start.
		t.emit(types.SessionEvent{GameID: gameID, State: "stopping", PID: pid})
	} else {
		t.emit(types.SessionEvent{GameID: gameID, State: "running", PID: pid})
	}
	e.events.Unlock()
	if stopping {
		t.deliverPending(e)
	}
	started := time.Now()
	go func() {
		// Wait also waits for the output copy to finish, so closing after is safe.
		err := cmd.Wait()
		if t.userStopped(e) {
			waitGameJob(pid)
		}
		releaseGameJob(pid)
		if flush != nil {
			flush()
		}
		if log != nil {
			_ = log.Close()
		}
		stoppedByUser := t.userStopped(e)
		t.clearEntry(gameID, e)
		failed := !stoppedByUser && err != nil && time.Since(started) < quickExit
		// Abnormal for the crash hints (issue #46): a non-zero exit or a very
		// short run that the user didn't stop.
		if abnormal := !stoppedByUser && (err != nil || time.Since(started) < quickExit); abnormal && logPath != "" {
			t.mu.Lock()
			t.crashed[gameID] = logPath
			t.mu.Unlock()
		}
		t.mu.Lock()
		hooks := append([]func(ExitInfo){}, e.onExits...)
		t.mu.Unlock()
		if len(hooks) > 0 {
			info := ExitInfo{Stopped: stoppedByUser, Failed: failed}
			defer func() {
				for _, h := range hooks {
					h(info)
				}
			}()
		}
		if stoppedByUser {
			// A stop by the user is never a failed launch, however fast the exit.
			t.emitEnd(e, true, types.SessionEvent{GameID: gameID, State: "stopped", Message: stoppedByUserMsg})
			return
		}
		if failed {
			msg := strings.TrimSpace(tail.String())
			if msg == "" {
				msg = err.Error()
			}
			if logPath != "" {
				msg += " (log: " + logPath + ")"
			}
			t.emitEnd(e, true, types.SessionEvent{GameID: gameID, State: "failed", Message: msg})
			return
		}
		t.emitEnd(e, true, types.SessionEvent{GameID: gameID, State: "stopped"})
	}()
	return pid, nil
}

// redactWriter filters secret values out of a game's output stream. Every
// occurrence of a prefix is kept, but the token that follows it (up to the
// next whitespace or quote) is replaced with "***", mirroring RedactArgs.
//
// The mutex covers the case OpenSessionLog creates: the tracker flushes and
// closes the log when the session ends, while a store client outliving the
// game (protocol 1.20) still writes to the same log (#215).
type redactWriter struct {
	mu       sync.Mutex
	w        io.Writer
	prefixes []string
	pending  []byte
}

func (r *redactWriter) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending = append(r.pending, p...)
	for {
		i := indexByte(r.pending, '\n')
		if i < 0 {
			break
		}
		line := redactTokens(string(r.pending[:i+1]), r.prefixes)
		if _, err := io.WriteString(r.w, line); err != nil {
			return len(p), err
		}
		r.pending = append([]byte(nil), r.pending[i+1:]...)
	}
	return len(p), nil
}

// Flush redacts and writes any trailing output without a newline.
func (r *redactWriter) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pending) == 0 {
		return
	}
	_, _ = io.WriteString(r.w, redactTokens(string(r.pending), r.prefixes))
	r.pending = nil
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

// redactTokens replaces prefix+token with prefix+"***" for every prefix
// occurrence with a non-empty token after it.
func redactTokens(s string, prefixes []string) string {
	for _, p := range prefixes {
		if p == "" {
			continue
		}
		var b strings.Builder
		b.Grow(len(s))
		rest := s
		for {
			i := strings.Index(rest, p)
			if i < 0 {
				b.WriteString(rest)
				break
			}
			b.WriteString(rest[:i+len(p)])
			rest = rest[i+len(p):]
			j := 0
			for j < len(rest) && !isTokenEnd(rest[j]) {
				j++
			}
			if j > 0 {
				b.WriteString("***")
			}
			rest = rest[j:]
		}
		s = b.String()
	}
	return s
}

func isTokenEnd(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '"', '\'', '`':
		return true
	}
	return false
}

// tailBuffer keeps the last few KB written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

const tailMax = 2048

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > tailMax {
		b.buf = b.buf[len(b.buf)-tailMax:]
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// FindSteamGame returns the PID of Steam's reaper for appID, or 0.
func FindSteamGame(appID string) int {
	return FindByCmdline("SteamLaunch", "AppId="+appID+"\x00")
}

// FindByCmdline returns the PID of a process whose command line contains
// every part, or 0. Arguments in /proc/<pid>/cmdline are NUL-separated.
func FindByCmdline(parts ...string) int {
	if len(parts) == 0 {
		return 0
	}
	self := os.Getpid()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
next:
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		for _, p := range parts {
			if !bytes.Contains(cmdline, []byte(p)) {
				continue next
			}
		}
		return pid
	}
	return 0
}

func openLog(gameID string) (*os.File, string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, "", err
	}
	return openLogIn(filepath.Join(datadir.Path(home), "logs"), gameID)
}

// openLog is the tracker's session log: openLogIn(t.logDir) when set (issue
// #41), else the default folder.
func (t *Tracker) openLog(gameID string) (*os.File, string, error) {
	t.mu.Lock()
	dir := t.logDir
	t.mu.Unlock()
	if dir == "" {
		return openLog(gameID)
	}
	return openLogIn(dir, gameID)
}

// maxSessionLog bounds one session's log (issue #46). Wine's stderr can grow
// without limit; the crash hints read the whole file, so it stays small.
const maxSessionLog = 4 << 20

// limitWriter passes writes to w until left bytes are written, then drops the
// rest and says so once.
type limitWriter struct {
	w    io.Writer
	left int64
	cut  bool
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.left <= 0 {
		if !l.cut {
			l.cut = true
			fmt.Fprintln(l.w, "[log truncated]")
		}
		return len(p), nil
	}
	chunk := p
	if int64(len(chunk)) > l.left {
		chunk = chunk[:l.left]
	}
	n, err := l.w.Write(chunk)
	l.left -= int64(n)
	if err != nil {
		return n, err
	}
	return len(p), nil
}

// openLogIn opens gameID's log for one session: it starts empty, so the file
// is the last launch's output only (issue #46).
func openLogIn(dir, gameID string) (*os.File, string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, gameID+".log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	return f, path, err
}

// OpenSessionLog opens the game's session log for a launch whose output the
// tracker doesn't capture itself (a wine-client launch's client command,
// protocol 1.20): one empty file per session, secrets redacted like
// StartDirect, capped like every session log. Attach it with
// WithSessionLog; the tracker closes it when the launch ends.
func (t *Tracker) OpenSessionLog(gameID, header string, redact []string) (io.WriteCloser, error) {
	log, _, err := t.openLog(gameID)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(log, "\n=== %s · %s\n", time.Now().Format(time.RFC3339), header)
	out := &limitWriter{w: log, left: maxSessionLog}
	tw := &redactWriter{w: out, prefixes: redact}
	return &flushWriteCloser{tw: tw, c: log}, nil
}

// flushWriteCloser redacts trailing output without a newline on close.
type flushWriteCloser struct {
	tw *redactWriter
	c  io.Closer
}

func (f *flushWriteCloser) Write(p []byte) (int, error) { return f.tw.Write(p) }

func (f *flushWriteCloser) Close() error {
	f.tw.Flush()
	return f.c.Close()
}
