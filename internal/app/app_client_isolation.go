package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/clientns"
	"platypus/internal/jobs"
	"platypus/internal/jsonrpc"
	"platypus/internal/plugins"
	"platypus/internal/session"
	"platypus/internal/stores"
	"platypus/internal/types"
)

// Bridge call bounds (protocol 1.26): a call's timeoutMs defaults to 30 s
// and is capped at 10 min; the core waits a little longer than that, so the
// helper's own timeout answers first with its precise error.
const (
	bridgeDefaultTimeout = 30 * time.Second
	bridgeMaxTimeout     = 10 * time.Minute
	bridgeGrace          = 5 * time.Second
	bridgeMaxCallID      = 128
)

// clientProc is a started client command, reaped as soon as it exits.
type clientProc struct {
	cmd    *exec.Cmd
	grace  time.Duration // what a plain stop leaves it before SIGKILL
	exited chan struct{} // closed once reaped
	err    error         // how it exited, once exited is closed
}

func newClientProc(cmd *exec.Cmd, grace time.Duration) *clientProc {
	p := &clientProc{cmd: cmd, grace: grace, exited: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.exited)
	}()
	return p
}

// stop ends the command's process group, at once with force. Once reaped,
// nothing is signaled: its pid may be another process's by then.
func (p *clientProc) stop(force bool) {
	select {
	case <-p.exited:
		return
	default:
	}
	grace := p.grace
	if force {
		grace = 0
	}
	killProcessTreeAfter(p.cmd, grace)
}

// startClientCommand starts a client command (a wine-client launch, a
// clientRun or an opened client) and returns the process to wait on and
// stop. Without isolation that is cmd itself. With it (protocol 1.26) it is
// unshare, the parent of the namespace's helper: it exits with the client,
// and the kernel then ends the namespace; when the spec bridges a page the
// run gets a run id and the plugin hears client.bridgeState. Isolation
// never falls back to the host network: a plugin below 1.26, a missing tool
// or blocked user namespaces refuse the start. jobID names the clientRun
// job, if any. The returned run is nil without a bridge.
func (a *App) startClientCommand(cmd *exec.Cmd, iso *stores.Isolation, source, client, jobID string) (*clientProc, *bridgeRun, error) {
	if iso == nil {
		if err := cmd.Start(); err != nil {
			return nil, nil, err
		}
		return newClientProc(cmd, clientStopGrace), nil, nil
	}
	if !a.plugins.Runtime(source).Speaks(plugins.IsolationVersion) {
		return nil, nil, apperr.New("plugin.tooOld", fmt.Sprintf("%s asked for an isolated client but speaks an older protocol", client), map[string]string{"name": client})
	}
	check := a.isolationCheck
	if check == nil {
		check = clientns.Check
	}
	if err := check(); err != nil {
		var u *clientns.Unavailable
		if !errors.As(err, &u) {
			return nil, nil, err
		}
		if u.Detail != "" {
			a.warnf("isolation for %s: %s", source, u.Detail)
		}
		if u.Tool != "" {
			return nil, nil, apperr.New("client.isolationTool",
				fmt.Sprintf("%s needs %s to run its client isolated; install it and try again", client, u.Tool),
				map[string]string{"client": client, "tool": u.Tool})
		}
		return nil, nil, apperr.New("client.isolationBlocked",
			fmt.Sprintf("the system blocks the isolation Platypus needs, so %s games can't be read or started hidden; on Ubuntu, AppArmor does (sysctl kernel.apparmor_restrict_unprivileged_userns = 1): an administrator can allow it by setting that to 0, for every app (a fix is tracked in Platypus issue #10)", client),
			map[string]string{"client": client})
	}
	start := a.isolatedStart
	if start == nil {
		start = clientns.Start
	}
	if iso.Bridge == nil {
		box, err := start(cmd, clientns.Options{})
		if err != nil {
			return nil, nil, err
		}
		return newClientProc(box.Cmd, isolatedStopGrace), nil, nil
	}
	run := a.bridges.add(source, jobID)
	a.bridgeNotify(source, "client.bridgeState", plugins.BridgeState{Run: run.id, State: "started", JobID: jobID})
	box, err := start(cmd, clientns.Options{
		Bridge: iso.Bridge,
		OnEvent: func(data string) {
			a.bridgeNotify(source, "client.bridgeEvent", plugins.BridgeEvent{Run: run.id, Data: data})
		},
		OnAttached: func() {
			run.whenBoxed(func() {
				a.bridgeNotify(source, "client.bridgeState", plugins.BridgeState{Run: run.id, State: "attached", JobID: jobID})
			})
		},
		OnExited: func() {
			run.finishing.Store(true)
			run.whenBoxed(func() {
				a.bridgeNotify(source, "client.bridgeState", plugins.BridgeState{Run: run.id, State: "finishing", JobID: jobID})
			})
		},
		OnClosed: func() { a.closeBridgeRun(run, jobID) },
	})
	if err != nil {
		a.closeBridgeRun(run, jobID)
		return nil, nil, err
	}
	run.proc = newClientProc(box.Cmd, isolatedStopGrace) // before the box admits calls
	run.setBox(box)
	return run.proc, run, nil
}

// closeWindowsTimeout bounds asking a game's windows to close: a Wine process
// starts, posts its messages and exits.
const closeWindowsTimeout = 5 * time.Second

// clientGameStop makes a stop close the game an isolated client run started
// and leave its client up, to sync the saves and quit as after any game. nil
// when the game can't be told from its client by its folder, or when the
// run isn't plain Wine: a Proton script would wait for the prefix to empty.
// Stopping then ends the whole run.
func (a *App) clientGameStop(game types.Game, cl *stores.ClientLaunch, client *exec.Cmd, run *bridgeRun) session.StartOption {
	wine := slices.Index(client.Args, cl.Wine.Exe) // what comes before runs it
	dir, err := filepath.EvalSymlinks(game.InstallDir)
	if err != nil || !filepath.IsAbs(dir) || wine < 0 || !cl.Wine.Isolation.PlainWine {
		return nil
	}
	exe, err := filepath.EvalSymlinks(cl.Wine.Exe)
	if err != nil || strings.HasPrefix(exe, dir+string(filepath.Separator)) {
		return nil
	}
	return session.WithClientGame(session.ClientGame{
		Dir: dir, ClientDir: filepath.Dir(exe), Client: cl.Client,
		Close: func(programs []string) {
			if err := a.closeWindows(run.proc, client, client.Args[:wine], programs); err != nil {
				a.warnf("stop %s: asking its windows to close: %v", game.ID, err)
			}
		},
		Unfollowed: run.orphaned.Load,
	})
}

// closeWindows asks the windows of an isolated run's programs to close, like
// their close button: Wine's taskkill without /F posts them WM_CLOSE. It runs
// as the client does (wine, the same environment and log) and inside the run,
// where the prefix's Wine server is.
func (a *App) closeWindows(run *clientProc, client *exec.Cmd, wine, programs []string) error {
	enter := a.enterRun
	if enter == nil {
		enter = enterNamespaces
	}
	args := slices.Concat(enter(run.cmd.Process.Pid), wine, []string{"taskkill"})
	for _, p := range programs {
		args = append(args, "/IM", p)
	}
	ctx, cancel := context.WithTimeout(a.ctxOrBackground(), closeWindowsTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env, cmd.Stdout, cmd.Stderr = client.Env, client.Stdout, client.Stderr
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

// enterNamespaces is nsenter (util-linux, like the unshare that made them)
// into the namespaces of an isolated run, from its unshare process: that one
// stayed in the host's PID namespace, and its children are in the run's.
func enterNamespaces(pid int) []string {
	ns := fmt.Sprintf("/proc/%d/ns/", pid)
	return []string{"nsenter", "--preserve-credentials", "--user=" + ns + "user", "--net=" + ns + "net",
		"--mount=" + ns + "mnt", "--pid=" + ns + "pid_for_children", "--"}
}

// closeBridgeRun ends a bridge run: no new calls, every pending call
// answered, then client.bridgeState "closed".
func (a *App) closeBridgeRun(run *bridgeRun, jobID string) {
	run.close()
	a.bridgeNotify(run.source, "client.bridgeState", plugins.BridgeState{Run: run.id, State: "closed", JobID: jobID})
	a.bridges.remove(run)
	if a.jobs != nil {
		a.jobs.Wake() // what waited for the client (jobWaits)
	}
	// A launch's run may have read the library, or learnt that the game needs
	// an update, and so may a job's that was cut short. A job that finishes
	// lists the store by itself (jobFinished).
	if jobID == "" || a.jobCutShort(run.source, jobID) {
		a.invalidateLibrary(run.source)
		a.clientChanged(run.source)
	}
}

// jobCutShort says whether job was canceled or paused (or already queued again)
// in a store whose client reads the library. A plain check changes nothing
// there. The game's disk entry goes too: the job may have written its files.
func (a *App) jobCutShort(source, job string) bool {
	if a.jobs == nil || !a.refreshesLibrary(source) {
		return false
	}
	for _, j := range a.jobs.List() {
		if j.ID == job && j.State != jobs.StateRunning && (j.Kind != jobs.KindVerify || j.Repair) {
			a.invalidateDiskGame(j.GameID)
			return true
		}
	}
	return false
}

// bridgeNotify sends one bridge notification to the plugin. A plugin that
// is gone gets nothing (its run outlives it only until the client exits).
// Payloads carry tickets and session ids: only the method reaches the log.
func (a *App) bridgeNotify(source, method string, params any) {
	if a.plugins == nil {
		return
	}
	if err := a.plugins.Notify(source, method, params); err != nil {
		a.warnf("isolation: %s to %s: %v", method, source, err)
	}
}

// bridgeRequest handles a plugin's client.bridgeCall, client.bridgeSwap or
// client.bridgeStop (protocol 1.26), on its own goroutine. Each is answered by exactly one
// client.bridgeResult with its callId: calls run concurrently, and a result
// may reach the plugin before or after events the call caused. A request
// without a usable callId can't be answered and is dropped.
func (a *App) bridgeRequest(source, method string, params json.RawMessage) {
	if !a.plugins.Runtime(source).Speaks(plugins.IsolationVersion) {
		return
	}
	var req plugins.BridgeCall
	if err := json.Unmarshal(params, &req); err != nil || req.CallID == "" || len(req.CallID) > bridgeMaxCallID {
		a.warnf("isolation: %s from %s without a usable callId", method, source)
		return
	}
	answer := func(value json.RawMessage, code int, msg string) {
		res := plugins.BridgeResult{CallID: req.CallID, Value: value}
		if code != 0 {
			res.Value, res.Error = nil, &plugins.BridgeError{Code: code, Message: msg}
		}
		a.bridgeNotify(source, "client.bridgeResult", res)
	}
	if method == "client.bridgeCall" && req.Function == "" {
		answer(nil, jsonrpc.CodeInvalidParams, "a bridge call needs a function")
		return
	}
	if req.TimeoutMs < 0 {
		answer(nil, jsonrpc.CodeInvalidParams, "timeoutMs must not be negative")
		return
	}
	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	if timeout == 0 {
		timeout = bridgeDefaultTimeout
	}
	timeout = min(timeout, bridgeMaxTimeout)
	run := a.bridges.find(source, req.Run)
	if run == nil {
		answer(nil, codeUnavailable, "no isolated client run with a bridge")
		return
	}
	box, why := run.begin()
	if box == nil {
		answer(nil, codeUnavailable, why)
		return
	}
	go func() {
		defer run.end()
		ctx, cancel := context.WithTimeout(a.ctxOrBackground(), timeout+bridgeGrace)
		defer cancel()
		var value json.RawMessage
		var err error
		switch method {
		case "client.bridgeStop":
			// The client didn't quit when the plugin asked it to: stop the
			// run like a canceled command (the helper's process group; the
			// helper takes the namespace down). The plugin ends its job.
			run.stopped.Store(true)
			if !run.finishing.Load() {
				run.proc.stop(false)
				break
			}
			// The client did quit: what it left (its updater, say) ends the
			// run in its own time.
			select {
			case <-run.proc.exited:
			case <-time.After(timeout): // no helper answers first here
				err = &jsonrpc.Error{Code: codeUnavailable, Message: "what the client left still runs"}
			case <-ctx.Done():
				err = ctx.Err()
			}
		case "client.bridgeSwap":
			err = box.Swap(ctx, timeout)
		default:
			value, err = box.Call(ctx, req.Function, req.Args, timeout)
		}
		var rpcErr *jsonrpc.Error
		switch {
		case err == nil:
			answer(value, 0, "")
		case errors.Is(err, jsonrpc.ErrClosed):
			answer(nil, codeUnavailable, "the client exited")
		case errors.As(err, &rpcErr):
			answer(nil, rpcErr.Code, rpcErr.Message)
		case ctx.Err() != nil:
			answer(nil, codeUnavailable, "the bridge call timed out")
		default:
			answer(nil, jsonrpc.CodeInternalError, err.Error())
		}
	}()
}

// codeUnavailable is the protocol's "unavailable right now" error code.
const codeUnavailable = -32002

// bridgeRun is one isolated client run with a page bridge, until its
// client exits and every pending call was answered.
type bridgeRun struct {
	id     string
	source string
	job    string // the clientRun job it runs for, or ""
	seq    int
	proc   *clientProc // set before box

	mu     sync.Mutex
	box    *clientns.Box // nil until Start returned
	held   []func()      // what waits for box (whenBoxed)
	closed bool
	calls  sync.WaitGroup

	// stopped: the plugin stopped the run (client.bridgeStop). finishing:
	// the client exited by itself, and only the user cuts short what it
	// left.
	stopped, finishing atomic.Bool
	// A run that starts a game (startClient): playing is the plugin's last
	// word on the game, and orphaned says the plugin that drove it is gone.
	game              string // under mu
	playing, orphaned atomic.Bool
}

// launches makes r the run that starts game.
func (r *bridgeRun) launches(game string) {
	r.mu.Lock()
	r.game = game
	r.mu.Unlock()
}

// giveUp ends a launch's run nobody needs any more, unless its client
// already exited by itself.
func (r *bridgeRun) giveUp() {
	if !r.finishing.Load() {
		r.proc.stop(false)
	}
}

// orphan is a launch's run losing the plugin that drove it: nothing would
// ask its client to quit, so the run ends, except under a running game.
// That one is returned: nothing reports its end any more, only the user can.
func (r *bridgeRun) orphan() (unfollowed string) {
	r.mu.Lock()
	game := r.game
	r.mu.Unlock()
	if game == "" {
		return ""
	}
	r.orphaned.Store(true)
	if r.playing.Load() {
		return game
	}
	go r.giveUp()
	return ""
}

// setBox gives the run its box and runs what waited for it. Those run
// under the run's lock, so a close landing meanwhile waits for them: "closed"
// always follows "attached", and nothing follows "closed".
func (r *bridgeRun) setBox(b *clientns.Box) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.box = b
	held := r.held
	r.held = nil
	if r.closed {
		return
	}
	for _, f := range held {
		f()
	}
}

// whenBoxed runs f once the run has its box, so "attached" never reaches
// the plugin before its calls can be admitted. A closed run drops f.
func (r *bridgeRun) whenBoxed(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.closed:
	case r.box == nil:
		r.held = append(r.held, f)
	default:
		f()
	}
}

// begin admits one call, unless the run closed or its client hasn't
// started yet; then it says why.
func (r *bridgeRun) begin() (*clientns.Box, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, "the client exited"
	}
	if r.box == nil {
		return nil, "the client is still starting"
	}
	r.calls.Add(1)
	return r.box, ""
}

func (r *bridgeRun) end() { r.calls.Done() }

// close refuses new calls and waits for the admitted ones to answer.
func (r *bridgeRun) close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.calls.Wait()
}

// bridgeTracker holds the live bridge runs by run id. The zero value is
// ready to use.
type bridgeTracker struct {
	mu   sync.Mutex
	seq  int
	runs map[string]*bridgeRun
}

func (t *bridgeTracker) add(source, job string) *bridgeRun {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.runs == nil {
		t.runs = map[string]*bridgeRun{}
	}
	t.seq++
	r := &bridgeRun{id: "r" + strconv.Itoa(t.seq), source: source, job: job, seq: t.seq}
	t.runs[r.id] = r
	return r
}

func (t *bridgeTracker) remove(r *bridgeRun) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.runs, r.id)
}

// orphan ends the launches of a source whose plugin exited (see
// bridgeRun.orphan) and returns the games left running.
func (t *bridgeTracker) orphan(source string) (unfollowed []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range t.runs {
		if r.source != source {
			continue
		}
		if game := r.orphan(); game != "" {
			unfollowed = append(unfollowed, game)
		}
	}
	return unfollowed
}

// open says whether a run of source isn't over: a job's (or a refresh's), or
// any other, a launch's mostly.
func (t *bridgeTracker) open(source string, job bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range t.runs {
		if r.source == source && (r.job != "") == job {
			return true
		}
	}
	return false
}

// has says whether a job's client runs with a page bridge.
func (t *bridgeTracker) has(job string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range t.runs {
		if r.job == job {
			return true
		}
	}
	return false
}

// finishing says whether the job's client exited by itself, and what it left
// still runs.
func (t *bridgeTracker) finishing(job string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range t.runs {
		if r.job == job && r.finishing.Load() {
			return true
		}
	}
	return false
}

// find returns the source's run with that id, or its newest run when id is
// empty. Another plugin's run is never found.
func (t *bridgeTracker) find(source, id string) *bridgeRun {
	t.mu.Lock()
	defer t.mu.Unlock()
	if id != "" {
		if r := t.runs[id]; r != nil && r.source == source {
			return r
		}
		return nil
	}
	var newest *bridgeRun
	for _, r := range t.runs {
		if r.source == source && (newest == nil || r.seq > newest.seq) {
			newest = r
		}
	}
	return newest
}
