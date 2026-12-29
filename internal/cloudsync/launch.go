package cloudsync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"platypus/internal/types"
)

// BeforeLaunch runs the pre-launch step for a game Platypus is about to start
// itself. It reads the cloud state, stops there when the store's own client is
// running, pulls what changed only in the cloud, and tells the caller whether
// to go on. The network never blocks a launch: without one, or when the check
// takes longer than LaunchTimeout, the launch goes on unchecked and the push
// after the exit finds any conflict. A pull that has started is different, the
// plugin is writing saves: it runs to its end, and one that fails or is
// canceled is the user's call. When the user has to decide (a conflict, an
// unreachable store, the client) the decision carries the prompt and a "prompt"
// event went out; the user's answer comes back as another launch with anyway
// set ("launch anyway": the cloud step is skipped for this launch only).
func (c *Orchestrator) BeforeLaunch(ctx context.Context, g Game, cc types.CloudContext, anyway bool) Decision {
	c.mu.Lock()
	c.launching[g.ID] = true // until Launching: no owed push slips in
	c.mu.Unlock()
	d := c.beforeLaunch(ctx, g, cc, anyway)
	if !d.Proceed || !d.Sync {
		c.mu.Lock()
		delete(c.launching, g.ID)
		c.mu.Unlock()
	}
	// The prompt goes out once the job is over, so the UI's answer (resolve,
	// another launch) never meets a busy game.
	if !d.Proceed && d.Prompt != "" {
		ev := types.CloudEvent{GameID: g.ID, Kind: types.CloudEvPrompt, Prompt: d.Prompt, Message: d.Message, Reason: d.Reason, Detail: d.Detail, Status: d.Status, Title: g.Title, LaunchPick: g.LaunchPick, Join: g.Join}
		if d.Status != nil && d.Status.Client != nil {
			ev.Client = d.Status.Client.Name
		}
		c.emit(ev)
	}
	return d
}

func (c *Orchestrator) beforeLaunch(ctx context.Context, g Game, cc types.CloudContext, anyway bool) Decision {
	mode := c.Mode(g)
	if mode == types.CloudOff {
		return Decision{Proceed: true}
	}
	limit := time.Now().Add(c.o.LaunchTimeout)
	octx, cancel := context.WithDeadline(ctx, limit)
	defer cancel()
	// Asking may start the plugin, so not without a network.
	online := c.o.Online()
	if online && !c.o.Backend.Offers(octx, g.PluginID) && octx.Err() == nil {
		return Decision{Proceed: true}
	}
	// A launch ends a post-exit sync still waiting for the game's files to settle.
	c.mu.Lock()
	push := c.jobs[g.ID]
	if push != nil && push.kind != "push" {
		push = nil
	}
	if push != nil {
		push.canceled = true
		push.cancel()
	}
	c.mu.Unlock()
	if push != nil {
		c.cancelAtPlugin(push)
		select {
		case <-push.done:
		case <-time.After(3 * time.Second):
		}
	}

	// Claim the game first, also for "launch anyway": a push that is still
	// running holds its files, and the launch must not start over it.
	jctx, j, err := c.begin(ctx, g, "pull", "")
	if err != nil {
		return c.busy()
	}
	defer c.end(g, j)
	unchecked := Decision{Proceed: true, Sync: true, Unchecked: true}
	if !online {
		return unchecked
	}
	if anyway {
		return Decision{Proceed: true, Sync: true}
	}

	sctx, stop := context.WithDeadline(jctx, limit)
	defer stop()
	st, err := c.status(sctx, g, cc)
	if jctx.Err() != nil {
		return c.canceled(g, nil)
	}
	if err != nil {
		if sctx.Err() != nil || !c.o.Online() {
			return unchecked
		}
		return c.failed(g, mode, types.CloudReasonCheckFailed, "Cloud saves couldn't be checked right now.", err, nil)
	}
	if cl := st.Client; cl != nil && cl.Running {
		return c.clientRunning(g, st)
	}
	switch st.State {
	case types.CloudStateUnsupported:
		c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvStatus, Status: &st})
		return Decision{Proceed: true, Status: &st}
	case types.CloudStateOffline, types.CloudStateError:
		if !c.o.Online() {
			return unchecked
		}
		return c.unreachable(g, mode, st)
	}
	note := ""
	downloads := 0
	if st.Counts.Download > 0 {
		downloads = st.Counts.Download
		pulled, err := c.call(jctx, j, g, cc, "cloud.pull", nil)
		if errors.Is(err, ErrCanceled) {
			return c.canceled(g, &st)
		}
		if j.running != nil {
			return c.busy() // in every mode: the plugin may still be writing
		}
		if err != nil {
			return c.failed(g, mode, types.CloudReasonPullFailed, "This game's cloud saves couldn't be downloaded.", err, &st)
		}
		st = pulled
		if cl := st.Client; cl != nil && cl.Running {
			return c.clientRunning(g, st)
		}
		if st.State == types.CloudStateOffline || st.State == types.CloudStateError {
			return c.unreachable(g, mode, st)
		}
		note = fmt.Sprintf("Downloaded %d file%s from the cloud", downloads, plural(downloads))
	}
	// Done carries the pulled file count (like the push path): the App's
	// activity feed logs downloads from it, not from the message text.
	c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvStatus, Status: &st, Message: note, Done: int64(downloads)})
	if st.State == types.CloudStateConflict {
		return Decision{Prompt: types.CloudPromptConflict, Message: st.Message, Status: &st}
	}
	return Decision{Proceed: true, Sync: true, Status: &st}
}

// busy stops a launch while the plugin may still be moving the game's saves.
func (c *Orchestrator) busy() Decision {
	return Decision{Prompt: types.CloudPromptOffline, Reason: types.CloudReasonBusy,
		Message: "Cloud saves are still being synced for this game. Try again in a moment."}
}

// canceled is a check or a pull the user stopped: they decide what comes next.
func (c *Orchestrator) canceled(g Game, st *types.CloudStatus) Decision {
	c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvCanceled, Message: "Cloud sync canceled."})
	return Decision{Prompt: types.CloudPromptOffline, Reason: types.CloudReasonCanceled, Status: st,
		Message: "Cloud sync was canceled, so this game's saves may be out of date."}
}

// failed handles a request that ended in an error: the same as an unreachable store.
func (c *Orchestrator) failed(g Game, mode string, reason types.CloudReason, msg string, err error, st *types.CloudStatus) Decision {
	if st == nil {
		st = &types.CloudStatus{State: types.CloudStateError, CheckedAt: time.Now().Unix()}
	}
	st.Message, st.Reason, st.Detail = msg, reason, err.Error()
	return c.goOnOrAsk(g, mode, Decision{Reason: reason, Message: msg, Status: st})
}

func (c *Orchestrator) unreachable(g Game, mode string, st types.CloudStatus) Decision {
	msg := st.Message
	if msg == "" {
		msg = "Cloud saves couldn't be reached."
	}
	reason, detail := unreachableReason(st)
	return c.goOnOrAsk(g, mode, Decision{Reason: reason, Detail: detail, Message: msg, Status: &st})
}

// unreachableReason is why an offline or failing status can't be used: the
// reason Platypus gave it, else the plugin's own words.
func unreachableReason(st types.CloudStatus) (types.CloudReason, string) {
	if st.Reason != "" {
		return st.Reason, st.Detail
	}
	return types.CloudReasonUnreachable, st.Message
}

// goOnOrAsk settles a launch without synced saves: `ask` asks every time;
// `auto` goes on once the user confirmed it for the game.
func (c *Orchestrator) goOnOrAsk(g Game, mode string, why Decision) Decision {
	c.mu.Lock()
	confirmed := c.state.Confirmed[g.ID]
	c.mu.Unlock()
	if mode == types.CloudAuto && confirmed {
		c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvSkipped, Message: "Not synced: " + why.Message, Reason: why.Reason, Detail: why.Detail, Status: why.Status})
		return Decision{Proceed: true, Sync: true, Status: why.Status}
	}
	why.Prompt = types.CloudPromptOffline
	return why
}

// clientRunning is the official-client policy: Platypus doesn't sync while the
// store's own client runs. If the plugin can start the game through the
// client the user is offered that; otherwise the launch goes on unsynced and
// the game page explains.
func (c *Orchestrator) clientRunning(g Game, st types.CloudStatus) Decision {
	name := st.Client.Name
	if st.Client.CanLaunch {
		return Decision{Prompt: types.CloudPromptClient, Reason: types.CloudReasonClientRunning, Status: &st,
			Message: fmt.Sprintf("%s is running. Two programs writing the same saves can cause a cloud conflict, so Platypus won't sync this game while it is open.", name)}
	}
	msg := fmt.Sprintf("Not synced: %s is running and would write the same saves. Close %s to sync this game.", name, name)
	c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvSkipped, Message: msg, Reason: types.CloudReasonClientRunning, Status: &st, Client: name})
	return Decision{Proceed: true, Status: &st}
}

// Confirm remembers that the user launched a game anyway while its store was
// unreachable: `auto` mode stops asking for it from now on.
func (c *Orchestrator) Confirm(gameID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.Confirmed == nil {
		c.state.Confirmed = map[string]bool{}
	}
	c.state.Confirmed[gameID] = true
	c.persist()
}

// Launching records the push the game will owe when it exits and returns its
// job id: the exit and an abandoned launch name their own record by it. Call
// it before the game starts, so a Platypus that quits while it runs still pushes
// next time.
func (c *Orchestrator) Launching(g Game, cc types.CloudContext) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.launching, g.ID)
	c.playing[g.ID] = true
	p := Pending{GameID: g.ID, PluginID: g.PluginID, StoreID: g.StoreID, Title: g.Title, JobID: c.o.NewJobID(), Ctx: cc, Since: time.Now().Unix()}
	if old := c.pendingFor(g.ID); old != nil {
		p.Owed = true
		*old = p
	} else {
		c.state.Pending = append(c.state.Pending, p)
	}
	c.persist()
	return p.JobID
}

// Abandon forgets the push recorded by Launching under jobID, for a launch
// that never started. A record a later launch wrote is left alone, and so is
// the push an earlier session still owes.
func (c *Orchestrator) Abandon(gameID, jobID string) {
	c.mu.Lock()
	p := c.pendingJob(gameID, jobID)
	if p != nil {
		delete(c.playing, gameID)
	}
	owed := p != nil && p.Owed
	c.mu.Unlock()
	if !owed {
		c.dropPending(gameID, jobID)
	}
}

// Exited starts the post-exit sync of a game that ran, from the record the
// launch under jobID wrote. failed marks a launch that died at once: nothing
// was played, so nothing is pushed but what an earlier session still owes. It
// returns immediately; the work runs in the background.
func (c *Orchestrator) Exited(gameID, jobID string, failed bool) {
	c.mu.Lock()
	p := c.pendingJob(gameID, jobID)
	if p == nil {
		c.mu.Unlock()
		return
	}
	delete(c.playing, gameID)
	pending := *p
	closing := c.closing
	c.mu.Unlock()
	if failed && !pending.Owed {
		c.dropPending(gameID, jobID)
		return
	}
	if closing {
		return // Platypus is quitting: the push stays owed and runs at the next start
	}
	if run := c.startPostExit(pending); run != nil {
		go run()
	}
}

// Resume runs the pushes still owed, one after another, but not those of games
// that run now: their exit does it. Call it once the plugins are discovered,
// and when the network is back.
func (c *Orchestrator) Resume() {
	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		return
	}
	todo := append([]Pending(nil), c.state.Pending...)
	c.wg.Add(1)
	c.mu.Unlock()
	go func() {
		defer c.wg.Done()
		for _, p := range todo {
			if c.ctx.Err() != nil {
				return
			}
			if run := c.startPostExit(p); run != nil {
				run()
			}
		}
	}()
}

// Wait returns once no cloud job is running.
func (c *Orchestrator) Wait() { c.wg.Wait() }

// startPostExit claims the game for its post-exit push and returns the work,
// or nil when there is nothing to do now (mode off, no network, the game or a
// job of it already running, Platypus quitting). The claim is made before the work runs, so
// a launch right after the exit already finds the push to cancel.
func (c *Orchestrator) startPostExit(p Pending) (run func()) {
	g := Game{ID: p.GameID, PluginID: p.PluginID, StoreID: p.StoreID, Title: p.Title}
	if c.Mode(g) == types.CloudOff {
		c.dropPending(g.ID, p.JobID)
		return nil
	}
	if !c.o.Online() {
		c.logf("%s: the push after the exit waits for the network", g.ID)
		return nil
	}
	jctx, j, err := c.begin(c.ctx, g, "push", p.JobID)
	if err != nil {
		return nil
	}
	return func() {
		defer c.end(g, j)
		// Asking may start the plugin, which can take a while: it happens
		// inside the claimed job, off the caller's goroutine.
		if !c.o.Backend.Offers(jctx, g.PluginID) {
			return // the plugin is off or can't do it now; the push stays owed
		}
		c.postExit(jctx, j, g, p.Ctx)
	}
}

// postExit waits for the game's files to settle, then pushes what changed on
// this device. A push that couldn't complete stays owed.
func (c *Orchestrator) postExit(jctx context.Context, j *job, g Game, cc types.CloudContext) {
	// fail reports an upload that didn't happen, and why.
	fail := func(reason types.CloudReason, detail, why string) {
		c.logf("cloud push of %s failed: %s", g.ID, why)
		c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvFailed, Reason: reason, Detail: detail,
			Message: fmt.Sprintf("%s's saves weren't uploaded: %s", g.Title, why)})
	}
	canceled := func() {
		c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvCanceled, Message: "Cloud sync canceled."})
	}
	failErr := func(reason types.CloudReason, err error) {
		switch {
		case errors.Is(err, ErrCanceled) || c.ctx.Err() != nil:
			canceled()
		case errors.Is(err, errUnsettled):
			fail(types.CloudReasonFilesChanging, "", err.Error())
		default:
			fail(reason, err.Error(), err.Error())
		}
	}
	unreachable := func(st types.CloudStatus) {
		why := st.Message
		if why == "" {
			why = "the store couldn't be reached"
		}
		reason, detail := unreachableReason(st)
		fail(reason, detail, why)
	}

	st, err := c.stable(jctx, g, cc)
	if err != nil {
		if c.jobCanceled(j) || errors.Is(err, context.Canceled) {
			err = ErrCanceled
		}
		failErr(types.CloudReasonCheckFailed, err)
		return
	}
	if c.jobCanceled(j) {
		// Canceled by a launch that is taking over the game: the push stays owed.
		canceled()
		return
	}
	if cl := st.Client; cl != nil && cl.Running {
		c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvSkipped, Reason: types.CloudReasonClientSyncs, Client: cl.Name, Status: &st,
			Message: fmt.Sprintf("Not uploaded: %s is running and handles its own sync.", cl.Name)})
		c.dropPending(g.ID, j.id)
		return
	}
	switch st.State {
	case types.CloudStateUnsupported, types.CloudStateSynced:
		c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvStatus, Status: &st})
		c.dropPending(g.ID, j.id)
		return
	case types.CloudStateConflict:
		c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvFailed, Status: &st,
			Message: fmt.Sprintf("%s's saves changed on this device and in the cloud. Choose which to keep on the game page.", g.Title)})
		c.dropPending(g.ID, j.id)
		return
	case types.CloudStateOffline, types.CloudStateError:
		unreachable(st)
		return
	}
	if st.Counts.Upload == 0 {
		c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvStatus, Status: &st})
		c.dropPending(g.ID, j.id)
		return
	}

	// A push that may have started is resent with the same job id (the plugin
	// answers a repeated id with the first run's result); one that finished
	// without success gets a fresh id next time.
	res, err := c.call(jctx, j, g, cc, "cloud.push", nil)
	if err != nil {
		if !errors.Is(err, ErrCanceled) {
			c.renewJobID(g.ID, j.id) // it failed outright: a retry is a new job
		}
		failErr(types.CloudReasonUploadFailed, err)
		return
	}
	switch res.State {
	case types.CloudStateOffline, types.CloudStateError:
		c.renewJobID(g.ID, j.id)
		unreachable(res)
		return
	case types.CloudStateConflict:
		c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvFailed, Status: &res,
			Message: fmt.Sprintf("%s's saves changed in the cloud meanwhile. Choose which to keep on the game page.", g.Title)})
		c.dropPending(g.ID, j.id)
		return
	}
	uploaded := st.Counts.Upload - res.Counts.Upload
	if uploaded == 0 {
		c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvSkipped, Reason: types.CloudReasonNotUploaded, Detail: res.Message, Status: &res, JobID: j.id,
			Message: "Not uploaded: " + res.Message})
	} else {
		c.emit(types.CloudEvent{GameID: g.ID, Kind: types.CloudEvPushed, Status: &res, JobID: j.id,
			Message: fmt.Sprintf("Saved %d file%s to the cloud", uploaded, plural(uploaded)), Done: int64(uploaded)})
	}
	c.dropPending(g.ID, j.id)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func (c *Orchestrator) jobCanceled(j *job) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return j.canceled
}

// renewJobID replaces the pending job id, for a push that finished without
// success.
func (c *Orchestrator) renewJobID(gameID, jobID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.pendingJob(gameID, jobID); p != nil {
		p.JobID = c.o.NewJobID()
		c.persist()
	}
}

var errUnsettled = errors.New("the game's save files kept changing")

// stable reads the cloud state until two readings 2 s apart agree: a game that
// just exited (a Wine game's processes especially) may still be writing.
func (c *Orchestrator) stable(ctx context.Context, g Game, cc types.CloudContext) (types.CloudStatus, error) {
	prev, err := c.status(ctx, g, cc)
	if err != nil {
		return prev, err
	}
	for i := 0; i < c.o.StablePasses; i++ {
		if err := c.o.Sleep(ctx, c.o.StableDelay); err != nil {
			return prev, err
		}
		cur, err := c.status(ctx, g, cc)
		if err != nil {
			return cur, err
		}
		if sameReading(prev, cur) {
			return cur, nil
		}
		prev = cur
	}
	return prev, errUnsettled
}

// Shutdown stops new syncs, gives the running ones up to grace to finish, then
// cancels what is left. Pushes that didn't finish stay owed for the next start.
func (c *Orchestrator) Shutdown(grace time.Duration) {
	c.mu.Lock()
	c.closing = true
	c.mu.Unlock()
	done := make(chan struct{})
	go func() { c.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(grace):
		c.logf("cloud sync still running at shutdown; its push stays owed")
	}
	c.cancel()
}
