package session

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"platypus/internal/types"
)

const (
	// How long a game gets to exit after SIGTERM before the whole process
	// tree is killed. Half way through, the user may force it (offerForce).
	defaultGrace = 6 * time.Second

	// How long StopAll waits for killed games to be reaped.
	killWait = 2 * time.Second

	// How long a client gets to say that its game ended, once a stop closed
	// or killed it, before the whole client run is ended.
	clientEndWait = 30 * time.Second

	// How long a stop that finds no process of the game's waits for the client
	// to report its end, before the whole client run is ended: two polls.
	noGameWait = 2 * pollEvery

	// How often a stop of a client run's game, and the session of any game
	// being stopped, look at it.
	stopPoll = 200 * time.Millisecond

	// Shown as the reason of a "stopped" event when the user asked for it.
	stoppedByUserMsg = "Stopped by user"

	// Every direct launch carries PLATYPUS_SESSION=<random token> in its
	// environment. Children inherit it, so a forced stop can find
	// descendants that daemonized out of the process group (wineserver)
	// without matching on process names.
	tokenEnv = "PLATYPUS_SESSION"
)

// ErrNotRunning is returned by Stop when the game isn't tracked.
var ErrNotRunning = errors.New("is not running")

// StartOption tweaks one direct launch.
type StartOption func(*entry)

// WithStopHook registers extra work for stopping the game, called once per
// kill attempt: force is false with the graceful SIGTERM and true with the
// final SIGKILL. It runs off the caller's goroutine, and the final call doesn't
// wait for a graceful one that is still at it. Wine games use it to ask the
// prefix's wineserver to terminate.
func WithStopHook(hook func(force bool)) StartOption {
	return func(e *entry) { e.hook = hook }
}

// WithClientRun ties a client-watched launch to the client run that starts
// its game (an isolated client, protocol 1.26): the user stopping it before
// the game appeared calls stop, the tracker giving up on the game calls
// giveUp, both off the caller's goroutine, and the run exiting (exited
// closes) before the game appeared ends the launch at once instead of at
// its start timeout.
func WithClientRun(exited <-chan struct{}, stop func(force bool), giveUp func()) StartOption {
	return func(e *entry) { e.runExited, e.runStop, e.runGiveUp = exited, stop, giveUp }
}

// ClientGame is what tells a game from the client that runs it (WithClientGame).
type ClientGame struct {
	Dir       string // the game's install folder, symlinks resolved
	ClientDir string // the client's own folder, symlinks resolved
	Client    string // the client's name, for the user
	// Close asks the windows of these programs (file names) to close.
	Close func(programs []string)
	// Unfollowed says that nothing reports the game's end any more: the plugin
	// that followed it is gone.
	Unfollowed func() bool
}

// WithClientGame makes a stop close the game of a client run (WithClientRun),
// not the run: the client stays up to finish, syncing the saves say, and quits
// as after any game. The game's processes are those whose program is in its
// folder. Their windows are asked to close, so the game can save; what still
// runs after the grace period is killed. The run is ended as without this
// option when the client doesn't report the end: within noGameWait when no
// process is the game's, else within clientEndWait, or at once when the game
// is unfollowed.
func WithClientGame(game ClientGame) StartOption {
	return func(e *entry) { e.clientGame = &game }
}

// WithSessionLog attaches an output log to the launch (a wine-client
// launch's client command, protocol 1.20). The tracker closes it when the
// launch is no longer tracked, on every path out of WatchClient and
// StartDirect.
func WithSessionLog(w io.WriteCloser) StartOption {
	return func(e *entry) { e.sessLog = w }
}

// ExitInfo says how a direct launch ended.
type ExitInfo struct {
	// Stopped: the user asked Platypus to stop it.
	Stopped bool
	// Failed: it died within moments of starting with an error, so it never
	// really ran.
	Failed bool
}

// WithOnExit registers a callback for when the launch's process has ended and
// the game is no longer tracked. It runs on the tracker's goroutine after the
// final session event, so it must return quickly (start a goroutine for real
// work). It does not run when the process never started. Several hooks may be
// registered; they run in registration order (issue #42: the cloud push
// first, the save backup second).
func WithOnExit(fn func(ExitInfo)) StartOption {
	return func(e *entry) { e.onExits = append(e.onExits, fn) }
}

// WithOnEnd registers what must be undone before anyone hears that the session
// ended, however it ended: who acts on the last event finds it done. ran is
// false when a store client never started the game; that client may still run.
func WithOnEnd(fn func(ran bool)) StartOption {
	return func(e *entry) { e.onEnd = fn }
}

// prepareForStop puts the launch in its own process group (so a stop reaches
// wrappers, Wine and the game, and never Platypus) and tags its environment.
func prepareForStop(cmd *exec.Cmd, e *entry) {
	prepareProcess(cmd)
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return
	}
	token := hex.EncodeToString(b[:])
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, tokenEnv+"="+token)
	e.token = token
}

// Stop asks a tracked game to quit: SIGTERM to its processes, then SIGKILL
// once the grace period has passed. With force it kills right away. It returns
// as soon as the request is delivered; the "stopped" event reports the end.
// Stopping a game that is already stopping is a no-op (unless force is set).
// A game a store client is still starting is stopped as soon as it appears.
func (t *Tracker) Stop(gameID string, force bool) error {
	t.mu.Lock()
	e, ok := t.active[gameID]
	t.mu.Unlock()
	if !ok {
		return fmt.Errorf("game %s %w", gameID, ErrNotRunning)
	}
	e.events.Lock()
	t.mu.Lock()
	if e.ended {
		t.mu.Unlock()
		e.events.Unlock()
		return fmt.Errorf("game %s %w", gameID, ErrNotRunning)
	}
	first := !e.stopping
	if first {
		e.stopping, e.state, e.message = true, "stopping", types.Notice{}
		close(e.stopAsked)
	}
	if force {
		e.forceReq = true
	}
	pid, runStop := e.pid, e.runStop
	t.mu.Unlock()
	if first {
		t.emit(types.SessionEvent{GameID: gameID, State: "stopping", PID: pid})
	}
	e.events.Unlock()

	// Before the game appeared, only the end of its client run can be forced.
	if first && !force && pid == 0 && runStop != nil {
		go t.offerForceUnstarted(e)
	}
	switch {
	case pid == 0 && runStop != nil:
		// The client run hasn't started the game yet: end the run, once
		// (again only to force it).
		if first || force {
			go runStop(force)
		}
	case pid == 0:
		// The process isn't known yet; its starter delivers the request.
	case force:
		go t.kill(e, true)
	case first:
		t.deliver(e)
	}
	return nil
}

// offerForce offers a forced stop to the user, with note, or withdraws it. A
// plain stop offers it when the game is still there half way through the grace
// period, and withdraws it once the game is gone, however long the session goes
// on. pid is the one the caller knows: once the game appeared, the offer is up
// to who stops it.
func (t *Tracker) offerForce(e *entry, pid int, on bool, note types.Notice) {
	e.events.Lock()
	defer e.events.Unlock()
	t.mu.Lock()
	if e.ended || e.pid != pid || (e.canForce == on && e.message.Code == note.Code) {
		t.mu.Unlock()
		return
	}
	e.canForce, e.message = on, note
	ev := noticeEvent(e.gameID, "stopping", pid, note)
	t.mu.Unlock()
	ev.CanForce = on
	t.emit(ev)
}

// offerForceUnstarted offers a forced stop of a launch whose game still hasn't
// appeared half way through the grace period.
func (t *Tracker) offerForceUnstarted(e *entry) {
	select {
	case <-e.done:
		return
	case <-e.runExited:
		return
	case <-time.After(t.grace / 2):
	}
	t.offerForce(e, 0, true, types.Notice{})
}

// deliverPending sends a stop that was requested before the pid was known.
func (t *Tracker) deliverPending(e *entry) {
	t.mu.Lock()
	force := e.forceReq
	t.mu.Unlock()
	if force {
		go t.kill(e, true)
		return
	}
	t.deliver(e)
}

// deliver sends SIGTERM and schedules the SIGKILL fallback, unless closing
// the game alone is enough (stopClientGame). The offer to force the stop and
// the SIGKILL count from here, however long the polite request takes: a game
// that appears long after the stop has its whole grace period too.
func (t *Tracker) deliver(e *entry) {
	t.mu.Lock()
	pid := e.pid
	t.mu.Unlock()
	asked := time.Now()
	offerAt, killAt := asked.Add(t.grace/2), asked.Add(t.grace)
	go func() {
		found := false
		if e.clientGame != nil {
			var ended bool
			if ended, found = t.stopClientGame(e); ended {
				return
			}
			killAt = time.Now().Add(t.grace) // the client's own, to end the run
		}
		go t.kill(e, false)
		select {
		case <-e.done:
			return
		case <-time.After(time.Until(offerAt)):
		}
		if !found { // else stopClientGame offered it for as long as the game was there
			t.offerForce(e, pid, true, types.Notice{})
		}
		select {
		case <-e.done:
		case <-time.After(time.Until(killAt)):
			t.kill(e, true)
		}
	}()
}

// stopClientGame stops the game of a client run and leaves its client up (see
// WithClientGame). It returns once the session ended, or with ended false when
// the run has to end instead. found is whether a process was the game's.
func (t *Tracker) stopClientGame(e *entry) (ended, found bool) {
	t.mu.Lock()
	run, game := e.pid, e.clientGame
	t.mu.Unlock()
	var kill time.Time // set once the game is asked to close
	// No process may only mean that the game just ended: its client reports
	// that seconds later, and may be syncing the saves already.
	giveUp := time.Now().Add(noGameWait)
	for time.Now().Before(giveUp) {
		pids, programs := gameProcesses(run, game)
		switch {
		case len(pids) == 0:
			t.offerForce(e, run, false, types.Notice{})
			if game.Unfollowed() {
				return false, found
			}
		case !found:
			found = true
			if len(programs) > 0 {
				go game.Close(programs) // it may take seconds
			}
			kill = time.Now().Add(t.grace)
			giveUp = kill.Add(t.clientEnd)
		case time.Now().After(kill.Add(-t.grace / 2)):
			var note types.Notice
			if !game.Unfollowed() {
				note = types.NewNotice("session.clientFinishing",
					"The game is closing, then "+game.Client+" finishes in the background (syncing your saves, for example), which can take a few minutes. Forcing the stop now closes "+game.Client+" too, before it can do that.",
					map[string]string{"client": game.Client})
			}
			t.offerForce(e, run, true, note)
			if time.Now().Before(kill) {
				break
			}
			for _, pid := range pids {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
		select {
		case <-e.done:
			return true, found
		case <-time.After(stopPoll):
		}
	}
	return false, found
}

// kill signals the game's processes: the whole process group for direct
// launches, the watched process and its descendants for client launches. The
// store client itself is never part of either.
func (t *Tracker) kill(e *entry, force bool) {
	select {
	case <-e.done:
		return
	default:
	}
	t.mu.Lock()
	pid, direct, token, hook := e.pid, e.cmd != nil, e.token, e.hook
	t.mu.Unlock()
	if pid == 0 {
		return
	}
	killProcesses(pid, direct, token, force)
	if hook != nil {
		hook(force)
	}
}

// userStopped reports whether the user asked to stop this launch.
func (t *Tracker) userStopped(e *entry) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return e.stopping
}

// emitStopped reports the end of a client-watched game.
func (t *Tracker) emitStopped(gameID string, e *entry) {
	ev := types.SessionEvent{GameID: gameID, State: "stopped"}
	if t.userStopped(e) {
		ev.Message = stoppedByUserMsg
	}
	t.emitEnd(e, true, ev)
}

// emitEnd sends a session's last event, "stopped" or "failed", once WithOnEnd
// has undone what the session held. ran is false for a client launch whose
// game never appeared.
func (t *Tracker) emitEnd(e *entry, ran bool, ev types.SessionEvent) {
	e.events.Lock()
	t.mu.Lock()
	e.ended = true
	t.mu.Unlock()
	e.events.Unlock()
	if e.onEnd != nil {
		e.onEnd(ran)
	}
	t.emit(ev)
}
