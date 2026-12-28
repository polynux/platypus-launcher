// Package jobs runs store-plugin installs, updates and uninstalls one at a
// time, and persists the queue in ~/.local/share/platypus/jobs.json so an
// interrupted install resumes after a crash or restart.
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/atomicfile"
	"platypus/internal/jsonrpc"
	"platypus/internal/platform"
	"platypus/internal/plugins"
	"platypus/internal/settings"
	"platypus/internal/types"
)

const (
	KindInstall   = "install"
	KindUpdate    = "update"
	KindUninstall = "uninstall"
	// KindVerify checks an installed game's files (game.verify); with Repair
	// set it restores the damaged ones. KindMove takes an installed game to
	// another folder (game.move, or core's own move when the plugin has none).
	KindVerify = "verify"
	KindMove   = "move"
	// KindBackup backs up a game's saves and KindRestore restores one backup
	// (issue #42). Both are core-run: their own Add* constructors, the
	// prepare size-check skip, RunsInCore, and discardParamsFor ErrNoData.
	KindBackup  = "backup"
	KindRestore = "restore"
	// KindRemove deletes a sideloaded game's Wine prefix and/or game files
	// before forgetting it (issue #43). Like a core move it runs in core:
	// its own AddRemove constructor, no size check, RunsInCore, and no
	// downloaded data to discard.
	KindRemove = "remove"
	// KindWorkshop downloads or updates a game's subscribed Workshop items
	// (workshop.sync, protocol 1.22). The plugin runs it like an update; it
	// writes only Workshop content, so it holds nothing and is never
	// discarded by core.
	KindWorkshop = "workshop"
	// KindRunnerInstall installs a GE-Proton build into the runner folder
	// (issue #142). Like a core move it runs in core: its own
	// AddRunnerInstall constructor, no size check, RunsInCore, and progress
	// through the queue.
	KindRunnerInstall = "runner-install"
	// KindClientSetup installs or repairs a store client in its own
	// Platypus-managed prefix (protocol 1.20, issue #191): the plugin's
	// client.setup job. The job's GameID is the client's pseudo id (see
	// stores.ClientGameID), so a client has at most one setup job like a
	// game has at most one active job.
	KindClientSetup = "client-setup"

	StateQueued   = "queued"
	StateRunning  = "running"
	StatePaused   = "paused"
	StateDone     = "done"
	StateFailed   = "failed"
	StateCanceled = "canceled"
)

// Downloads says whether a job of this kind leaves a partial download behind
// when it is canceled, so whether discarding it deletes anything.
func Downloads(kind string) bool { return kind == KindInstall || kind == KindUpdate }

// Busy is the refusal of a second job for a game that already has one.
func Busy(title, kind string) error {
	return apperr.New("jobs.busy", fmt.Sprintf("%s already has a job queued (%s)", title, kind), map[string]string{"title": title})
}

func unknownJob(id string) error {
	return apperr.New("jobs.unknown", "no job "+id, nil)
}

// Backend talks to the plugin that owns a job.
type Backend interface {
	// Size returns download and disk sizes for an install or update.
	Size(ctx context.Context, job types.Job) (plugins.InstallSize, error)
	// Start asks the plugin to begin the job (game.install, …). The plugin
	// reports progress and the outcome through notifications (Update).
	Start(ctx context.Context, job types.Job) error
	// Cancel asks the plugin to stop the job. It keeps everything downloaded
	// so far: pausing is the same call, and a canceled job resumes with the
	// same job id until it is discarded.
	Cancel(ctx context.Context, job types.Job) error
}

// Discarder is the optional half of a Backend: it deletes the partial data of
// a job that was canceled and will not be resumed (staging chunks, checkpoints
// and, for a fresh install, the half-written install folder). A backend whose
// plugin can't do that returns ErrDiscardUnsupported, or doesn't implement
// Discarder at all; the queue then only forgets the job and notes what may
// remain.
type Discarder interface {
	Discard(ctx context.Context, job types.Job) error
}

// CoreRunner is the optional half of a Backend that runs some moves itself
// (core's own move, when the plugin has none). Such a job isn't the plugin's
// to restart when the plugin exits.
type CoreRunner interface {
	RunsInCore(job types.Job) bool
}

// ErrHeld is what Start returns when the job can't start yet: it goes back to
// the queue and gets its turn at the next Wake.
var ErrHeld = errors.New("the job waits for its turn")

// ErrDiscardUnsupported means the job's plugin has no way to delete the data.
var ErrDiscardUnsupported = errors.New("the plugin can't delete downloaded data")

// ErrNoData means the job has no downloaded data: verify and move jobs work on
// the installed game, so there is nothing of theirs to delete.
var ErrNoData = errors.New("this job has no downloaded data")

// DefaultCleanupAfter is how long a canceled job's partial data is kept.
const DefaultCleanupAfter = 7 * 24 * time.Hour

// cleanupEvery is how often Run looks for canceled jobs past their threshold.
const cleanupEvery = time.Hour

const (
	maxAttempts  = 4               // plugin crashes survived by one job
	keepFinished = 50              // finished jobs kept in history
	saveEvery    = 5 * time.Second // progress persistence interval
	emitEvery    = 250 * time.Millisecond
	// sizeMargin is extra free space required on top of the reported size.
	sizeMargin = 1.02
)

// Queue is safe for concurrent use.
type Queue struct {
	path      string
	b         Backend
	emit      func([]types.Job)
	freeSpace func(path string) (uint64, error)
	// onInstalled is called, outside the queue's lock, when an install or
	// update reports the version it put on disk (job.done's `installed`).
	onInstalled func(job types.Job, installed types.Installed)
	// onFinished is called, outside the lock, when an install, an update, an
	// uninstall or a move is done: the game's folder and version are what the
	// plugin says they are now. A verify only reports, so it doesn't call it.
	onFinished func(job types.Job)
	// onEnded is called, outside the lock, when a job reaches a final state
	// (done, failed or canceled): automatic updates remember the outcome
	// (issue #209). A canceled job is reported too; a pause is not final.
	onEnded func(job types.Job)
	// waits says whether a queued job has to wait for now, and why
	// (SetWaits). It is asked under mu; nil means none has to.
	waits func(job types.Job) (bool, *types.Notice)

	mu  sync.Mutex
	now func() time.Time // injected by tests
	// cleanupAfter is how long a canceled job's data is kept. discarding
	// marks the jobs a cleanup is working on, so a resume can't race it.
	cleanupAfter time.Duration
	discarding   map[string]bool
	cleanupWake  chan struct{}
	// created holds, by job id, the topmost folder prepare created for a
	// running install (see DropEmptyFolder).
	created map[string]string
	// stopStart ends the context of the pass that is starting job starting,
	// from its size check to the backend's answer.
	starting  string
	stopStart context.CancelFunc
	// updateWindow holds queued updates until it opens (issue #207);
	// windowTimer is the single wake-up scheduled for the next opening.
	updateWindow settings.UpdateWindow
	windowTimer  *time.Timer
	windowAt     time.Time
	jobs         []*types.Job
	lastSave     time.Time
	lastEmit     time.Time
	wake         chan struct{}
	pending      chan []types.Job // latest snapshot for the emitter
	// saveErr is why the last save failed, "" when it worked, so a full disk
	// can't silently lose the queue (CORE-12). The queue keeps emitting live
	// state regardless. saveFailures counts the times saves started failing.
	saveErr      string
	saveFailures int
}

type file struct {
	Version int          `json:"version"`
	Jobs    []*types.Job `json:"jobs"`
}

// Open loads the queue. Jobs that were running when Platypus stopped are queued
// again; plugins resume their downloads where the files left off.
func Open(path string, b Backend, emit func([]types.Job)) (*Queue, error) {
	q := &Queue{
		path: path, b: b, emit: emit, freeSpace: platform.FreeSpace, now: time.Now,
		wake: make(chan struct{}, 1), pending: make(chan []types.Job, 1),
		cleanupAfter: DefaultCleanupAfter, discarding: map[string]bool{}, cleanupWake: make(chan struct{}, 1),
	}
	if emit != nil {
		// One emitter keeps events in order; a slow consumer only ever
		// misses intermediate snapshots.
		go func() {
			for jobs := range q.pending {
				emit(jobs)
			}
		}()
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return q, nil
	}
	if err != nil {
		return q, err
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		bad := fmt.Sprintf("%s.bad-%d", path, time.Now().Unix())
		_ = os.Rename(path, bad)
		return q, fmt.Errorf("jobs file is corrupt, moved to %s: %w", bad, err)
	}
	for _, j := range f.Jobs {
		if j == nil || j.ID == "" {
			continue
		}
		if j.State == StateRunning {
			j.State, j.Phase, j.Terms = StateQueued, "resuming", nil
		}
		// Files written before canceled_at existed: the last update is
		// when the job was canceled.
		if j.State == StateCanceled && j.CanceledAt == 0 {
			j.CanceledAt = j.UpdatedAt
		}
		q.jobs = append(q.jobs, j)
	}
	return q, nil
}

// Run processes the queue until ctx is done.
func (q *Queue) Run(ctx context.Context) {
	cleaned := make(chan struct{})
	go func() {
		defer close(cleaned)
		q.cleanupLoop(ctx)
	}()
	defer func() { <-cleaned }()
	q.signal()
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
		}
		q.next(ctx)
	}
}

func (q *Queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// wakeAt asks for another pass when the update window opens or, if that is
// further off, at least every windowCheck (a suspend or clock change must not
// hide the opening). It keeps one timer: an earlier deadline replaces it, a
// later one never postpones it, and a timer that already fired is re-armed.
// Callers hold q.mu.
func (q *Queue) wakeAt(t time.Time) {
	now := q.now()
	at := t
	if at.Sub(now) > windowCheck {
		at = now.Add(windowCheck)
	}
	if q.windowTimer != nil {
		switch {
		case !q.windowAt.After(now):
			// The timer fired or the clock moved past it: re-arm.
			q.windowTimer.Stop()
		case !q.windowAt.After(at):
			return // an earlier wake is already armed
		default:
			q.windowTimer.Stop()
		}
	}
	q.windowAt = at
	q.windowTimer = time.AfterFunc(at.Sub(now), q.signal)
}

// cleanupLoop deletes the data of canceled jobs past the threshold: once at
// startup, hourly, and whenever a cancel or a threshold change asks for it.
// It runs apart from the job loop because a plugin can take a while to wind a
// job down before it deletes anything.
func (q *Queue) cleanupLoop(ctx context.Context) {
	tick := time.NewTicker(cleanupEvery)
	defer tick.Stop()
	for {
		q.Cleanup(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-q.cleanupWake:
		}
	}
}

// next starts the first queued job unless one is already running.
func (q *Queue) next(ctx context.Context) {
	q.mu.Lock()
	var job *types.Job
	var opens time.Time
	for _, j := range q.jobs {
		if j.State == StateRunning {
			q.mu.Unlock()
			return
		}
		if j.State != StateQueued || job != nil {
			continue
		}
		// An update outside its window waits; a later install still runs
		// (issue #207: installs never wait for the schedule).
		if at, waiting := q.waitsForWindow(j); waiting {
			if opens.IsZero() || at.Before(opens) {
				opens = at
			}
			continue
		}
		// What it waits for ends later, and Wake asks for another pass then.
		if q.waits != nil {
			if waiting, _ := q.waits(*j); waiting {
				continue
			}
		}
		job = j
	}
	if job == nil {
		if !opens.IsZero() {
			q.wakeAt(opens)
		}
		q.mu.Unlock()
		return
	}
	job.State = StateRunning
	job.Attempts++
	job.Starts++
	job.Error, job.ErrorCode, job.ErrorParams = "", "", nil
	if job.Phase == "" {
		job.Phase = "starting"
	}
	job.UpdatedAt = time.Now().UnixMilli()
	snapshot := *job
	passCtx, stop := context.WithCancel(ctx)
	defer stop()
	q.starting, q.stopStart = snapshot.ID, stop
	q.changed(true)
	q.mu.Unlock()

	if err := q.prepare(passCtx, snapshot); err != nil {
		q.fail(snapshot.ID, err)
		return
	}
	// Only this loop sets a job running, so a job that isn't running anymore
	// was canceled, paused or ended meanwhile (and maybe queued again).
	q.mu.Lock()
	j := q.find(snapshot.ID)
	running := j != nil && j.State == StateRunning
	q.mu.Unlock()
	if !running {
		q.signal()
		return
	}
	startCtx, cancel := context.WithTimeout(passCtx, startTimeoutFor(snapshot.Kind))
	defer cancel()
	err := q.b.Start(startCtx, snapshot)
	q.mu.Lock()
	q.starting, q.stopStart = "", nil
	q.mu.Unlock()
	if passCtx.Err() != nil && ctx.Err() == nil {
		// Canceled or paused while starting: the backend may have been told
		// to stop before it knew the job.
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_ = q.b.Cancel(cctx, snapshot)
	}
	if err != nil {
		if errors.Is(err, plugins.ErrExited) {
			q.PluginExited(snapshot.Source, err)
			return
		}
		if errors.Is(err, ErrHeld) {
			q.holdStart(snapshot)
			return
		}
		q.fail(snapshot.ID, err)
	}
}

// holdStart puts a job whose start was held back in the queue, as if it never
// had its turn. The next Wake gives it one; a Wake that came meanwhile is
// still pending.
func (q *Queue) holdStart(started types.Job) {
	q.mu.Lock()
	defer q.mu.Unlock()
	j := q.find(started.ID)
	if j == nil || j.State != StateRunning || j.Starts != started.Starts {
		return // canceled, paused or ended meanwhile
	}
	j.State, j.Attempts = StateQueued, j.Attempts-1
	q.changed(true)
}

// startTimeoutFor bounds one job's Start dispatch. Backups run inside Start
// (the uninstall gate backs up before game.uninstall, and backup/restore jobs
// do their work there), so those kinds get longer than the 1 minute default.
func startTimeoutFor(kind string) time.Duration {
	switch kind {
	case KindUninstall, KindBackup, KindRestore:
		return 30 * time.Minute
	default:
		return time.Minute
	}
}

// prepare checks free space and creates the install folder.
func (q *Queue) prepare(ctx context.Context, job types.Job) error {
	if job.Kind == KindUninstall || job.Kind == KindVerify || job.Kind == KindMove || job.Kind == KindBackup || job.Kind == KindRestore || job.Kind == KindRemove || job.Kind == KindRunnerInstall || job.Kind == KindClientSetup {
		return nil // no download, so nothing to size; a move checks its space when it is queued
	}
	sizeCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	size, err := q.b.Size(sizeCtx, job)
	var rpcErr *jsonrpc.Error
	switch {
	case errors.As(err, &rpcErr) && rpcErr.Code == jsonrpc.CodeMethodNotFound:
		// The plugin can't tell; install without the check.
	case err != nil:
		return checkFailed("size check", err, apperr.New("jobs.sizeCheck", fmt.Sprintf("size check: %v", err), map[string]string{"error": err.Error()}))
	default:
		need := size.DiskBytes
		if job.Kind == KindUpdate {
			need = size.DownloadBytes
		}
		free, err := q.freeSpace(job.InstallDir)
		if err != nil {
			return FreeSpaceCheck(err)
		}
		if float64(need)*sizeMargin > float64(free) {
			return NoSpace(job.InstallDir, need, int64(free))
		}
		q.mu.Lock()
		// The probe just ran, so its size is newer than any total kept
		// from an earlier attempt (CORE-15). Progress totals arriving
		// later in this run still win via Notify.
		if j := q.find(job.ID); j != nil && size.DownloadBytes > 0 {
			j.Total = size.DownloadBytes
		}
		q.mu.Unlock()
	}
	if job.Kind == KindInstall {
		top := ""
		for dir := job.InstallDir; ; dir = filepath.Dir(dir) {
			if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) || filepath.Dir(dir) == dir {
				break
			}
			top = dir
		}
		if err := os.MkdirAll(job.InstallDir, 0o755); err != nil {
			return err
		}
		q.mu.Lock()
		if q.created == nil {
			q.created = map[string]string{}
		}
		if _, again := q.created[job.ID]; !again {
			// A resumed job keeps what its first prepare created.
			q.created[job.ID] = top
		}
		q.mu.Unlock()
	}
	return nil
}

// NoSpace is the refusal of a job whose folder has too little room.
func NoSpace(dir string, need, free int64) error {
	return apperr.New("jobs.noSpace", fmt.Sprintf("not enough space in %s: needs %s, %s free", dir, human(need), human(free)),
		map[string]string{"dir": dir, "need": human(need), "free": human(free)})
}

// FreeSpaceCheck is the failure of a job whose folder's free space can't be
// read.
func FreeSpaceCheck(err error) error {
	return checkFailed("free space check", err, apperr.New("jobs.freeSpaceCheck", fmt.Sprintf("free space check: %v", err), map[string]string{"error": err.Error()}))
}

// checkFailed is a failed check: err's own code says more when it has one,
// else coded.
func checkFailed(what string, err error, coded *apperr.Error) error {
	if apperr.CodeOf(err) != "" {
		return fmt.Errorf("%s: %w", what, err)
	}
	return coded
}

// DropEmptyFolder removes the folders the queue created for a running
// install, up from the install folder, while they are empty: nothing
// landed there. Anything that was there before stays.
func (q *Queue) DropEmptyFolder(id string) {
	q.mu.Lock()
	top, dir := q.created[id], ""
	if j := q.find(id); j != nil {
		dir = j.InstallDir
	}
	q.mu.Unlock()
	dropEmpty(top, dir)
}

// dropEmpty removes dir and its parents up to top while they are empty.
func dropEmpty(top, dir string) {
	if top == "" || dir == "" {
		return
	}
	for ; ; dir = filepath.Dir(dir) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 || os.Remove(dir) != nil || dir == top {
			return
		}
	}
}

// SetOnInstalled registers the callback for finished installs and updates that
// report the version they installed (the install ledger).
func (q *Queue) SetOnInstalled(f func(job types.Job, installed types.Installed)) {
	q.mu.Lock()
	q.onInstalled = f
	q.mu.Unlock()
}

// SetOnFinished registers the callback for installs, updates, uninstalls,
// verifies and moves that are done. The job is as it was when it ended.
func (q *Queue) SetOnFinished(f func(job types.Job)) {
	q.mu.Lock()
	q.onFinished = f
	q.mu.Unlock()
}

// SetOnEnded registers the callback for jobs that reach a final state: done,
// failed or canceled. The job is as it was when it ended.
func (q *Queue) SetOnEnded(f func(job types.Job)) {
	q.mu.Lock()
	q.onEnded = f
	q.mu.Unlock()
}

// SetWaits installs the check that keeps a queued job waiting while the ones
// after it may start: an automatic update whose game runs (issue #209), a job
// whose store client is taken. The notice, when there is one, tells the user
// what the job waits for (Job.Waiting). f runs under the queue's lock, so it
// must not call the queue. SetWaits wakes the queue: a job that waited on the
// old answer may start now.
func (q *Queue) SetWaits(f func(job types.Job) (bool, *types.Notice)) {
	q.mu.Lock()
	q.waits = f
	q.mu.Unlock()
	q.signal()
}

// Wake asks for another scheduling pass, e.g. when a game session ends and an
// automatic update may start (issue #209). What a job waited for is over even
// when its turn hasn't come, so the list is sent again.
func (q *Queue) Wake() {
	q.mu.Lock()
	q.send()
	q.mu.Unlock()
	q.signal()
}

// WhileIdle runs claim if source has no job running, and says whether it did.
// None starts before claim returns, so a job either stops the claim or meets
// what it took (SetWaits); a queued one waits behind it, and the list sent
// here says so. claim must not call the queue.
func (q *Queue) WhileIdle(source string, claim func()) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, j := range q.jobs {
		if j.Source == source && j.State == StateRunning {
			return false
		}
	}
	claim()
	q.send()
	return true
}

// Add queues a job. A game has at most one active job.
func (q *Queue) Add(kind, source, gameID, storeGameID, title, installDir string) (types.Job, error) {
	return q.AddTargeted(kind, source, gameID, storeGameID, title, installDir, nil)
}

// AddTargeted queues an install or update of a specific version (the
// `versions` capability). The target is kept with the job, so a resumed or
// retried job installs the same version; it names a channel or build and never
// holds a password.
func (q *Queue) AddTargeted(kind, source, gameID, storeGameID, title, installDir string, target *types.VersionTarget) (types.Job, error) {
	return q.AddWithOptions(kind, source, gameID, storeGameID, title, installDir, target, nil)
}

// AddWithOptions queues like AddTargeted and also keeps the install-option
// choices (the `install-options` capability) with the job. Options are copied
// and never checked here: the caller has resolved them against the store.
func (q *Queue) AddWithOptions(kind, source, gameID, storeGameID, title, installDir string, target *types.VersionTarget, options types.InstallOptions) (types.Job, error) {
	return q.add(kind, source, gameID, storeGameID, title, installDir, target, options, false)
}

// AddAuto queues an update Platypus started by itself (Job.Auto): the queue
// holds it to the update window (issue #207). It takes the same version target
// and install options as AddWithOptions.
func (q *Queue) AddAuto(source, gameID, storeGameID, title, installDir string, target *types.VersionTarget, options types.InstallOptions) (types.Job, error) {
	return q.add(KindUpdate, source, gameID, storeGameID, title, installDir, target, options, true)
}

func (q *Queue) add(kind, source, gameID, storeGameID, title, installDir string, target *types.VersionTarget, options types.InstallOptions, auto bool) (types.Job, error) {
	switch kind {
	case KindInstall, KindUpdate, KindUninstall:
	default:
		return types.Job{}, fmt.Errorf("unknown job kind %q", kind)
	}
	if kind != KindUninstall && !filepath.IsAbs(installDir) {
		return types.Job{}, fmt.Errorf("install folder %q is not an absolute path", installDir)
	}
	if target != nil && kind == KindUninstall {
		return types.Job{}, errors.New("an uninstall has no version target")
	}
	if target != nil {
		t := *target
		target = &t
	}
	if kind == KindUninstall && options != nil {
		return types.Job{}, errors.New("an uninstall has no install options")
	}
	options = types.NormalizeChoices(maps.Clone(options))
	return q.enqueue(&types.Job{
		Kind: kind, Source: source, GameID: gameID, StoreGameID: storeGameID,
		Title: title, InstallDir: installDir, Target: target, Options: options, Auto: auto,
	})
}

// AddVerify queues a check of an installed game's files in installDir. With
// repair set, the plugin restores the files it found damaged; the report of
// the check is kept on the job (Verify).
func (q *Queue) AddVerify(source, gameID, storeGameID, title, installDir string, repair bool) (types.Job, error) {
	if !filepath.IsAbs(installDir) {
		return types.Job{}, fmt.Errorf("install folder %q is not an absolute path", installDir)
	}
	return q.enqueue(&types.Job{
		Kind: KindVerify, Source: source, GameID: gameID, StoreGameID: storeGameID,
		Title: title, InstallDir: installDir, Repair: repair,
	})
}

// AddWorkshop queues a Workshop sync of an installed game's subscriptions.
// The plugin chooses where the content lands inside the game's folder.
func (q *Queue) AddWorkshop(source, gameID, storeGameID, title, installDir string) (types.Job, error) {
	if !filepath.IsAbs(installDir) {
		return types.Job{}, fmt.Errorf("install folder %q is not an absolute path", installDir)
	}
	return q.enqueue(&types.Job{
		Kind: KindWorkshop, Source: source, GameID: gameID, StoreGameID: storeGameID,
		Title: title, InstallDir: installDir,
	})
}

// AddBackup queues a core-run save backup of a game's saves. trigger names
// why it runs ("manual", "uninstall", "after-session", "before-restore") and
// rides in Destination (no new Job field, so old queue files still parse).
func (q *Queue) AddBackup(source, gameID, storeGameID, title, installDir, trigger string) (types.Job, error) {
	if trigger == "" {
		trigger = "manual"
	}
	return q.enqueue(&types.Job{
		Kind: KindBackup, Source: source, GameID: gameID, StoreGameID: storeGameID,
		Title: title, InstallDir: installDir, Destination: trigger,
	})
}

// AddRestore queues a core-run restore of one backup version. The backup id
// rides in Destination (no new Job field, so old queue files still parse).
func (q *Queue) AddRestore(source, gameID, storeGameID, title, installDir, backupID string) (types.Job, error) {
	if backupID == "" {
		return types.Job{}, errors.New("a restore needs a backup id")
	}
	return q.enqueue(&types.Job{
		Kind: KindRestore, Source: source, GameID: gameID, StoreGameID: storeGameID,
		Title: title, InstallDir: installDir, Destination: backupID,
	})
}

// AddMove queues moving an installed game from installDir to destination.
// Both must be absolute; the move itself checks what the folders hold.
func (q *Queue) AddMove(source, gameID, storeGameID, title, installDir, destination string) (types.Job, error) {
	if !filepath.IsAbs(installDir) || !filepath.IsAbs(destination) {
		return types.Job{}, errors.New("a move needs absolute folders")
	}
	return q.enqueue(&types.Job{
		Kind: KindMove, Source: source, GameID: gameID, StoreGameID: storeGameID,
		Title: title, InstallDir: installDir, Destination: destination,
	})
}

// AddRemove queues deleting a sideloaded game's Wine prefix and/or game
// files (issue #43). At least one of deletePrefix and deleteFiles is set;
// the job recomputes the paths itself, so the queue keeps only the flags.
func (q *Queue) AddRemove(source, gameID, storeGameID, title string, deletePrefix, deleteFiles, allowNoSaves bool) (types.Job, error) {
	if !deletePrefix && !deleteFiles {
		return types.Job{}, errors.New("a removal deletes the prefix, the files, or both")
	}
	return q.enqueue(&types.Job{
		Kind: KindRemove, Source: source, GameID: gameID, StoreGameID: storeGameID,
		Title: title, DeletePrefix: deletePrefix, DeleteFiles: deleteFiles, AllowNoSaves: allowNoSaves,
	})
}

// AddRunnerInstall queues installing one runner build (issue #142): tag is
// the GE-Proton release tag, title its display name, installDir the runner
// folder. The job resolves the download URL itself, so the queue keeps only
// the tag.
func (q *Queue) AddRunnerInstall(source, gameID, tag, title, installDir string) (types.Job, error) {
	if tag == "" {
		return types.Job{}, errors.New("a runner install needs a version tag")
	}
	if !filepath.IsAbs(installDir) {
		return types.Job{}, fmt.Errorf("install folder %q is not an absolute path", installDir)
	}
	return q.enqueue(&types.Job{
		Kind: KindRunnerInstall, Source: source, GameID: gameID, StoreGameID: tag,
		Title: title, InstallDir: installDir,
	})
}

// AddClientSetup queues installing or repairing a store client in installDir,
// its own Platypus-managed prefix (protocol 1.20, issue #191). gameID is the
// client's pseudo id, so a client has at most one setup job; confirmed says
// the user accepted the installer's download prompt. The core runs the
// installer's spec itself and reports the outcome through the queue.
func (q *Queue) AddClientSetup(source, gameID, title, installDir string, confirmed bool) (types.Job, error) {
	if !filepath.IsAbs(installDir) {
		return types.Job{}, fmt.Errorf("client prefix %q is not an absolute path", installDir)
	}
	return q.enqueue(&types.Job{
		Kind: KindClientSetup, Source: source, GameID: gameID, StoreGameID: "client",
		Title: title, InstallDir: installDir, Confirmed: confirmed,
	})
}

// enqueue queues a new job. A game has at most one job holding it.
func (q *Queue) enqueue(j *types.Job) (types.Job, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, o := range q.jobs {
		if o.GameID == j.GameID && holdsGame(o) {
			return types.Job{}, Busy(j.Title, o.Kind)
		}
	}
	now := time.Now().UnixMilli()
	j.ID, j.State, j.Percent = newID(), StateQueued, -1
	j.CreatedAt, j.UpdatedAt = now, now
	q.jobs = append(q.jobs, j)
	q.changed(true)
	q.signal()
	return *j, nil
}

// holdsGame is true for jobs that keep a game from getting another job: the
// ones in the queue and the paused ones, which resume later.
func holdsGame(j *types.Job) bool {
	return j.State == StateQueued || j.State == StateRunning || j.State == StatePaused
}

// Holding returns a job of one of kinds that holds the game (queued, running
// or paused), if there is one.
func (q *Queue) Holding(gameID string, kinds ...string) (types.Job, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, j := range q.jobs {
		if j.GameID == gameID && holdsGame(j) && slices.Contains(kinds, j.Kind) {
			return *j, true
		}
	}
	return types.Job{}, false
}

// FinishPlaced marks a move done once the game is at its destination, or a
// restore once its files are written. A cancel or pause that came after that
// can't undo it, so the job ends done whatever state it was left in.
func (q *Queue) FinishPlaced(id string) {
	q.mu.Lock()
	j := q.find(id)
	if j == nil || j.Kind != KindMove && j.Kind != KindRestore {
		q.mu.Unlock()
		return
	}
	if finished := q.onFinished; finished != nil && j.Kind == KindMove {
		// Before the job reads as done, like Notify's job.done.
		job := *j
		end(&job, StateDone, "")
		q.mu.Unlock()
		finished(job)
		q.mu.Lock()
		if j = q.find(id); j == nil {
			q.mu.Unlock()
			return
		}
	}
	j.State, j.Error, j.Speed, j.Phase = StateDone, "", 0, ""
	j.ErrorCode, j.ErrorParams = "", nil
	j.CanceledAt, j.CleanedAt = 0, 0
	j.Percent = 100
	if j.Total > 0 {
		j.Bytes = j.Total
	}
	j.UpdatedAt = q.now().UnixMilli()
	ended, onEnded := *j, q.onEnded
	q.trim()
	q.changed(true)
	q.mu.Unlock()
	if onEnded != nil {
		onEnded(ended)
	}
	q.signal()
}

// Cancel stops a queued, running or paused job. Its downloaded data stays
// until the cleanup threshold passes (or Discard); until then Resume picks it
// up again.
func (q *Queue) Cancel(ctx context.Context, id string) error {
	q.mu.Lock()
	j := q.find(id)
	if j == nil {
		q.mu.Unlock()
		return unknownJob(id)
	}
	state, snapshot := j.State, *j
	if !holdsGame(j) {
		q.mu.Unlock()
		return nil
	}
	j.State, j.Phase, j.Speed = StateCanceled, "", 0
	j.CanceledAt, j.CleanedAt = q.now().UnixMilli(), 0
	setLeftover(j, types.Notice{})
	j.UpdatedAt = j.CanceledAt
	ended := *j
	q.abortStart(id)
	q.changed(true)
	onEnded := q.onEnded
	q.mu.Unlock()
	if onEnded != nil {
		onEnded(ended)
	}
	if state == StateRunning {
		// Best effort: the job is canceled for Platypus either way, and later
		// notifications for it are ignored.
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_ = q.b.Cancel(cctx, snapshot)
	}
	q.signal()
	q.wakeCleanup() // threshold 0 deletes right away
	return nil
}

// abortStart ends the pass that is still starting job id, if there is one.
// Callers hold q.mu.
func (q *Queue) abortStart(id string) {
	if q.stopStart != nil && q.starting == id {
		q.stopStart()
	}
}

// Pause stops a queued or running job and keeps all its data. The plugin is
// asked to stop like a cancel; the job stays paused, across restarts, until
// Resume. It doesn't hold up the rest of the queue.
func (q *Queue) Pause(ctx context.Context, id string) error {
	q.mu.Lock()
	j := q.find(id)
	if j == nil {
		q.mu.Unlock()
		return unknownJob(id)
	}
	state, snapshot := j.State, *j
	if state != StateQueued && state != StateRunning {
		q.mu.Unlock()
		return nil
	}
	j.State, j.Phase, j.Speed = StatePaused, "", 0
	j.UpdatedAt = q.now().UnixMilli()
	q.abortStart(id)
	q.changed(true)
	q.mu.Unlock()
	if state == StateRunning {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_ = q.b.Cancel(cctx, snapshot)
	}
	q.signal()
	return nil
}

// Resume queues a paused or canceled job again, with the same job id so the
// plugin continues from what is on disk. A canceled job whose data was already
// deleted starts over.
func (q *Queue) Resume(id string) error {
	return q.requeue(id, StatePaused, StateCanceled)
}

// Retry queues a failed or canceled job again.
func (q *Queue) Retry(id string) error {
	return q.requeue(id, StateFailed, StateCanceled)
}

func (q *Queue) requeue(id string, from ...string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	j := q.find(id)
	if j == nil {
		return unknownJob(id)
	}
	if !slices.Contains(from, j.State) {
		return nil
	}
	if q.discarding[id] {
		return apperr.New("jobs.cleaning", fmt.Sprintf("%s is being cleaned up; try again in a moment", j.Title), map[string]string{"title": j.Title})
	}
	for _, o := range q.jobs {
		if o != j && o.GameID == j.GameID && holdsGame(o) {
			return Busy(j.Title, o.Kind)
		}
	}
	// A resumed run starts counting crashes afresh. Pausing or canceling and
	// resuming shows "resuming" until the plugin reports.
	was := j.State
	j.State, j.Error, j.Phase, j.Attempts = StateQueued, "", "", 0
	j.CanceledAt, j.CleanedAt = 0, 0
	setLeftover(j, types.Notice{})
	if was != StateFailed {
		j.Phase = "resuming"
	}
	j.UpdatedAt = q.now().UnixMilli()
	q.changed(true)
	q.signal()
	return nil
}

// MoveToFront moves a queued or paused job to the front of the waiters, so
// it is the next job to start. Running jobs keep running; finished jobs
// (done, failed, canceled) are left where they are. The new order is saved
// and broadcast like any other queue change.
func (q *Queue) MoveToFront(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	j := q.find(id)
	if j == nil {
		return unknownJob(id)
	}
	if j.State != StateQueued && j.State != StatePaused {
		return nil
	}
	for i, o := range q.jobs {
		if o == j {
			q.jobs = append(q.jobs[:i], q.jobs[i+1:]...)
			break
		}
	}
	at := len(q.jobs)
	for i, o := range q.jobs {
		if o.State == StateQueued || o.State == StatePaused {
			at = i
			break
		}
	}
	// Never ahead of the running job: it keeps running, and after a
	// restart (Open requeues it in place) it must still start first, not
	// the moved job. A paused waiter ahead of the run stays ahead.
	for i, o := range q.jobs {
		if o.State == StateRunning && i+1 > at {
			at = i + 1
		}
	}
	q.jobs = append(q.jobs, nil)
	copy(q.jobs[at+1:], q.jobs[at:])
	q.jobs[at] = j
	j.UpdatedAt = q.now().UnixMilli()
	q.changed(true)
	q.signal()
	return nil
}

// ClearFinished drops done, failed and canceled jobs from the list. A canceled
// job whose data hasn't been deleted yet stays, so clearing the list can't
// orphan downloaded data nobody tracks anymore.
func (q *Queue) ClearFinished() {
	q.mu.Lock()
	defer q.mu.Unlock()
	kept := q.jobs[:0]
	for _, j := range q.jobs {
		if holdsGame(j) || q.holdsData(j) {
			kept = append(kept, j)
		} else {
			delete(q.created, j.ID)
		}
	}
	q.jobs = kept
	q.changed(true)
}

// holdsData is true for a canceled download whose partial data is still on
// disk. Callers hold q.mu.
func (q *Queue) holdsData(j *types.Job) bool {
	return j.State == StateCanceled && j.CleanedAt == 0 && Downloads(j.Kind)
}

func (q *Queue) List() []types.Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.list()
}

// TakeTerms returns the running job id as it waits on its terms
// (job.terms, protocol 1.26) and clears them: the user has answered. It
// reports false when the job isn't running or waits on none.
func (q *Queue) TakeTerms(id string) (types.Job, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	j := q.find(id)
	if j == nil || j.State != StateRunning || len(j.Terms) == 0 {
		return types.Job{}, false
	}
	job := *j
	j.Terms = nil
	j.UpdatedAt = time.Now().UnixMilli()
	q.changed(false)
	return job, true
}

func (q *Queue) list() []types.Job {
	out := make([]types.Job, len(q.jobs))
	for i, j := range q.jobs {
		out[i] = *j
		if j.State == StateQueued && q.waits != nil {
			_, out[i].Waiting = q.waits(*j)
		}
	}
	return out
}

// Notify applies a job.progress, job.done, job.failed or job.terms notification from
// source. Notifications for another plugin's jobs, or for jobs that aren't
// running, are ignored.
func (q *Queue) Notify(source, method string, u plugins.JobUpdate) {
	switch method {
	case "job.done":
		if u.Verify != nil {
			q.setVerify(source, u.JobID, *u.Verify)
		}
		// The hooks run before the job reads as done, so anyone who sees
		// Done (the UI, a refresh) also sees the ledger entry and the
		// cleared relocation. They get the job as it ends.
		q.mu.Lock()
		j := q.find(u.JobID)
		if j == nil || j.Source != source || j.State != StateRunning {
			q.mu.Unlock()
			return
		}
		job := *j
		end(&job, StateDone, "")
		installed, finished := q.onInstalled, q.onFinished
		q.mu.Unlock()
		if u.Installed != nil && job.Kind != KindUninstall && installed != nil {
			installed(job, *u.Installed)
		}
		if (job.Kind == KindInstall || job.Kind == KindUpdate || job.Kind == KindUninstall || job.Kind == KindVerify || job.Kind == KindMove || job.Kind == KindRemove || job.Kind == KindWorkshop) && finished != nil {
			finished(job)
		}
		q.finish(job.ID, StateDone, "")
		return
	case "job.failed":
		msg := u.Error
		if msg == "" {
			msg = "failed"
		}
		if q.runsFor(source, u.JobID) {
			q.finish(u.JobID, StateFailed, msg)
		}
		return
	case "job.terms":
		q.mu.Lock()
		if j := q.find(u.JobID); j != nil && j.Source == source && j.State == StateRunning {
			j.Terms = u.Terms
			j.UpdatedAt = time.Now().UnixMilli()
			q.changed(false)
		}
		q.mu.Unlock()
		return
	case "job.progress":
	default:
		return
	}
	q.mu.Lock()
	j := q.find(u.JobID)
	if j == nil || j.Source != source || j.State != StateRunning {
		q.mu.Unlock()
		return
	}
	if u.Phase != "" {
		j.Phase = u.Phase
	}
	if u.Total > 0 {
		j.Total = u.Total
	}
	if u.Bytes >= 0 {
		j.Bytes = u.Bytes
		if j.Total > 0 && j.Bytes > j.Total {
			j.Bytes = j.Total
		}
	}
	j.Speed = u.Speed
	switch {
	case u.Percent != nil:
		j.Percent = min(max(*u.Percent, 0), 100)
		// A plugin that reports only a percentage still gets a byte readout,
		// estimated from the size Platypus queued the job with.
		if u.Bytes == 0 && j.Total > 0 {
			j.Bytes = int64(j.Percent / 100 * float64(j.Total))
		}
	case j.Total > 0:
		j.Percent = min(float64(j.Bytes)/float64(j.Total)*100, 100)
	}
	j.UpdatedAt = time.Now().UnixMilli()
	q.changed(false)
	q.mu.Unlock()
}

// setVerify keeps what a verify job found, for the job's running source.
func (q *Queue) setVerify(source, id string, report types.VerifyReport) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if j := q.find(id); j != nil && j.Source == source && j.State == StateRunning {
		j.Verify = &report
	}
}

// SetLeftover notes what a finished move could not clean up: the old folder,
// still on disk after the game was moved. The job stays done.
func (q *Queue) SetLeftover(id string, note types.Notice) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if j := q.find(id); j != nil {
		setLeftover(j, note)
		q.changed(true)
	}
}

func setLeftover(j *types.Job, note types.Notice) {
	j.Leftover, j.LeftoverCode, j.LeftoverParams = note.Message, note.Code, note.Params
}

// PluginExited restarts the running job of a plugin that crashed. The plugin
// manager waits out its restart backoff when the job starts again.
func (q *Queue) PluginExited(source string, err error) {
	core, _ := q.b.(CoreRunner)
	var gaveUp []string
	q.mu.Lock()
	for _, j := range q.jobs {
		if j.Source != source || j.State != StateRunning {
			continue
		}
		if core != nil && core.RunsInCore(*j) {
			continue // core's own move: its goroutine is still at work, not the plugin
		}
		if j.Attempts >= maxAttempts {
			gaveUp = append(gaveUp, j.ID)
			continue
		}
		j.State, j.Phase, j.Speed = StateQueued, "plugin restarted, resuming", 0
		j.UpdatedAt = time.Now().UnixMilli()
	}
	q.changed(true)
	q.mu.Unlock()
	for _, id := range gaveUp {
		q.fail(id, apperr.New("jobs.pluginCrashed", fmt.Sprintf("the plugin crashed %d times: %v", maxAttempts, err),
			map[string]string{"count": strconv.Itoa(maxAttempts)}))
	}
	q.signal()
}

// FailSource fails the running job of a plugin that was stopped on purpose
// (disabled, changed, removed), which won't report back.
func (q *Queue) FailSource(source string, err error) {
	q.mu.Lock()
	var ids []string
	for _, j := range q.jobs {
		if j.Source == source && j.State == StateRunning {
			ids = append(ids, j.ID)
		}
	}
	q.mu.Unlock()
	for _, id := range ids {
		q.fail(id, err)
	}
}

// Fail ends a running job that source owns with a core error. A coded one,
// wrapped or not, keeps its code for the UI.
func (q *Queue) Fail(source, id string, err error) {
	if q.runsFor(source, id) {
		q.fail(id, err)
	}
}

// runsFor says whether id is a running job that source owns.
func (q *Queue) runsFor(source, id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	j := q.find(id)
	return j != nil && j.Source == source && j.State == StateRunning
}

// fail ends a running job with err; a coded error keeps its code and
// params, so the UI can translate it.
func (q *Queue) fail(id string, err error) {
	q.finishCoded(id, StateFailed, err.Error(), apperr.CodeOf(err), apperr.ParamsOf(err))
}

func (q *Queue) finish(id, state, msg string) { q.finishCoded(id, state, msg, "", nil) }

func (q *Queue) finishCoded(id, state, msg, code string, params map[string]string) {
	q.mu.Lock()
	j := q.find(id)
	var top, dir string
	if j != nil && j.State == StateRunning && state == StateFailed {
		// A failed install leaves no empty folder behind.
		top, dir = q.created[id], j.InstallDir
	}
	if j == nil || j.State == StateRunning || (!holdsGame(j) && j.State != StateCanceled) {
		// A paused or canceled job keeps its folder for its resume; trim
		// forgets it once the job leaves the list.
		delete(q.created, id)
	}
	var ended *types.Job
	if j != nil && j.State == StateRunning {
		end(j, state, msg)
		j.ErrorCode, j.ErrorParams = code, params
		snapshot := *j
		ended = &snapshot
	}
	q.trim()
	q.changed(true)
	onEnded := q.onEnded
	q.mu.Unlock()
	dropEmpty(top, dir) // only once the job ended: a pause can't come between
	if ended != nil && onEnded != nil {
		onEnded(*ended)
	}
	q.signal()
}

// end sets a running job's final state and the fields that go with it.
func end(j *types.Job, state, msg string) {
	j.State, j.Error, j.Speed, j.Terms = state, msg, 0, nil
	if state == StateDone {
		j.Percent, j.Phase = 100, ""
		if j.Total > 0 {
			j.Bytes = j.Total
		}
	}
	j.UpdatedAt = time.Now().UnixMilli()
}

// trim drops the oldest finished jobs beyond keepFinished. Callers hold q.mu.
func (q *Queue) trim() {
	finished := 0
	for _, j := range q.jobs {
		if !holdsGame(j) {
			finished++
		}
	}
	if finished <= keepFinished {
		return
	}
	drop := finished - keepFinished
	kept := q.jobs[:0]
	for _, j := range q.jobs {
		if drop > 0 && !holdsGame(j) && !q.holdsData(j) {
			drop--
			delete(q.created, j.ID)
			continue
		}
		kept = append(kept, j)
	}
	q.jobs = kept
}

func (q *Queue) find(id string) *types.Job {
	for _, j := range q.jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

// SetAllowNoSaves marks an uninstall to proceed without a save backup (issue
// #42): the user checked "delete without a save backup" after the gate found
// no known save paths.
func (q *Queue) SetAllowNoSaves(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	j := q.find(id)
	if j == nil {
		return unknownJob(id)
	}
	if j.Kind != KindUninstall {
		return fmt.Errorf("only an uninstall skips its save backup")
	}
	j.AllowNoSaves = true
	q.changed(true)
	return nil
}

// changed saves and emits. State changes do both at once; progress is
// throttled. A failed save is remembered (see SaveError) but never blocks the
// live UI. Callers hold q.mu.
func (q *Queue) changed(state bool) {
	now := time.Now()
	if state || now.Sub(q.lastSave) >= saveEvery {
		q.lastSave = now
		q.noteSave(q.save())
	}
	if state || now.Sub(q.lastEmit) >= emitEvery {
		q.lastEmit = now
		q.send()
	}
}

// send emits the list as it is now. Callers hold q.mu.
func (q *Queue) send() {
	if q.emit == nil {
		return
	}
	select {
	case <-q.pending:
	default:
	}
	q.pending <- q.list()
}

func (q *Queue) save() error {
	return atomicfile.WriteJSON(q.path, file{Version: 1, Jobs: q.jobs})
}

// SetClock replaces the time source (tests).
func (q *Queue) SetClock(now func() time.Time) {
	q.mu.Lock()
	q.now = now
	q.mu.Unlock()
}

// SetCleanupAfter sets how long a canceled job's data is kept before it is
// deleted; 0 deletes it as soon as the job is canceled. Canceled jobs already
// older than the new threshold are cleaned right away.
func (q *Queue) SetCleanupAfter(d time.Duration) {
	q.mu.Lock()
	q.cleanupAfter = max(d, 0)
	q.mu.Unlock()
	q.wakeCleanup()
}

func (q *Queue) wakeCleanup() {
	select {
	case q.cleanupWake <- struct{}{}:
	default:
	}
}

// Cleanup deletes the data of every canceled job older than the threshold.
// Paused jobs, and jobs in the queue, are never touched.
func (q *Queue) Cleanup(ctx context.Context) {
	q.mu.Lock()
	cutoff := q.now().Add(-q.cleanupAfter).UnixMilli()
	var ids []string
	for _, j := range q.jobs {
		if q.holdsData(j) && j.CanceledAt <= cutoff {
			ids = append(ids, j.ID)
		}
	}
	q.mu.Unlock()
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		_ = q.Discard(ctx, id)
	}
}

// Discard deletes the downloaded data of a canceled job now. Only canceled
// jobs qualify: pausing keeps data for good, and a queued or running job is
// still using it. A plugin that can't delete anything leaves the job
// forgotten, with a note about what may remain on disk.
func (q *Queue) Discard(ctx context.Context, id string) error {
	q.mu.Lock()
	j := q.find(id)
	if j == nil {
		q.mu.Unlock()
		return unknownJob(id)
	}
	if !Downloads(j.Kind) {
		q.mu.Unlock()
		return apperr.Wrap("jobs.noData", fmt.Errorf("%s: %w", j.Title, ErrNoData), map[string]string{"title": j.Title})
	}
	if j.State != StateCanceled {
		q.mu.Unlock()
		return apperr.New("jobs.notCanceled", fmt.Sprintf("%s isn't canceled; cancel it before discarding its data", j.Title), map[string]string{"title": j.Title})
	}
	if j.CleanedAt != 0 || q.discarding[id] {
		q.mu.Unlock()
		return nil
	}
	snapshot := *j
	q.discarding[id] = true
	q.mu.Unlock()

	err := ErrDiscardUnsupported
	if d, ok := q.b.(Discarder); ok {
		dctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err = d.Discard(dctx, snapshot)
		cancel()
	}
	var rpcErr *jsonrpc.Error
	unsupported := errors.Is(err, ErrDiscardUnsupported) || (errors.As(err, &rpcErr) && rpcErr.Code == jsonrpc.CodeMethodNotFound)

	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.discarding, id)
	j = q.find(id)
	if j == nil || j.State != StateCanceled {
		return nil
	}
	switch {
	case err == nil:
		j.CleanedAt = q.now().UnixMilli()
		setLeftover(j, types.Notice{})
	case unsupported:
		j.CleanedAt = q.now().UnixMilli()
		setLeftover(j, types.NewNotice("jobs.leftover", fmt.Sprintf("The %s plugin can't delete a partial download. Files may remain in %s.", j.Source, j.InstallDir),
			map[string]string{"plugin": j.Source, "path": j.InstallDir}))
	case apperr.CodeOf(err) != "": // it says itself why the data is still there
		setLeftover(j, types.Notice{Message: err.Error(), Code: apperr.CodeOf(err), Params: apperr.ParamsOf(err)})
	default:
		setLeftover(j, types.NewNotice("jobs.discardFailed", "Couldn't delete the downloaded data: "+err.Error(), map[string]string{"error": err.Error()}))
	}
	j.UpdatedAt = q.now().UnixMilli()
	q.changed(true)
	if err != nil && !unsupported {
		return err
	}
	return nil
}

// noteSave remembers how a save went. Callers hold q.mu.
func (q *Queue) noteSave(err error) {
	if err == nil {
		q.saveErr = ""
		return
	}
	if q.saveErr == "" {
		q.saveFailures++
	}
	// The queue's own file, not the temp file or folder the save tripped on.
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	switch {
	case errors.As(err, &pathErr):
		err = pathErr.Err
	case errors.As(err, &linkErr):
		err = linkErr.Err
	}
	q.saveErr = q.path + ": " + err.Error()
}

// SaveError is why the queue's last save failed, "" when it worked, and which
// failure it is: saves that keep failing are one, until one works.
func (q *Queue) SaveError() (reason string, failure int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.saveErr, q.saveFailures
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// HumanBytes writes a size the way the queue's messages do: 1.2 GB.
func HumanBytes(b int64) string { return human(b) }

// human formats bytes in decimal units, like the UI and file managers.
func human(b int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB", "EB"}
	v, i := float64(b), 0
	for v >= 1000 && i < len(units)-1 {
		v /= 1000
		i++
	}
	if i == 0 || v >= 100 {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}
