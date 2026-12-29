package app

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"sync"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/plugins"
	"platypus/internal/stores"
	"platypus/internal/types"
)

// Library refreshes (protocol 1.27). Some stores' libraries can only be read
// by their own client (Ubisoft Connect encrypts its caches): the plugin keeps
// what the client last answered, and says when that was. The core runs the
// client once, hidden, for a new answer: by itself when the plugin has none
// or an old one, or when the user asks on the plugin card. The run is a
// clientRun like an install's, held, isolated and stopped the same way, but
// no job of the queue: what it does shows as the store's status.

const (
	// refreshMaxAge is how old a library gets before the core refreshes it by
	// itself. Every run of the client a plugin drives (an install, a launch)
	// refreshes it too, so what waits is what changed elsewhere, a purchase
	// mostly: a week bounds that, for one short client start a week.
	refreshMaxAge = 7 * 24 * time.Hour
	// refreshMaxAgeAuto is that age while automatic updates are on: the
	// client is also the only one to say that a game has an update.
	refreshMaxAgeAuto = 24 * time.Hour
	// refreshCeiling ends a run whose plugin never does. A plugin bounds its
	// own steps well below it; a run normally takes about 15 s.
	refreshCeiling = 15 * time.Minute
	// kindRefresh is the clientRun kind of a refresh, beside the jobs' kinds.
	kindRefresh = "refresh"
)

// sourceRefresh is where one source's library refresh is at.
type sourceRefresh struct {
	job    string     // the id of the run under way, or ""
	word   chan error // what the plugin ends that run with: nil when done
	err    error      // why the last one failed, until one works
	manual bool       // one failed or changed nothing: only the user starts the next
	ended  time.Time  // when the last one did
}

// refreshTracker holds the refreshes by source. The zero value is ready.
type refreshTracker struct {
	mu      sync.Mutex
	seq     int
	sources map[string]sourceRefresh
}

func (t *refreshTracker) of(source string) sourceRefresh {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sources[source]
}

func (t *refreshTracker) set(source string, r sourceRefresh) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sources == nil {
		t.sources = map[string]sourceRefresh{}
	}
	t.sources[source] = r
}

// readAt says when the client last read the library. That settles an earlier
// refresh that failed or changed nothing: any run of the client reads it, so
// the user may have signed in and played since. It says whether there was one.
func (t *refreshTracker) readAt(source string, at time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if r := t.sources[source]; !r.manual || !at.After(r.ended) {
		return false
	}
	delete(t.sources, source)
	return true
}

// nextID names one run. It is never used again, so a late word on an earlier
// run can't end this one.
func (t *refreshTracker) nextID(source string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seq++
	return kindRefresh + "-" + source + "-" + strconv.Itoa(t.seq)
}

// end hands over what a run ended with, and says whether job is one.
func (t *refreshTracker) end(source, job string, err error) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.sources[source]
	if job == "" || r.job != job {
		return false
	}
	select {
	case r.word <- err:
	default: // it already has its word
	}
	return true
}

// refreshesLibrary says whether the source's plugin reads its library through
// runs of its client: it says so once started.
func (a *App) refreshesLibrary(source string) bool {
	rt := a.plugins.Runtime(source)
	return rt.Speaks(plugins.RefreshVersion) && rt.Features["library"]["clientRefresh"]
}

// listSource lists one source into the library cache. due says its plugin
// needs a run of its client for a library to list, or for a current one.
func (a *App) listSource(s stores.Store) (games []types.Game, due bool, err error) {
	ctx, cancel := context.WithTimeout(a.ctx, libraryTimeout)
	defer cancel()
	games, err = s.Library(ctx)
	a.library.set(s.ID(), games, err)
	if p, ok := s.(*stores.Plugin); ok && a.refreshesLibrary(s.ID()) {
		due = plugins.IsUnavailable(err)
		if at := p.RefreshedAt(); err == nil && at != nil {
			read := time.Unix(*at, 0)
			maxAge := refreshMaxAge
			if a.settings.AutoUpdate() {
				maxAge = refreshMaxAgeAuto
			}
			due = time.Since(read) > maxAge
			if a.refreshes.readAt(s.ID(), read) {
				a.clientChanged(s.ID())
			}
		}
	}
	return games, due, err
}

// autoRefresh refreshes a library that is due, unless a refresh already
// failed since the app started: then the next one is the user's. Offline it
// could only fail, and a game of any store keeps the machine to itself: like
// a refusal, that waits for the next listing.
func (a *App) autoRefresh(source string) {
	if a.refreshes.of(source).manual || !a.netOnline() || a.gameRunning() {
		return
	}
	_ = a.startRefresh(source) // a failure shows as the store's status
}

// RefreshClientLibrary runs the source's client once, hidden, so its plugin
// reads the library again (protocol 1.27). It returns once the client is
// asked to start; "client" events say when to read how it goes.
func (a *App) RefreshClientLibrary(source string) error {
	ctx, cancel := context.WithTimeout(a.ctx, launchTimeout)
	defer cancel()
	if _, err := a.plugins.Initialize(ctx, source); err != nil {
		return err
	}
	if !a.refreshesLibrary(source) {
		return apperr.New("client.noRefresh", a.clientName(source)+" doesn't read its library through its client",
			map[string]string{"client": a.clientName(source)})
	}
	return a.startRefresh(source)
}

// startRefresh starts a refresh run, or says why it can't. What can't start
// now (the client is busy or not set up) is refused and leaves no trace; what
// goes wrong is kept as the source's failed refresh.
func (a *App) startRefresh(source string) error {
	p, ok := a.plugins.Plugin(source)
	if !ok {
		return unknownPlugin(source)
	}
	j := types.Job{ID: a.refreshes.nextID(source), Source: source, Kind: kindRefresh, Title: p.Manifest.Name + " client"}
	ctx, cancel := context.WithTimeout(a.ctx, refreshCeiling)
	var hold *coreRun
	var err error
	if !a.jobs.WhileIdle(source, func() { hold, err = a.clientRunBegin(j.ID, source, kindRefresh, cancel) }) {
		err = apperr.New("client.jobPending",
			fmt.Sprintf("%s has an operation in Downloads; try again once it finishes", p.Manifest.Name),
			map[string]string{"client": p.Manifest.Name})
	}
	if err != nil {
		cancel()
		return err
	}
	release := func() {
		cancel()
		a.clientRunEnd(j.ID, hold)
		a.jobs.Wake() // what waited for the client (jobWaits)
	}
	// How it ended is written before the client is free: the next refresh may
	// start right then, and this must not land on its state.
	end := func(r sourceRefresh) {
		r.ended = time.Now()
		a.refreshes.set(source, r)
		release()
		a.clientChanged(source)
	}
	run, wrapped, err := a.prepareRefresh(ctx, p, j)
	if err != nil {
		if plugins.IsUnavailable(err) || apperr.CodeOf(err) == "client.notSetUp" || errors.Is(err, context.Canceled) {
			release()
			// The UI may have read the client as held meanwhile. What it reads
			// now asks for no other run: the listing is cached, errors too.
			a.clientChanged(source)
			return err
		}
		err = refreshFailed(p.Manifest.Name, err)
		end(sourceRefresh{err: err, manual: true})
		return err
	}
	word := make(chan error, 1)
	a.refreshes.set(source, sourceRefresh{job: j.ID, word: word})
	a.clientChanged(source)
	go func() {
		after := sourceRefresh{err: a.runRefresh(ctx, j, word, run, wrapped)}
		if after.err == nil {
			// The listing the UI reads next. A library still due (the client
			// answered nothing) would only start the same run again.
			if s, ok := a.stores.Get(source); ok {
				_, after.manual, _ = a.listSource(s)
			}
		} else if errors.Is(after.err, context.Canceled) {
			after.err = nil // the plugin was turned off, or the app quits
		} else {
			after.err, after.manual = refreshFailed(p.Manifest.Name, after.err), true
			a.warnf("library refresh of %s: %v", source, after.err)
		}
		end(after)
	}()
	return nil
}

// refreshFailed is a refresh's failure as the user reads it: an error with a
// code says it already.
func refreshFailed(client string, err error) error {
	if apperr.CodeOf(err) != "" {
		return err
	}
	return apperr.New("client.refreshFailed",
		fmt.Sprintf("%s's library couldn't be refreshed: %v", client, err),
		map[string]string{"client": client, "error": err.Error()})
}

// refreshRefused refuses a refresh while the plugin has a game session or its
// client open: a refresh never disturbs either.
func (a *App) refreshRefused(source string) error {
	p, _ := a.plugins.Plugin(source)
	for _, e := range a.sessions.Snapshot() {
		if ownsGame(p.Manifest, e.GameID) {
			return a.clientPlaying(source, kindRefresh)
		}
	}
	return a.clientInUse(source, kindRefresh)
}

// prepareRefresh asks the plugin for the client command of a refresh, and
// validates and wraps it like an install's.
func (a *App) prepareRefresh(ctx context.Context, p plugins.Plugin, j types.Job) (*stores.ClientRun, *prepared, error) {
	prefix := stores.ClientPrefixDir(j.Source, a.effectivePrefixesFolder())
	callCtx, cancel := context.WithTimeout(ctx, clientOpenFetchTimeout)
	defer cancel()
	var spec plugins.ClientRunSpec
	if err := a.plugins.Call(callCtx, j.Source, "client.refreshSpec", map[string]any{"prefix": prefix, "jobId": j.ID}, &spec); err != nil {
		return nil, nil, err
	}
	folders := append(a.plugins.Folders(j.Source, a.settings.GamesFolder()), prefix)
	run, err := stores.ValidateClientRun(spec, p.Manifest, folders, prefix)
	if err != nil {
		return nil, nil, err
	}
	wrapped, err := a.wrapClientRun(j, prefix, run)
	return run, wrapped, err
}

// runRefresh runs the client command to its end and returns what the plugin
// ended the refresh with. The plugin's word wins over how the command exited,
// and is waited for however it did: it can come a moment after the exit, which
// is how the plugin knows the client is gone. A command that never started or
// was stopped has nothing to wait for.
func (a *App) runRefresh(ctx context.Context, j types.Job, word <-chan error, run *stores.ClientRun, wrapped *prepared) error {
	_, err := a.runClientCommand(ctx, j, run, wrapped)
	if exit := (*exec.ExitError)(nil); err == nil || errors.As(err, &exit) {
		select {
		case said := <-word:
			return said
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(a.endWait()):
			if err == nil {
				err = context.DeadlineExceeded
			}
		}
	}
	select {
	case said := <-word: // what stopped it may have said why
		return said
	default:
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return a.runNeverEnded(j)
	}
	return err
}

// refreshEnded takes a plugin's job.done or job.failed for a refresh run, and
// says whether it was for one.
func (a *App) refreshEnded(source, method string, u plugins.JobUpdate) bool {
	var err error
	switch method {
	case "job.done":
	case "job.failed":
		name := a.clientName(source)
		if u.Code == plugins.CodeAuthRequired {
			err = apperr.New("client.signIn",
				fmt.Sprintf("%s needs you to sign in again: open it from its card in Plugins, sign in and quit it, then refresh its library", name),
				map[string]string{"client": name})
			break
		}
		err = refreshFailed(name, errors.New(u.Error))
	default:
		return false
	}
	return a.refreshes.end(source, u.JobID, err)
}

// refreshPluginExited ends the refresh of a plugin that died: nothing else
// would ask its client to quit. A client that exited by itself keeps what it
// left (its updater, say), like in a job.
func (a *App) refreshPluginExited(source string) {
	job := a.refreshes.of(source).job
	if a.refreshes.end(source, job, a.runPluginStopped(source, kindRefresh)) && !a.bridges.finishing(job) {
		a.clientRuns.stop(a.ctx, job)
	}
}

// stopRefreshes stops the refresh runs of the sources stop names.
func (a *App) stopRefreshes(ctx context.Context, stop func(source string) bool) {
	ctx, cancel := context.WithTimeout(ctx, clientStopWait)
	defer cancel()
	a.clientRunMu.Lock()
	var ids []string
	for id, t := range a.clientRunSource {
		if t.kind == kindRefresh && stop(t.source) {
			ids = append(ids, id)
		}
	}
	a.clientRunMu.Unlock()
	for _, id := range ids {
		a.clientRuns.stop(ctx, id)
	}
}

// refreshNotice says that a source's library is being read, or why its last
// refresh failed; nil when there is neither to say.
func (a *App) refreshNotice(source string, r sourceRefresh) *types.Notice {
	switch {
	case r.job != "":
		return a.readingNotice(source)
	case r.err != nil:
		return &types.Notice{Message: r.err.Error(), Code: apperr.CodeOf(r.err), Params: apperr.ParamsOf(r.err)}
	}
	return nil
}

// readingNotice says that a source's client is reading its library.
func (a *App) readingNotice(source string) *types.Notice {
	name := a.clientName(source)
	n := types.NewNotice("client.refreshing", fmt.Sprintf("Reading %s's library", name), map[string]string{"client": name})
	return &n
}

// refreshWarnings puts the refreshes in the sources' warnings. A library
// being read, a session that expired and a refresh that left nothing to list
// say more than the plugin's own "nothing to list". One that failed over a
// library that still lists shows on the plugin card only.
func (a *App) refreshWarnings(all []stores.Store, warnings []types.SourceWarning) []types.SourceWarning {
	for _, s := range all {
		n := a.refreshNotice(s.ID(), a.refreshes.of(s.ID()))
		if n == nil {
			continue
		}
		at := -1
		for i := range warnings {
			if warnings[i].Source == s.ID() {
				at = i
			}
		}
		reading, signIn := n.Code == "client.refreshing", n.Code == "client.signIn"
		if at < 0 {
			if !reading && !signIn {
				continue
			}
			warnings = append(warnings, types.SourceWarning{Source: s.ID()})
			at = len(warnings) - 1
		}
		w := &warnings[at]
		w.Message, w.Notice = n.Message, n
		w.Refreshing, w.NeedsAuth, w.Unavailable = reading, signIn, !reading && !signIn
	}
	return warnings
}

// clientChanged tells the UI to read a store client's state and its library
// again (the "client" event carries the plugin id).
func (a *App) clientChanged(source string) {
	if a.host != nil {
		a.host.Emit("client", source)
	}
}
