package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/jobs"
	"platypus/internal/platform"
	"platypus/internal/plugins"
	"platypus/internal/runner"
	"platypus/internal/stores"
	"platypus/internal/types"
)

// clientRunTarget is one running core-run client command: its plugin source
// and job kind (or kindRefresh), so holds can name what the client is doing.
type clientRunTarget struct {
	source string
	kind   string
	ended  bool // its job is done or failed, and the command still runs
}

// clientRuns tracks the core-run client commands (protocol 1.23): one run
// per job id, like clientSetups. clientRunSource maps a running job to its
// target, so launches can hold while the client's command runs. A source
// runs one command at a time: a second one is refused. So is a refresh beside
// a game or the open client: those note themselves before they look at the
// holds, so under this lock either the refresh sees them or they see its hold,
// and only one of the two gives way.
func (a *App) clientRunBegin(id, source, kind string, cancel context.CancelFunc) (*coreRun, error) {
	a.clientRunMu.Lock()
	defer a.clientRunMu.Unlock()
	for _, t := range a.clientRunSource {
		if t.source == source {
			return nil, a.clientBusy(source, t.kind)
		}
	}
	if kind == kindRefresh {
		if err := a.refreshRefused(source); err != nil {
			return nil, err
		}
	}
	run, err := a.clientRuns.begin(id, cancel)
	if err != nil {
		return nil, err
	}
	if a.clientRunSource == nil {
		a.clientRunSource = map[string]clientRunTarget{}
	}
	a.clientRunSource[id] = clientRunTarget{source: source, kind: kind}
	return run, nil
}

func (a *App) clientRunEnd(id string, run *coreRun) {
	a.clientRunMu.Lock()
	delete(a.clientRunSource, id)
	a.clientRunMu.Unlock()
	a.clientRuns.end(id, run)
}

// clientQuitWait is how long a canceled job's client gets to quit once its
// plugin was told (protocol 1.29) before the core stops it. Ubisoft Connect
// took about 8 s live, after the pause of its download.
const clientQuitWait = 20 * time.Second

func (a *App) quitWait() time.Duration {
	if a.clientQuitWait != 0 {
		return a.clientQuitWait
	}
	return clientQuitWait
}

// quitBegins notes a cancel's work (clientQuits), before its plugin is asked
// anything. False means the app closes and waits for no more of it.
func (a *App) quitBegins() bool {
	a.clientRunMu.Lock()
	defer a.clientRunMu.Unlock()
	if a.quitsOver {
		return false
	}
	a.clientQuits.Add(1)
	return true
}

// waitClientQuits waits for the cancels under way; none begins after it.
func (a *App) waitClientQuits() {
	a.clientRunMu.Lock()
	a.quitsOver = true
	a.clientRunMu.Unlock()
	a.clientQuits.Wait()
}

// jobEnded takes a job that reached its final state.
func (a *App) jobEnded(j types.Job) {
	a.autoEnded(j)
	if j.State == jobs.StateCanceled {
		return // its client command is being ended
	}
	a.clientRunMu.Lock()
	t, up := a.clientRunSource[j.ID]
	if up {
		t.ended = true
		a.clientRunSource[j.ID] = t
	}
	a.clientRunMu.Unlock()
	if up {
		a.jobs.Wake() // what waits behind it reads why again (finishingNotice)
	}
}

// finishingNotice says what a job behind a client command of source waits for.
// A command with no bridge whose job ended is a visible client left open: only
// the user can quit it.
func (a *App) finishingNotice(source string) *types.Notice {
	a.clientRunMu.Lock()
	leftOpen := false
	for id, t := range a.clientRunSource {
		leftOpen = leftOpen || t.source == source && t.ended && !a.bridges.has(id)
	}
	a.clientRunMu.Unlock()
	name := a.clientName(source)
	n := types.NewNotice("client.finishing", fmt.Sprintf("Waiting for %s to finish its last operation", name), map[string]string{"client": name})
	if leftOpen {
		n = types.NewNotice("client.quitFirst", fmt.Sprintf("%s is still open; quit it (from its tray icon too) to continue", name), map[string]string{"client": name})
	}
	return &n
}

// cancelClientRun cancels (or pauses) a job whose client command, run, the
// core runs. A plugin on 1.29 hears of it first: it can pause the client's work
// and quit it over the page bridge, and only a client still up after quitWait
// is stopped. A command without a bridge is stopped at once: the plugin has
// nothing to quit it with. That goes on behind the cancel, which other stores'
// jobs wait for; the plugin's own wait until the run is over (jobWaits). An
// older plugin's command is stopped before it hears of the cancel, and so is
// any once the app closes.
func (a *App) cancelClientRun(ctx context.Context, j types.Job, run *coreRun) error {
	tell := func() error {
		return a.plugins.Call(ctx, j.Source, "job.cancel", map[string]any{"jobId": j.ID}, nil)
	}
	if !a.plugins.Runtime(j.Source).Speaks(plugins.CancelFirstVersion) || !a.quitBegins() {
		run.stop(ctx)
		return tell()
	}
	err := tell()
	go func() {
		defer a.clientQuits.Done()
		if err == nil && a.bridges.has(j.ID) {
			running := a.running // closing the app cuts the wait short
			if running == nil {
				running = a.ctxOrBackground()
			}
			quitCtx, cancel := context.WithTimeout(running, a.quitWait())
			run.wait(quitCtx)
			cancel()
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), clientStopWait)
		defer cancel()
		run.stop(stopCtx)
	}()
	return err
}

// clientRunHolding reports whether a core-run client command for source is
// running (protocol 1.23): the client's games refuse to launch meanwhile.
func (a *App) clientRunHolding(source string) bool {
	return a.clientRunKind(source) != ""
}

// clientName is what the user calls a source's client: its plugin's name.
func (a *App) clientName(source string) string {
	if p, ok := a.plugins.Plugin(source); ok {
		return p.Manifest.Name
	}
	return source
}

// clientBusy refuses what waits for the client's running command.
func (a *App) clientBusy(source, kind string) error {
	name := a.clientName(source)
	if kind == kindRefresh {
		return apperr.New("client.readingLibrary",
			fmt.Sprintf("Platypus is reading %s's library; try again in a moment", name),
			map[string]string{"client": name})
	}
	enVerb, frVerb := clientRunVerb(kind)
	return apperr.New("client.busy",
		fmt.Sprintf("%s is %s; try again once it finishes", name, enVerb),
		map[string]string{"client": name, "action": enVerb, "actionFr": frVerb})
}

// clientBeingSetUp refuses what needs the client while its setup runs.
func (a *App) clientBeingSetUp(source string) error {
	name := a.clientName(source)
	return apperr.New("client.busy",
		fmt.Sprintf("%s is being set up; try again once that finishes", name),
		map[string]string{"client": name, "action": "setting up", "actionFr": "configuration"})
}

// clientPlaying refuses a client command of that kind while a game runs.
func (a *App) clientPlaying(source, kind string) error {
	name := a.clientName(source)
	enAction, frAction := clientRunNoun(kind)
	return apperr.New("client.gameRunning",
		fmt.Sprintf("%s is running a game; stop it before %s.", name, enAction),
		map[string]string{"client": name, "action": enAction, "actionFr": frAction})
}

// clientInUse refuses a client command of that kind while the client is open
// or runs a game: killing its wineserver would take the game with it.
func (a *App) clientInUse(source, kind string) error {
	if !a.wineClientRunning(source) {
		return nil
	}
	if a.clientOpens.running(source) {
		name := a.clientName(source)
		return apperr.New("client.open",
			fmt.Sprintf("%s is open; quit it (from its tray icon too), then try again.", name),
			map[string]string{"client": name})
	}
	return a.clientPlaying(source, kind)
}

// launchHeldByClient refuses a game's launch while its client runs a command
// of the core's.
func (a *App) launchHeldByClient(game types.Game) error {
	kind := a.clientRunKind(game.Source)
	switch kind {
	case "":
		return nil
	case kindRefresh: // nothing of the game's own: the client is just busy
		return a.clientBusy(game.Source, kind)
	}
	client := a.clientName(game.Source)
	enVerb, frVerb := clientRunVerb(kind)
	return apperr.New("game.clientRunBusy",
		fmt.Sprintf("%s is %s in %s; launch it once that finishes", game.Title, enVerb, client),
		map[string]string{"title": game.Title, "client": client, "action": enVerb, "actionFr": frVerb})
}

// clientRunKind is the kind of the client's running clientRun job, or "".
func (a *App) clientRunKind(source string) string {
	a.clientRunMu.Lock()
	defer a.clientRunMu.Unlock()
	for _, t := range a.clientRunSource {
		if t.source == source {
			return t.kind
		}
	}
	return ""
}

// clientRunJobs lists the running clientRun jobs of one source.
func (a *App) clientRunJobs(source string) []types.Job {
	a.clientRunMu.Lock()
	ids := map[string]bool{}
	for id, t := range a.clientRunSource {
		if t.source == source {
			ids[id] = true
		}
	}
	a.clientRunMu.Unlock()
	var out []types.Job
	for _, j := range a.jobs.List() {
		if ids[j.ID] {
			out = append(out, j)
		}
	}
	return out
}

// clientStopWait bounds the wait for stopped client commands to unwind.
const clientStopWait = 30 * time.Second

// stopClientRuns stops every core-run client command of source (the jobs
// themselves are failed by the caller).
func (a *App) stopClientRuns(source string) {
	ctx, cancel := context.WithTimeout(context.Background(), clientStopWait)
	defer cancel()
	for _, j := range a.clientRunJobs(source) {
		a.clientRuns.stop(ctx, j.ID)
	}
}

// startClientRun runs the plugin's clientRun answer as part of its
// install/update/uninstall/verify job (protocol 1.23, issue #212). The answer was
// already validated and the job already sized: this only checks the holds,
// wraps the command for the pinned client prefix, and runs it. The plugin
// still owns the job and ends it with job.done / job.failed from its own
// watch; the core never ends it when the command exits.
func (a *App) startClientRun(j types.Job, answer plugins.InstallAnswer, run *stores.ClientRun) error {
	if !a.plugins.Has(j.Source, "launch") {
		return apperr.New("plugin.noLaunch", fmt.Sprintf("%s doesn't offer launches", j.Source), map[string]string{"name": a.clientName(j.Source)})
	}
	if !a.plugins.Runtime(j.Source).Speaks(plugins.WineClientVersion) {
		return apperr.New("plugin.tooOld", fmt.Sprintf("%s speaks an older protocol and can't run client commands", j.Source), map[string]string{"name": a.clientName(j.Source)})
	}
	if _, ok := a.jobs.Holding(stores.ClientGameID(j.Source), jobs.KindClientSetup); ok {
		return a.clientBeingSetUp(j.Source)
	}
	if err := a.clientInUse(j.Source, j.Kind); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(a.ctx)
	cr, err := a.clientRunBegin(j.ID, j.Source, j.Kind, cancel)
	if err != nil {
		cancel()
		return err
	}
	if !a.jobStillRuns(j) {
		// Canceled while the plugin prepared its answer: that cancel found
		// no command to stop, so none starts.
		a.clientRunEnd(j.ID, cr)
		cancel()
		return fmt.Errorf("%s was canceled", j.Title)
	}
	go func() {
		stopped := func() bool {
			defer a.clientRunEnd(j.ID, cr)
			defer cancel()
			return a.runClientRun(runCtx, j, answer, run)
		}()
		a.jobs.Wake() // what waited for its end (jobWaits)
		if stopped {
			a.awaitPluginEnd(j)
		}
	}()
	return nil
}

// jobStillRuns says whether j, as it was started, is still running: not
// canceled, paused, ended or started again since.
func (a *App) jobStillRuns(j types.Job) bool {
	return slices.ContainsFunc(a.jobs.List(), func(k types.Job) bool {
		return k.ID == j.ID && k.State == jobs.StateRunning && k.Starts == j.Starts
	})
}

// pluginEndWait is how long a plugin that stopped its client run itself
// (client.bridgeStop, protocol 1.26) gets to end the job.
const pluginEndWait = 2 * time.Minute

func (a *App) endWait() time.Duration {
	if a.pluginEndWait != 0 {
		return a.pluginEndWait
	}
	return pluginEndWait
}

// awaitPluginEnd fails a job whose plugin stopped the client run and then
// never ended the job. A later attempt of the job isn't touched.
func (a *App) awaitPluginEnd(j types.Job) {
	deadline := time.Now().Add(a.endWait())
	for time.Now().Before(deadline) {
		if !a.jobStillRuns(j) {
			return
		}
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
	if !a.jobStillRuns(j) {
		return
	}
	a.jobs.Fail(j.Source, j.ID, a.runNeverEnded(j))
}

func (a *App) runNeverEnded(j types.Job) error {
	name := a.clientName(j.Source)
	enNoun, frNoun := clientRunNoun(j.Kind)
	return apperr.New("client.runNeverEnded",
		fmt.Sprintf("%s stopped its client but never ended %s; try again", name, enNoun),
		map[string]string{"client": name, "action": enNoun, "actionFr": frNoun})
}

// runPluginStopped is the failure of a client command of that kind whose
// plugin died.
func (a *App) runPluginStopped(source, kind string) error {
	name := a.clientName(source)
	enNoun, frNoun := clientRunNoun(kind)
	return apperr.New("client.runPluginStopped",
		fmt.Sprintf("%s stopped during %s; try again", name, enNoun),
		map[string]string{"client": name, "action": enNoun, "actionFr": frNoun})
}

// clientRunVerb names what a clientRun job does, for hold messages.
func clientRunVerb(kind string) (en, fr string) {
	switch kind {
	case jobs.KindUpdate:
		return "updating", "mise à jour"
	case jobs.KindUninstall:
		return "uninstalling", "désinstallation"
	case jobs.KindVerify:
		return "checking files", "vérification"
	default:
		return "installing", "installation"
	}
}

// clientRunNoun names the job for "stop it before ..." messages.
func clientRunNoun(kind string) (en, fr string) {
	switch kind {
	case jobs.KindUpdate:
		return "the update", "la mise à jour"
	case jobs.KindUninstall:
		return "the uninstall", "la désinstallation"
	case jobs.KindVerify:
		return "the file check", "la vérification"
	case kindRefresh:
		return "the refresh", "l'actualisation"
	default:
		return "the install", "l'installation"
	}
}

// failClientRuns fails every running clientRun job of a plugin that exited,
// and stops the core-run commands (issue #212): the dead plugin's watch can
// never end them, so requeueing would leave the jobs in limbo. The isolated
// launches it drove end too (protocol 1.26); a game still running under one
// says the user has to stop it. A client that exited by itself keeps what it
// left (its updater, say), job or launch: its bound ends it.
func (a *App) failClientRuns(source string) {
	a.refreshPluginExited(source)
	for _, game := range a.bridges.orphan(source) {
		name := a.clientName(source)
		a.sessions.Note(game, types.NewNotice("session.unfollowed",
			name+"'s plugin stopped: Platypus can't tell when the game ends. Press Stop once you've quit it.",
			map[string]string{"client": name}))
	}
	live := a.clientRunJobs(source)
	for _, j := range live {
		if !a.bridges.finishing(j.ID) {
			a.clientRuns.stop(a.ctx, j.ID)
		}
	}
	for _, j := range live {
		a.jobs.Fail(source, j.ID, a.runPluginStopped(source, j.Kind))
	}
}

// runClientRun wraps the validated client command for the pinned client
// prefix and runs it to exit, logging to the client's session log. A cancel
// kills the command and stops the prefix's wineserver. The job itself is
// left running: the plugin ends it from its own watch. stopped says the
// plugin stopped the command itself (client.bridgeStop).
func (a *App) runClientRun(ctx context.Context, j types.Job, answer plugins.InstallAnswer, run *stores.ClientRun) (stopped bool) {
	defer func() {
		if r := recover(); r != nil {
			a.jobs.Notify(j.Source, "job.failed", plugins.JobUpdate{JobID: j.ID, Error: fmt.Sprintf("client command failed: %v", r)})
		}
	}()
	fail := func(err error) {
		if ctx.Err() != nil {
			return // canceled: the queue already marked it, later notifications are ignored
		}
		a.jobs.Fail(j.Source, j.ID, err)
	}

	clientDir := stores.ClientPrefixDir(j.Source, a.effectivePrefixesFolder())
	unlock := a.lockGame(stores.ClientGameID(j.Source))
	var mkdirErr error
	if answer.ClientOwnsLocation {
		if err := os.MkdirAll(clientDir, 0o755); err != nil {
			mkdirErr = runner.PrefixCreateFailed(err)
		}
	} else {
		mkdirErr = os.MkdirAll(j.InstallDir, 0o755)
	}
	unlock()
	if mkdirErr != nil {
		fail(mkdirErr)
		return
	}
	if ctx.Err() != nil {
		return
	}
	if answer.Size > 0 {
		dir := j.InstallDir
		if answer.ClientOwnsLocation {
			dir = clientDir
		}
		free, err := platform.FreeSpace(dir)
		if err != nil {
			fail(jobs.FreeSpaceCheck(err))
			return
		}
		if free < uint64(answer.Size) {
			fail(jobs.NoSpace(dir, answer.Size, int64(free)))
			return
		}
	}

	if _, ok := a.plugins.Plugin(j.Source); !ok {
		fail(unknownPlugin(j.Source))
		return
	}
	wrapped, err := a.wrapClientRun(j, clientDir, run)
	if err != nil {
		fail(err)
		return
	}
	phase := "installing"
	switch j.Kind {
	case jobs.KindUninstall:
		phase = "uninstalling"
	case jobs.KindVerify:
		phase = "checking"
	}
	a.jobs.Notify(j.Source, "job.progress", plugins.JobUpdate{JobID: j.ID, Phase: phase})
	stopped, err = a.runClientCommand(ctx, j, run, wrapped)
	if err != nil {
		fail(err)
	}
	// The command exited; the job stays running until the plugin's watch
	// ends it with job.done / job.failed.
	return stopped
}

// wrapClientRun wraps the validated client command for the client's pinned
// prefix: the default runner and none of the game's settings, like a client
// setup (protocol 1.20, S1).
func (a *App) wrapClientRun(j types.Job, clientDir string, run *stores.ClientRun) (*prepared, error) {
	present, err := a.runnerPlugin()
	if err != nil {
		return nil, err
	}
	if !present {
		name := a.clientName(j.Source)
		return nil, apperr.New("game.noRunner",
			fmt.Sprintf("%s needs the runner plugin to run its client", name),
			map[string]string{"title": name + " client"})
	}
	game := types.Game{
		ID:     stores.ClientGameID(j.Source),
		Source: j.Source,
		Title:  j.Title,
		Settings: types.GameSettings{
			WinePrefix: clientDir,
		},
	}
	return a.wrapClient(game, append([]string{run.Exe}, run.Args...),
		run.Env, filepath.Dir(run.Exe), run.Isolation, false, run.Redact)
}

// clientFailed is the failure of a client's command or installer that didn't
// start or exited with an error; a cause that has its own code keeps it.
func clientFailed(what, client string, err error) error {
	if apperr.CodeOf(err) != "" {
		return fmt.Errorf("%s: %w", what, err)
	}
	failed := apperr.Wrap("client.runFailed", err, map[string]string{"client": client})
	failed.Msg = fmt.Sprintf("%s: %v", what, err)
	return failed
}

// runClientCommand runs the wrapped client command to exit, logging to the
// client's session log, isolated when the answer asks for it (protocol
// 1.26). A cancel kills the command tree (an isolated run's helper, whose
// exit ends its namespace) and stops the prefix's wineserver. A command the
// plugin stopped (client.bridgeStop) exits as a stopped one does (143): that
// is no failure, and stopped says so.
func (a *App) runClientCommand(ctx context.Context, j types.Job, run *stores.ClientRun, wrapped *prepared) (stopped bool, err error) {
	lw, err := a.sessions.OpenSessionLog(stores.ClientGameID(j.Source), wrapped.shown(), run.Redact)
	if err != nil {
		lw = nullWriter{}
	}
	defer func() { _ = lw.Close() }()
	cmd := exec.Command(wrapped.args[0], wrapped.args[1:]...)
	cmd.Env = os.Environ()
	for k, v := range wrapped.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Dir = wrapped.dir
	cmd.Stdout, cmd.Stderr = lw, lw
	detachProcess(cmd)
	name := j.Source
	if p, ok := a.plugins.Plugin(j.Source); ok {
		name = p.Manifest.Name
	}
	started, bridge, err := a.startClientCommand(cmd, run.Isolation, j.Source, name, j.ID)
	if err != nil {
		return false, clientFailed("client command", name, err)
	}
	select {
	case <-started.exited:
		if bridge != nil && bridge.stopped.Load() {
			return true, nil
		}
		if started.err != nil {
			return false, clientFailed("client command", name, started.err)
		}
		return false, nil
	case <-ctx.Done():
		started.stop(false)
		<-started.exited
		// Never stop the prefix's wineserver while a client session is
		// live: it would kill the running game along with the command.
		if !a.wineClientRunning(j.Source) {
			a.stopClientWineserver(wrapped)
		}
		return false, ctx.Err()
	}
}
