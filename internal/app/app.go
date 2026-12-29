package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/chat"
	"platypus/internal/clientns"
	"platypus/internal/cloudsync"
	"platypus/internal/dataplug"
	"platypus/internal/jobs"
	"platypus/internal/ledger"
	"platypus/internal/netstate"
	"platypus/internal/onlineart"
	"platypus/internal/paths"
	"platypus/internal/playlog"
	"platypus/internal/plugins"
	"platypus/internal/runner"
	"platypus/internal/savebackup"
	"platypus/internal/session"
	"platypus/internal/settings"
	"platypus/internal/social"
	"platypus/internal/stores"
	"platypus/internal/types"
)

// How long a store plugin gets for library.list (legendary refreshes its
// catalogue over the network) and for a launch spec.
const (
	libraryTimeout = 2 * time.Minute
	launchTimeout  = time.Minute
)

// App struct
type App struct {
	// host is how the App reaches the shell it runs in: events, log, dialogs (host.go).
	host     Host
	ctx      context.Context
	stop     context.CancelFunc
	plugins  *plugins.Manager
	settings *settings.Store
	jobs     *jobs.Queue
	// queueFailureTold is the last failure to save the queue the user was told of.
	queueFailureTold int
	compatHints      compatHintCache
	compatFacts      *compatFactsCache
	stores           *stores.Registry
	sessions         *session.Tracker
	cloud            *cloudsync.Orchestrator
	social           *social.Manager // friends lists of plugins with the social capability
	chat             *chat.Manager   // conversations with friends (the chat capability, protocol 1.9)
	socialMu         sync.Mutex
	socialGames      map[string]socialGame // launched store games by Platypus game id, for "playing"
	// familyEmit delivers family.warning notifications to the UI (the
	// "family" event). Nil until the window exists; tests replace it.
	familyEmit func(types.FamilyWarning)
	// libraryEmit delivers a library scan's partial results to the UI (the
	// "library-partial" event). Nil until the window exists.
	libraryEmit func(types.Library)
	// settingsLocks orders the settings saves and starts of each plugin.
	settingsLocks  settingsLocks
	moves          coreMoves
	removes        coreMoves // core-run removals (issue #43), like moves
	runnerInstalls coreMoves // core-run runner installs (issue #142), like moves
	clientSetups   coreMoves // core-run client setups (protocol 1.20), like moves
	clientRuns     coreMoves // core-run client commands (protocol 1.23), like setups
	// clientRunMu guards clientRunSource: the target of each running
	// clientRun job, so launches hold while the client's command runs.
	clientRunMu     sync.Mutex
	clientRunSource map[string]clientRunTarget
	// clientOpens tracks the standalone clients opened from the plugin card
	// (protocol 1.25), one run per source, so shutdown stops them and the
	// tests can stop them too. They are not sessions: no session event, no
	// playlog row, no tray or auto-update hold.
	clientOpens openTracker
	// refreshes tracks the library refreshes through a store's client
	// (protocol 1.27), by source.
	refreshes refreshTracker
	// bridges tracks the isolated client runs with a page bridge (protocol
	// 1.26), by run id, so plugin bridge calls reach their client.
	bridges bridgeTracker
	// isolationCheck says whether an isolated client run can start here;
	// nil means clientns.Check. Tests replace it.
	isolationCheck func() error
	// isolatedStart starts an isolated client run: clientns.Start when nil.
	// Tests that must not create namespaces run the command directly.
	isolatedStart func(*exec.Cmd, clientns.Options) (*clientns.Box, error)
	// enterRun is the command prefix that runs a command inside an isolated
	// client run, by its process: enterNamespaces when nil. Tests whose runs
	// have no namespace replace it.
	enterRun func(pid int) []string
	// pluginEndWait overrides the pluginEndWait constant (tests).
	pluginEndWait time.Duration
	// clientQuits are the canceled jobs' clients still on their way out
	// (cancelClientRun): the shutdown waits for them.
	clientQuits sync.WaitGroup
	quitsOver   bool // that wait began (under clientRunMu)
	// running is done once the app closes (stop); nil in most tests.
	running context.Context
	// clientQuitWait overrides the clientQuitWait constant (tests).
	clientQuitWait time.Duration
	// wineMu guards wineNotes: the wine clients running now, so SetupClient
	// refuses while one does (issue #191).
	wineMu    sync.Mutex
	wineNotes map[*wineNote]bool
	custom    customStore // the user's titles and art (app_customize.go)
	ledger    *ledger.Ledger
	// artwork is the online art lookup for sideloaded games (issue #36).
	// Nil means the live Steam endpoints; tests inject an httptest client.
	artwork *onlineart.Client
	// artCacheMu guards artCache.
	artCacheMu sync.Mutex
	// artCache remembers the GOG hits of recent SearchArtOnline calls by
	// "source:id", so an apply downloads exactly what the user saw: the
	// apply's game title may differ from the searched title, and GOG has no
	// lookup by product id. Bounded (artCacheMax); never leaves the process.
	artCache map[string]onlineart.Candidate
	// sessionRunning says whether a game has a session open. Nil asks the
	// session tracker; tests replace it.
	sessionRunning func(gameID string) bool
	// data holds the built-in fixes and tweaks plus every valid data plugin's.
	data *dataplug.Registry

	tweaksMu     sync.Mutex
	tweaksCached bool
	tweaks       []types.Tweak
	// stats caches the store playtime and the achievement progress (protocol 1.7).
	stats statsCache
	// dataDir is Platypus's data folder (settings.json lives inside it);
	// the sideloaded game-info disk cache lives there too (issue #38).
	dataDir string
	// optHome/optDataDir/optCacheDir/optPluginsDir are the explicit folders
	// from Options (issue #41); empty means "resolve at startup".
	optHome       string
	optDataDir    string
	optCacheDir   string
	optPluginsDir string
	// cacheDir is the resolved cache folder (only re-fetchable data).
	cacheDir string
	// infoCacheMu guards infoCache.
	infoCacheMu sync.Mutex
	// infoCache is the disk-backed GameDetails of sideloaded games by game
	// id (issue #38); infoCacheLoaded says the file was read. Never leaves
	// the data dir.
	infoCache       map[string]gameInfoEntry
	infoCacheLoaded bool
	// playlog is Platypus's own session log (issue #15): the local side of
	// the playtime and last-played numbers applyPlaytime merges.
	playlog *playlog.Log
	// sizes caches what the store says an install needs (app_installsize.go).
	sizes sizeCache
	// diskUsage caches the disk usage snapshot (app_diskusage.go, issue
	// #50). diskGames lists the games a scan measures; nil means the
	// library, and tests replace it so no plugin is needed.
	diskUsage diskUsageCache
	diskGames func() ([]types.Game, error)
	// library caches one listing per source; a finished job, a plugin change
	// or a manual rescan invalidates explicitly (app_library.go, issue #27).
	// scanMu serializes concurrent scans so the second serves the first
	// one's fresh cache instead of listing the same slow stores twice.
	library libraryCache
	scanMu  sync.Mutex
	// autoUpdateMu serializes the automatic-update checks (issue #209): a
	// library refresh and the periodic tick may overlap. autoChecks tracks the
	// checks started after a read, so shutdown waits for them, and autoMu
	// guards autoTries, each game's last automatic update attempt.
	autoUpdateMu sync.Mutex
	autoChecks   sync.WaitGroup
	autoMu       sync.Mutex
	autoTries    map[string]autoTry
	// auth caches one login state per plugin: the Plugins view asks on every
	// visit, and asking costs the plugin a store round trip (app_auth.go,
	// issue #28). Served immediately, refreshed in the background.
	auth authCache

	gameMu    sync.Mutex
	gameLocks map[string]*sync.Mutex // by game id; see lockGame
	// localeMu guards systemLangs, the desktop languages the shell reports
	// (issue #39, phase 4). The setting lives in settings.Store; the
	// effective locale is setting else system list else English.
	localeMu    sync.Mutex
	systemLangs []string
	// savebk backs up game saves (issue #42); nil until startup sets it
	// up, and in tests that don't need it (every method tolerates nil).
	savebk *savebackup.Service
	// backups tracks the core-run backup/restore jobs, like moves.
	backups coreBackups
	// backupGateForTests overrides backupBeforeDelete in tests (issue #43);
	// nil in production, where the stub (issue #42: the real gate) runs.
	backupGateForTests func(ctx context.Context, game types.Game, trigger string, allowNoSaves bool) (types.SaveGate, error)
	// trayMu guards deferred, the non-urgent background work waiting for
	// the last game session to end (issue #49).
	trayMu sync.Mutex
	// deferred holds background jobs put off while a game runs, in order:
	// auto artwork lookups and the save-list manifest refresh. Drained
	// when the last session ends (drainDeferred).
	deferred []func()
	// net tracks whether the machine looks online (issue #44). Every core
	// outbound request reports its outcome to it; the UI reads it through
	// GetNetState and the "netstate" event. Nil in tests that don't need
	// it (every helper tolerates nil).
	net *netstate.State
	// activityMu guards the persisted activity feed and the first-seen map
	// (issues #145, #151). Tests that don't open them use the zero value:
	// no path means memory only, and every helper tolerates nil maps.
	activityMu     sync.Mutex
	activityPath   string
	activityEvents []types.ActivityEvent
	activityNextID int64
	addedAtPath    string
	addedAt        map[string]int64
	// addedAtSeen marks sources with a seeded first listing (A1): a
	// store's first login must not flood the feed. addedAtFresh is set
	// when library-added.json didn't exist at open: the next scan seeds
	// every id silently.
	addedAtSeen  map[string]bool
	addedAtFresh bool
	// achSeenPath/achSeen is the persisted unlock set apart from the
	// capped feed (A2): game id to achievement id to unlock time.
	achSeenPath string
	achSeen     map[string]map[string]int64
	// chatRecentMu guards the persisted recent conversations (issue #143):
	// one preview row per friend, so the Chats tab lists read conversations
	// after a restart. No path means memory only, like the activity feed.
	// Writes are debounced off the plugin reader (C2): dirty rows flush in
	// the background, on shutdown, and on logout/removal.
	chatRecentMu   sync.Mutex
	chatRecentPath string
	chatRecents    map[chatRecentKey]chatRecent
	// chatRecentSeq is the last Seq recorded per conversation (memory only):
	// a late, older view is dropped instead of overwriting a newer preview.
	chatRecentSeq   map[chatRecentKey]uint64
	chatRecentDirty bool
	chatRecentTimer *time.Timer
	// cloudConflict marks games with an unanswered logged conflict (A7):
	// a prompt re-fires on every launch until it is resolved or pushed.
	cloudConflict map[string]bool
}

// Options carries the folders one App run uses (issue #41). Empty fields
// resolve from the environment once, in startup, via internal/paths; tests
// pass temp dirs directly instead of setting HOME.
type Options struct {
	DataDir    string
	CacheDir   string
	PluginsDir string
	Home       string
}

// NewAppWithOptions creates the App; folders left empty in o take their
// defaults (issue #41).
func NewAppWithOptions(o Options) *App {
	a := &App{data: dataplug.NewRegistry(), host: stderrHost{}}
	a.optHome = o.Home
	a.optDataDir = o.DataDir
	a.optCacheDir = o.CacheDir
	a.optPluginsDir = o.PluginsDir
	a.stores = stores.NewRegistry(a.pluginStores)
	a.net = netstate.New()
	a.net.OnTransition(func(bool) { a.emitNetState() })
	return a
}

// homeDir is the configured Home, defaulting to os.UserHomeDir.
func (a *App) homeDir() string {
	if a == nil {
		return ""
	}
	if a.optHome != "" {
		return a.optHome
	}
	home, _ := os.UserHomeDir()
	return home
}

// resolvedDataDir is the data folder in use: the explicit field, the
// startup-resolved one, or the default for the configured home.
func (a *App) resolvedDataDir() string {
	if a == nil {
		return ""
	}
	if a.dataDir != "" {
		return a.dataDir
	}
	if a.optDataDir != "" {
		return a.optDataDir
	}
	return settings.DataDirFor(a.homeDir())
}

// resolvedCacheDir is the cache folder in use.
func (a *App) resolvedCacheDir() string {
	if a == nil {
		return ""
	}
	if a.cacheDir != "" {
		return a.cacheDir
	}
	if a.optCacheDir != "" {
		return a.optCacheDir
	}
	return paths.CacheDirFor(a.homeDir())
}

// resolvedPluginsDir is the plugins folder in use.
func (a *App) resolvedPluginsDir() string {
	if a == nil {
		return ""
	}
	if a.optPluginsDir != "" {
		return a.optPluginsDir
	}
	return paths.PluginsDirFor(a.resolvedDataDir())
}

// startup is called when the app starts.
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	// A UI client is connected from here until shutdown: probes only run
	// while one is (issue #44).
	if a.net == nil {
		a.net = netstate.New()
		a.net.OnTransition(func(bool) { a.emitNetState() })
	}
	a.net.SetClientConnected(true)
	a.stats.changed = func() { a.host.Emit("playtime") }
	a.stats.info = func(format string, args ...any) { a.host.Infof(format, args...) }
	a.stats.warn = func(format string, args ...any) { a.host.Warnf(format, args...) }
	a.sessions = session.NewTracker(func(e types.SessionEvent) {
		a.host.Emit("session", e)
		a.socialSession(e)
		a.playSession(e)
		if e.State == "stopped" || e.State == "failed" {
			a.schedulePlaytimeRefresh(e.GameID)
			if !a.gameRunning() {
				a.drainDeferred()
			}
			// A queued automatic update waits while its game runs; a session
			// end may be what lets it start (issue #209). A client-watched
			// launch emits "stopped" before the tracker drops it, so a wake
			// once the game is really gone covers that too.
			if a.jobs != nil {
				a.jobs.Wake()
				go func(gameID string) {
					for i := 0; i < 100 && a.isRunning(gameID); i++ {
						time.Sleep(10 * time.Millisecond)
					}
					a.jobs.Wake()
				}(e.GameID)
			}
		}
	})

	// Folders come from internal/paths once (issue #41); explicit Options
	// win over the environment.
	resolved := paths.Resolve()
	if a.optHome != "" {
		resolved.Home = a.optHome
		// Home was forced: re-resolve the env-derived folders against it,
		// unless an explicit option already pins them.
		fresh := paths.ResolveFor(resolved.Home)
		if a.optDataDir == "" {
			resolved.DataDir = fresh.DataDir
		}
		if a.optCacheDir == "" {
			resolved.CacheDir = fresh.CacheDir
		}
	}
	if a.optDataDir != "" {
		resolved.DataDir = a.optDataDir
	}
	if a.optCacheDir != "" {
		resolved.CacheDir = a.optCacheDir
	}
	if a.optPluginsDir != "" {
		resolved.PluginsDir = a.optPluginsDir
	} else {
		resolved.PluginsDir = paths.PluginsDirFor(resolved.DataDir)
	}
	a.optHome = resolved.Home
	a.optDataDir = resolved.DataDir
	a.optCacheDir = resolved.CacheDir
	a.optPluginsDir = resolved.PluginsDir
	dataDir := resolved.DataDir
	a.dataDir = dataDir
	a.compatFacts = openCompatFactsCache(filepath.Join(dataDir, "compat-facts-cache.json"))
	a.cacheDir = resolved.CacheDir
	a.library.snapDir = librarySnapshotDir(dataDir)
	a.sessions.SetLogDir(filepath.Join(dataDir, "logs"))
	var err error
	a.settings, err = settings.OpenWithHome(filepath.Join(dataDir, "settings.json"), resolved.Home)
	if err != nil {
		// Open still returns usable defaults.
		a.host.Errorf("settings: %v", err)
	}

	// A killed core leaves runner install stages behind: drop them at
	// startup, before any install runs (issue #142).
	if resolved.Home != "" {
		if err := runner.CleanStaleRunnerStages(resolved.Home); err != nil {
			a.host.Warnf("runner stages: %v", err)
		}
	}

	if err := a.openCustomization(dataDir); err != nil {
		a.host.Errorf("customization: %v", err)
	}

	if err := a.openQueue(dataDir); err != nil {
		a.host.Errorf("jobs: %v", err)
	}
	a.jobs.SetCleanupAfter(cleanupAfter(a.settings.CancelCleanupDays()))
	w := a.settings.UpdateWindow()
	a.jobs.SetUpdateWindow(w)

	a.ledger, err = ledger.Open(filepath.Join(dataDir, "install-history.json"))
	if err != nil {
		a.host.Errorf("install history: %v", err)
	}
	a.jobs.SetOnInstalled(a.recordInstall)
	a.jobs.SetOnFinished(a.jobFinished)
	a.jobs.SetOnEnded(a.jobEnded)
	a.jobs.SetWaits(a.jobWaits)

	// The session log opens after the data folder move above, so a crash
	// recovery reads the folder in use. Dangling sessions close at their
	// last heartbeat inside Open.
	a.openPlaylog(dataDir)
	// The activity feed and the first-seen map live beside it (issues
	// #145, #151): yesterday's sessions and adds survive a restart.
	a.openActivity(dataDir)
	a.openAddedAt(dataDir)
	a.openAchSeen(dataDir)
	// The recent chat conversations live beside them (issue #143): the
	// Chats tab lists them after a restart, before any message arrives.
	a.openChatRecents(dataDir)

	// Store plugins start on demand: when the library is listed, on login,
	// or when an interrupted install resumes.
	a.plugins = plugins.NewManager(plugins.Options{
		Dir:      resolved.PluginsDir,
		LogDir:   filepath.Join(dataDir, "logs"),
		DataDir:  filepath.Join(dataDir, "plugin-data"),
		Settings: a.settings,
		Home:     resolved.Home,
		OnNotify: a.pluginNotify,
		OnExit: func(id string, err error) {
			a.host.Warnf("plugin %s exited: %v", id, err)
			// The process is gone: its cached login state died with it.
			a.invalidateAuth(id)
			a.jobs.PluginExited(id, err)
			// A dead plugin can't end its clientRun jobs: fail them now
			// and stop the core-run commands (issue #212).
			a.failClientRuns(id)
			if a.social != nil {
				a.social.Exited(id)
			}
		},
		OnReady: a.pluginReady,
	})
	a.familyEmit = func(w types.FamilyWarning) { a.host.Emit("family", w) }
	a.libraryEmit = func(l types.Library) { a.host.Emit("library-partial", l) }
	found, err := a.plugins.Discover()
	if err != nil {
		a.host.Errorf("plugins: %v", err)
	}
	if err == nil {
		// The bundled steam plugin installs itself when missing (issue
		// #54), before anything lists what was found.
		found = a.ensureBundledSteam(found)
		found = a.ensureBundledLinuxCompat(found)
		found = a.ensureBundledRunner(found)
		a.forgetSettingsOfRemoved(found)
	}
	for _, p := range found {
		msg := fmt.Sprintf("plugin %s: %s", p.Manifest.ID, p.Status)
		if p.Problem != "" {
			msg += " (" + p.Problem + ")"
		}
		a.host.Infof("%s", msg)
	}
	// Data plugins feed the fixes/tweaks registry; rebuilt here and on
	// every rescan so installs and removals apply without a restart.
	a.syncDataPlugins(found)
	// The shell reports the desktop languages after initialize (see
	// SetSystemLanguages); until then the setting alone decides the locale
	// plugins start with.
	a.plugins.SetLocale(a.Locale())
	a.migrateRunnerSettings(ctx)
	a.startCloud(ctx, dataDir)
	a.startSavebackups(ctx)
	a.startSocial(ctx)
	a.startChat(ctx)
	a.syncSocial()
	a.syncChatUnread()

	runCtx, stop := context.WithCancel(ctx)
	a.running, a.stop = runCtx, stop
	go a.jobs.Run(runCtx)
	go a.playHeartbeatLoop(runCtx)
	go a.autoUpdateLoop(runCtx)
}

// shutdown stops games Platypus started directly and every store plugin.
// Steam-launched games belong to the Steam client and keep running. Running
// installs stay "running" in jobs.json and resume on the next start. Games
// get their usual grace to save and quit, so this can take a while: the shell
// waits CLOSE_GRACE_MS (apps/desktop/src/core.ts) before it kills the core.
func (a *App) shutdown(ctx context.Context) {
	if a.net != nil {
		a.net.SetClientConnected(false)
	}
	if a.stop != nil {
		a.stop()
	}
	// An automatic-update check started after a library read may still be
	// queueing (issue #209): let it finish before the plugins go away.
	a.autoChecks.Wait()
	// Syncs get a few seconds to finish; a push cut short stays owed and runs
	// at the next start.
	if a.cloud != nil {
		a.cloud.Shutdown(cloudShutdownGrace)
	}
	if a.sessions != nil {
		a.sessions.StopAll()
	}
	// Sessions still open belong to games whose end wasn't recorded yet (or
	// to Steam games that keep running): close them at their last heartbeat so
	// the next start finds nothing dangling. A crash skips this and Open
	// recovers them instead.
	if a.playlog != nil {
		a.playlog.CloseAllAtHeartbeat()
	}
	if a.social != nil {
		a.social.StopAll()
	}
	// The debounced chat previews flush with the other data files.
	a.flushChatRecents()
	// Standalone clients opened from the plugin card are Platypus's own
	// processes, like direct launches: stop them before the plugins (and
	// the runner they need for the wineserver stop) go away.
	a.clientOpens.stopAll(ctx)
	a.waitClientQuits()
	a.stopRefreshes(ctx, func(string) bool { return true })
	if a.plugins != nil {
		a.plugins.Shutdown()
	}
}

// pluginNotify routes plugin notifications: job updates to the queue.
func (a *App) pluginNotify(id, method string, params json.RawMessage) {
	if method == "cloud.progress" && a.cloud != nil {
		a.cloud.Progress(id, params)
		return
	}
	if a.social != nil && strings.HasPrefix(method, "social.") {
		// Game invites need protocol 1.24 and a friend of the plugin's
		// own; an older plugin's invite never reaches the view.
		if method == social.NoteInvite && !a.inviteSpoken(id, params) {
			return
		}
		a.social.Notify(id, method, params)
		return
	}
	if a.chatNotify(id, method, params) {
		return
	}
	if method == "family.warning" {
		a.familyWarning(id, params)
		return
	}
	if method == "client.bridgeCall" || method == "client.bridgeSwap" || method == "client.bridgeStop" {
		// Off the plugin's read loop: the answer writes back to the plugin.
		go a.bridgeRequest(id, method, params)
		return
	}
	if !strings.HasPrefix(method, "job.") {
		return
	}
	var u plugins.JobUpdate
	if err := json.Unmarshal(params, &u); err != nil {
		return
	}
	if method == "job.terms" {
		a.jobTerms(id, u)
		return
	}
	if a.refreshEnded(id, method, u) {
		return
	}
	a.jobs.Notify(id, method, u)
}

// pluginStores are the approved, enabled plugins that provide a library.
func (a *App) pluginStores() []stores.Store {
	if a.plugins == nil {
		return nil
	}
	var out []stores.Store
	for _, p := range a.plugins.Plugins() {
		if p.Status != plugins.StatusReady || !a.plugins.Has(p.Manifest.ID, "library") {
			continue
		}
		out = append(out, a.pluginStore(p))
	}
	return out
}

// pluginStore is the library of one store plugin, with core's moves applied.
func (a *App) pluginStore(p plugins.Plugin) *stores.Plugin {
	id := p.Manifest.ID
	return stores.NewPlugin(a.plugins, p, func() []string {
		return a.plugins.Folders(id, a.settings.GamesFolder())
	}).WithClientPrefix(stores.ClientPrefixDir(id, a.effectivePrefixesFolder())).
		WithRelocations(a.settings.Relocation)
}

// isRunning says whether the game has a session open.
func (a *App) isRunning(gameID string) bool {
	if a.sessionRunning != nil {
		return a.sessionRunning(gameID)
	}
	if a.sessions == nil {
		return false
	}
	return a.sessions.Running(gameID)
}

// GetProtonVersions returns all discovered Proton, GE-Proton, Wine runners on the system.
func (a *App) GetProtonVersions() []types.ProtonVersion {
	infos, err := a.runnerList()
	if err != nil {
		return []types.ProtonVersion{}
	}
	out := make([]types.ProtonVersion, 0, len(infos))
	for _, r := range infos {
		out = append(out, types.ProtonVersion{ID: r.ID, Name: r.Name, Path: r.Path,
			IsSystem: r.System, IsCustom: r.Custom, IsDefault: r.Default, SizeBytes: r.SizeBytes})
	}
	return out
}

// gameSettingsFields are the settings keys types.GameSettings models.
// Anything else in a saved settings map rides along in Game.SettingsExtra.
var gameSettingsFields = types.ModeledSettingKeys()

// customGames returns the games the user added by hand, saved in settings.json.
func (a *App) customGames() []types.Game {
	out := []types.Game{}
	savedAll := map[string]map[string]any{}
	if a.settings != nil {
		savedAll = a.settings.GameSettings()
	}
	for _, g := range a.settings.CustomGames() {
		g := types.Game{
			ID:          g.ID,
			Source:      types.SourceCustom,
			Store:       types.StoreCustom,
			StoreAppID:  types.SourceCustom,
			Title:       g.Title,
			ReleaseYear: g.ReleaseYear,
			AddedAt:     g.AddedAt,
			InstallDir:  filepath.Dir(g.Executable),
			Executable:  g.Executable,
			IsInstalled: true,
			Settings:    types.GameSettings{UseGameMode: true},
		}
		a.applySavedGameSettings(&g, savedAll)
		g.Native = a.customNative(g.Executable, g.Settings.RunMode)
		out = append(out, g)
	}
	return out
}

// applySavedGameSettings overlays persisted settings without changing fields
// supplied by the store. Unknown keys stay available to runner plugins.
func (a *App) applySavedGameSettings(g *types.Game, savedAll map[string]map[string]any) {
	if saved, ok := savedAll[g.ID]; ok {
		// json.Unmarshal merges maps into an existing struct. These maps are
		// user-owned snapshots, so replace them when the saved record has them.
		if _, ok := saved["env_vars"]; ok {
			g.Settings.EnvVars = nil
		}
		if data, err := json.Marshal(saved); err == nil {
			_ = json.Unmarshal(data, &g.Settings)
		}
		g.SettingsExtra = nil
		for k, v := range saved {
			if _, known := gameSettingsFields[k]; !known {
				if g.SettingsExtra == nil {
					g.SettingsExtra = map[string]any{}
				}
				g.SettingsExtra[k] = v
			}
		}
	}
}

func (a *App) applySavedSettings(g *types.Game) {
	if a.settings != nil {
		a.applySavedGameSettings(g, a.settings.GameSettings())
	}
}

// customNative resolves whether a sideloaded executable runs natively
// (issue #47): content detection, with the per-game run_mode override
// ("native"/"wine") winning over it. An unreadable file defaults to Wine,
// preserving the old behaviour until the launch surfaces the error.
func (a *App) customNative(executable, runMode string) bool {
	detected := false
	if executable != "" {
		if d, err := a.detectExecutable(executable); err == nil {
			detected = d.Native
		}
	}
	return resolveCustomNative(detected, runMode)
}

func resolveCustomNative(detected bool, runMode string) bool {
	switch strings.ToLower(strings.TrimSpace(runMode)) {
	case "native":
		return true
	case "wine":
		return false
	default:
		return detected
	}
}

// AddCustomGame saves a game the user added by hand: title plus the path of
// its executable. It shows up in the library from then on. When the "Find
// artwork online" switch is on, the cover and banner lookup starts in the
// background (issue #36) and never blocks the add.
func (a *App) AddCustomGame(title, executable string) (types.Game, error) {
	g, err := a.settings.AddCustomGame(title, executable)
	if err != nil {
		return types.Game{}, err
	}
	a.maybeAutoArtwork(g.ID, g.Title)
	// The add lands on the feed at once (issue #145): an explicit add is
	// always a genuine new row, even on a first run (noteLibraryGames would
	// seed it silently as backfill).
	out := types.Game{
		ID:          g.ID,
		Source:      types.SourceCustom,
		Store:       types.StoreCustom,
		StoreAppID:  types.SourceCustom,
		Title:       g.Title,
		ReleaseYear: g.ReleaseYear,
		AddedAt:     g.AddedAt,
		InstallDir:  filepath.Dir(g.Executable),
		Executable:  g.Executable,
		IsInstalled: true,
		Settings:    types.GameSettings{UseGameMode: true},
		Native:      a.customNative(g.Executable, ""),
	}
	if out.AddedAt == 0 {
		out.AddedAt = time.Now().UnixMilli()
	}
	a.noteExplicitAdd(out)
	out.AddedAt = a.addedAt[out.ID]
	return out, nil
}

// DetectGameExecutable reports how a sideloaded executable would run by
// default (issue #47): content detection, before the per-game override. The
// UI shows it as the default of the "Run with" choice.
func (a *App) DetectGameExecutable(path string) (types.DetectResult, error) {
	d, err := a.detectExecutable(path)
	if err != nil {
		return types.DetectResult{}, apperr.Wrap("sideload.executable.unreadable",
			fmt.Errorf("executable: %w", err), map[string]string{"executable": path})
	}
	return types.DetectResult{Native: d.Native, Kind: string(d.Kind)}, nil
}

// UpdateCustomGameExecutable points a sideloaded game at a new executable
// and returns it as the library shows it (re-detected, issue #47).
func (a *App) UpdateCustomGameExecutable(id, executable string) (types.Game, error) {
	g, err := a.settings.UpdateCustomGameExecutable(id, executable)
	if err != nil {
		return types.Game{}, err
	}
	for _, full := range a.customGames() {
		if full.ID == id {
			return full, nil
		}
	}
	return types.Game{
		ID: g.ID, Source: types.SourceCustom, Store: types.StoreCustom, StoreAppID: types.SourceCustom,
		Title: g.Title, ReleaseYear: g.ReleaseYear, AddedAt: g.AddedAt, InstallDir: filepath.Dir(g.Executable),
		Executable: g.Executable, IsInstalled: true,
		Settings: types.GameSettings{UseGameMode: true}, Native: a.customNative(g.Executable, ""),
	}, nil
}

// IsGameExecutable says whether the sideloaded game's file has the execute
// bit. The UI offers "Make it executable" when it doesn't.
func (a *App) IsGameExecutable(gameID string) (bool, error) {
	game, err := a.customGameByID(gameID)
	if err != nil {
		return false, err
	}
	st, err := os.Stat(game.Executable)
	if err != nil {
		return false, apperr.Wrap("sideload.executable.unreadable",
			fmt.Errorf("executable: %w", err), map[string]string{"executable": game.Executable})
	}
	return st.Mode().Perm()&0o111 != 0, nil
}

// MakeGameExecutable sets the execute bit on the sideloaded game's own file
// (chmod u+x on that one file, issue #47). The UI asks for confirmation
// first; without the bit a native launch fails with a clear error.
func (a *App) MakeGameExecutable(gameID string) (types.Game, error) {
	game, err := a.customGameByID(gameID)
	if err != nil {
		return types.Game{}, err
	}
	st, err := os.Stat(game.Executable)
	if err == nil && st.Mode().Perm()&0o100 == 0 {
		err = os.Chmod(game.Executable, st.Mode().Perm()|0o100)
	}
	if err != nil {
		return types.Game{}, apperr.Wrap("sideload.executable.unreadable",
			fmt.Errorf("executable: %w", err), map[string]string{"executable": game.Executable})
	}
	for _, full := range a.customGames() {
		if full.ID == gameID {
			return full, nil
		}
	}
	return game, nil
}

// SetCustomGameYear saves a sideloaded game's release year (0 clears it)
// and returns the game as the library shows it.
func (a *App) SetCustomGameYear(id string, year int) (types.Game, error) {
	if err := a.settings.SetCustomGameYear(id, year); err != nil {
		return types.Game{}, err
	}
	for _, g := range a.customGames() {
		if g.ID == id {
			return g, nil
		}
	}
	return types.Game{}, apperr.New("game.notFound", fmt.Sprintf("unknown game %q", id), map[string]string{"id": id})
}

// RemoveCustomGame forgets a hand-added game; its files stay on disk.
func (a *App) RemoveCustomGame(id string) error {
	return a.settings.RemoveCustomGame(id)
}

// assembleLibrary merges what the finished sources returned with the sideloaded
// games and puts the per-game facts on them. A source that failed (logged
// out, crashed, offline) adds a warning instead of failing the scan — Steam
// included, like every other source (issue #54 groundwork): a Steam failure
// is a normal warning, with the snapshot rule. When the failed source's last
// good listing (or snapshot) stands in, the warning is marked stale.
func (a *App) assembleLibrary(all []stores.Store, results [][]types.Game, errs []error, done []bool) (types.Library, error) {
	lib := types.Library{Games: []types.Game{}, Warnings: []types.SourceWarning{}}
	for i, s := range all {
		if !done[i] {
			continue
		}
		if errs[i] != nil {
			w := sourceWarning(s.ID(), errs[i])
			if len(results[i]) > 0 {
				lib.Games = append(lib.Games, results[i]...)
				w.Stale = true
			}
			lib.Warnings = append(lib.Warnings, w)
			continue
		}
		results[i] = append([]types.Game(nil), results[i]...)
		for j := range results[i] {
			g := results[i][j]
			if g.Settings.EnvVars != nil {
				env := make(map[string]string, len(g.Settings.EnvVars))
				for k, v := range g.Settings.EnvVars {
					env[k] = v
				}
				g.Settings.EnvVars = env
			}
			if g.SettingsExtra != nil {
				extra := make(map[string]any, len(g.SettingsExtra))
				for k, v := range g.SettingsExtra {
					extra[k] = cloneSettingValue(v)
				}
				g.SettingsExtra = extra
			}
			if g.FixInfo != nil {
				fix := *g.FixInfo
				if fix.DLLOverrides != nil {
					overrides := make(map[string]string, len(fix.DLLOverrides))
					for k, v := range fix.DLLOverrides {
						overrides[k] = v
					}
					fix.DLLOverrides = overrides
				}
				g.FixInfo = &fix
			}
			results[i][j] = g
			a.applySavedSettings(&results[i][j])
		}
		lib.Games = append(lib.Games, results[i]...)
		a.startPlaytimeOnce(s.ID())
	}
	lib.Games = append(lib.Games, a.customGames()...)
	for _, g := range a.storeMissingGames(all) {
		lib.Games = append(lib.Games, g)
		seen := false
		for _, w := range lib.Warnings {
			if w.Source == g.Source {
				seen = true
				break
			}
		}
		if !seen {
			lib.Warnings = append(lib.Warnings, types.SourceWarning{
				Source: g.Source, Stale: true,
				Message: fmt.Sprintf("%s is not installed; showing its installed games from the last listing", g.Source),
			})
		}
	}
	lib.Warnings = a.refreshWarnings(all, lib.Warnings)
	a.noteLibraryGames(lib.Games)
	a.applyPlaytime(lib.Games)
	a.applyPins(&lib)
	a.applyCustomization(lib.Games)
	a.applyGameStatus(lib.Games)
	a.applyFixes(lib.Games)
	a.applyAttentionSignals(lib.Games)
	return lib, nil
}

func cloneSettingValue(v any) any {
	switch value := v.(type) {
	case map[string]any:
		cloned := make(map[string]any, len(value))
		for k, nested := range value {
			cloned[k] = cloneSettingValue(nested)
		}
		return cloned
	case []any:
		cloned := make([]any, len(value))
		for i, nested := range value {
			cloned[i] = cloneSettingValue(nested)
		}
		return cloned
	default:
		return v
	}
}

// applyFixes puts each game's curated fix or cached provider badges on it (the library
// cards and filters read it). Ratings come from the cache: a game with none yet
// gets one on a later scan, when its fetch has finished.
func (a *App) applyFixes(games []types.Game) {
	a.requestCompatFacts(games, func(game types.Game) *types.GameDetails {
		hints, _ := a.cachedPluginHints(game)
		return hints
	})
	for i := range games {
		hints, _ := a.cachedPluginHints(games[i]) // never a plugin call per game here
		appID, _ := a.ratingAppID(games[i], hints)
		if fact, ok := a.cachedProviderFact(games[i].ID, appID); ok {
			games[i].CompatBadges = factBadges(fact)
		} else {
			games[i].CompatBadges = []types.CompatBadge{}
		}
		games[i].FixInfo = a.gameFix(games[i])
	}
}

// applyAttentionSignals flags the library-wide needs-attention signals the
// frontend can't derive (issue #144): save conflicts known this session and
// damaged Wine prefixes. Old snapshots load with both unset (omitempty).
func (a *App) applyAttentionSignals(games []types.Game) {
	for i := range games {
		games[i].HasSaveConflict = a.hasSaveConflict(games[i])
		games[i].PrefixDamaged = a.prefixDamaged(games[i])
	}
}

// hasSaveConflict reports whether the cloud layer's last status for the game
// is an unresolved conflict. The orchestrator only remembers statuses from
// its own checks and syncs, so a conflict here is always this session's.
func (a *App) hasSaveConflict(game types.Game) bool {
	if a.cloud == nil {
		return false
	}
	st := a.cloud.Last(game.ID)
	return st != nil && st.State == types.CloudStateConflict
}

// prefixDamaged reports whether the game's Wine prefix looks broken: an
// existing prefix without a Windows side (a failed creation leaves it so), a
// path blocked by a file, or a missing prefix for a game with local play
// history (its launch created one). Only local evidence counts: the store's
// numbers also cover machines that never launched here. Native games, store
// client launches and games without local history are never damaged: they
// have no prefix to break. A prefix Platypus just recreated (ResetPrefix's
// marker, newer than the last local session) is fresh, not damaged.
func (a *App) prefixDamaged(game types.Game) bool {
	if !game.IsInstalled || game.Native || game.ClientLaunch {
		return false
	}
	if game.Settings.RunMode == "native" {
		return false
	}
	var lastPlay int64
	if a.playlog != nil {
		lastPlay = a.playlog.LastPlayed(game.ID)
	}
	local := lastPlay > 0 || (game.PlaytimeLocalMin != nil && *game.PlaytimeLocalMin > 0)
	prefix := runner.PrefixPath(game, a.homeDir(), a.effectivePrefixesFolder())
	if _, err := os.Stat(prefix); err != nil {
		// A missing folder is not damage on its own: the launch creates it.
		// It is damage when the game has local history (its launch created one).
		return os.IsNotExist(err) && local
	}
	if runner.PrefixDamaged(prefix) {
		if mtime, ok := freshMarkerTime(prefix); ok && !mtime.Before(time.Unix(lastPlay, 0)) {
			return false
		}
		return true
	}
	return false
}

// freshMarkerTime is when the prefix was recreated by ResetPrefix, ok=false
// when it wasn't (no marker file).
func freshMarkerTime(prefix string) (time.Time, bool) {
	st, err := os.Stat(filepath.Join(prefix, runner.FreshMarker))
	if err != nil {
		return time.Time{}, false
	}
	return st.ModTime(), true
}

// sourceWarning describes a source that failed to list. The plugin's message
// is shown as is; its error code only tells a login problem (-32001) from a
// temporary "unavailable right now" (-32002). What the core itself refused
// (a plugin to approve again) is translatable.
func sourceWarning(source string, err error) types.SourceWarning {
	w := types.SourceWarning{
		Source: source, Message: err.Error(),
		NeedsAuth:   plugins.IsAuthRequired(err),
		Unavailable: plugins.IsUnavailable(err),
	}
	if apperr.CodeOf(err) != "" {
		w.Notice = &types.Notice{Message: err.Error(), Code: apperr.CodeOf(err), Params: apperr.ParamsOf(err)}
	}
	return w
}

// GetGameDetails returns summary, screenshots and achievements for the game
// page. Sideloaded games have no store source: theirs come from the linked
// online info source (issue #38), cached on disk.
func (a *App) GetGameDetails(game types.Game) (*types.GameDetails, error) {
	if game.Source == types.SourceCustom || (game.Source == "" && game.Store == types.StoreCustom) || a.isCustomGameID(game.ID) {
		return a.sideloadedDetails(game)
	}
	s, ok := a.stores.Get(sourceOf(game))
	if !ok {
		return &types.GameDetails{}, nil
	}
	ctx, cancel := context.WithTimeout(a.ctx, launchTimeout)
	defer cancel()
	return s.Details(ctx, game)
}

// sourceOf tolerates games from before Game.Source existed.
func sourceOf(game types.Game) string {
	if game.Source == "" && game.Store == types.StoreSteam {
		return types.SourceSteam
	}
	return game.Source
}

// syncDataPlugins rebuilds the fixes/tweaks registry from the discovered
// data plugins plus the built-in data, and invalidates the cached tweaks
// (CORE-5). Call after every Discover.
func (a *App) syncDataPlugins(found []plugins.Plugin) {
	a.data.Reset()
	for _, p := range found {
		// Only approved data applies: a zip-installed plugin waits for
		// approval first, so its fixes, tweaks and theme stay inert
		// (issue #147).
		if p.Data != nil && p.Status == plugins.StatusReady {
			a.data.Add(p.Data)
		}
	}
	// The built-in fixes and tweaks are data plugin files too, applied
	// through the same registry.
	a.data.Add(dataplug.Builtin())
	a.tweaksMu.Lock()
	a.tweaksCached = false
	a.tweaksMu.Unlock()
}

// GetTweaks returns hardware-based tweaks offered for every game, from the
// built-in data plugin and any user-installed ones.
func (a *App) GetTweaks() []types.Tweak {
	a.tweaksMu.Lock()
	defer a.tweaksMu.Unlock()
	if !a.tweaksCached {
		a.tweaks = a.data.Tweaks(dataplug.DetectSystem())
		a.tweaksCached = true
	}
	return a.tweaks
}

// ListSessions returns the currently tracked game sessions (starting or
// running) so windows opened after a launch can hydrate without waiting for
// the next session event (CORE-1). It never returns nil.
func (a *App) ListSessions() []types.SessionEvent {
	if a.sessions == nil {
		return []types.SessionEvent{}
	}
	return a.sessions.Snapshot()
}

// prepared is a launch ready to run.
type prepared struct {
	args   []string
	env    map[string]string
	dir    string
	client *stores.ClientLaunch // set when a store client starts the game
	redact []string             // argument prefixes hidden in previews and logs
	runner plugins.RunnerInfo   // the runner the plugin picked, when the game uses one
	stop   func(force bool)
	// extra counts trailing join arguments (LaunchWithArgs): shown leaves
	// them out, so join fragments never reach session logs.
	extra int
}

// prepareLaunch asks the game's store how to launch it and builds the command.
// preview must not cost the store anything (no launch tokens).
func (a *App) prepareLaunch(game types.Game, preview bool) (*prepared, error) {
	return a.prepareLaunchArgs(game, preview, nil)
}

// prepareLaunchArgs builds the command with extra arguments appended to the
// launch spec: a join fragment. Direct launches run them as argv;
// store-client launches pass them after the app id, which the client
// forwards to the game like its own run URL does.
func (a *App) prepareLaunchArgs(game types.Game, preview bool, extra []string) (*prepared, error) {
	a.applySavedSettings(&game)
	var launch *stores.Launch
	if s, ok := a.stores.Get(sourceOf(game)); ok {
		game.LaunchPick = a.launchPick(game)
		ctx, cancel := context.WithTimeout(a.ctx, launchTimeout)
		defer cancel()
		l, err := s.Launch(ctx, game, preview)
		if err != nil {
			return nil, err
		}
		launch = l
	} else if game.Source != "" && game.Source != types.SourceCustom {
		// A store-missing game falls through to its executable on disk, like
		// a sideloaded game — but only when no plugin with that id is
		// installed at all (issue #161). A disabled or unapproved store
		// keeps the not-approved refusal.
		if !game.StoreMissing || a.pluginInstalled(game.Source) {
			return nil, apperr.New("plugin.notApproved", fmt.Sprintf("%s comes from %s, which isn't approved and enabled", game.Title, game.Source), map[string]string{"title": game.Title, "source": game.Source})
		}
	}
	// A store-missing game (issue #161) falls through to its executable on
	// disk, like a sideloaded game: no store, no launch spec.

	switch {
	case launch != nil && launch.Client != nil && launch.Client.Wine != nil:
		return a.prepareWineClient(game, launch.Client, preview, extra)
	case launch != nil && launch.Client != nil:
		// The store client starts the game, so the command runs as it is: a
		// runner wrapper would wrap the client, not the game.
		return &prepared{args: append(slices.Clone(launch.Client.Command), extra...), env: map[string]string{}, client: launch.Client, extra: len(extra)}, nil
	case launch != nil && launch.Direct != nil:
		d := launch.Direct
		dir := d.Dir
		if game.Settings.WorkingDir != "" {
			dir = game.Settings.WorkingDir
		}
		p, err := a.wrapLaunch(game, append(append([]string{d.Exe}, d.Args...), extra...), d.Env, dir, d.NeedsWine, preview, d.Redact)
		if err != nil {
			return nil, err
		}
		p.extra = len(extra)
		return p, nil
	}

	if a.isCustomLaunch(game) {
		return a.prepareSideload(game, preview, extra)
	}
	dir := game.Settings.WorkingDir
	if dir == "" && game.Executable != "" {
		dir = filepath.Dir(game.Executable)
	}
	p, err := a.wrapLaunch(game, append([]string{game.Executable}, extra...), nil, dir, !game.Native, preview, nil)
	if err != nil {
		return nil, err
	}
	p.extra = len(extra)
	return p, nil
}

// prepareWineClient runs the store client itself under the runner in its own
// Platypus-managed prefix (protocol 1.20): the client starts the game, and
// the session follows the game through find. The client's prefix is pinned
// (the game's own WinePrefix would point at the game's prefix), so the
// runner creates and uses the client's folder instead. The client runs with
// the default runner and none of the game's settings: wrappers, env and
// runtime bindings are per-game choices, and the client belongs to no game.
// A launch without a runner plugin fails: a wine command needs Wine.
func (a *App) prepareWineClient(game types.Game, cl *stores.ClientLaunch, preview bool, extra []string) (*prepared, error) {
	clientDir := stores.ClientPrefixDir(game.Source, a.effectivePrefixesFolder())
	present, err := a.runnerPlugin()
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, apperr.New("game.noRunner",
			fmt.Sprintf("%s needs the runner plugin to run its client", game.Title),
			map[string]string{"title": game.Title})
	}
	// First-run prefix creation serializes on the client's id (see S4): two
	// concurrent launches can't both initialize the folder.
	unlock := a.lockGame(stores.ClientGameID(game.Source))
	defer unlock()
	if !preview {
		if err := os.MkdirAll(clientDir, 0o755); err != nil {
			return nil, runner.PrefixCreateFailed(err)
		}
	}
	w := cl.Wine
	clientGame := game
	clientGame.ID = stores.ClientGameID(game.Source)
	clientGame.Settings = types.GameSettings{WinePrefix: clientDir}
	clientGame.SettingsExtra = nil
	// The client's own arguments (with -applaunch) take the join fragment
	// the same way a native client launch does.
	p, err := a.wrapClient(clientGame, append(append([]string{w.Exe}, w.Args...), extra...), w.Env, filepath.Dir(w.Exe), w.Isolation, preview, w.Redact)
	if err != nil {
		return nil, err
	}
	p.client = cl
	p.extra = len(extra)
	return p, nil
}

func (a *App) prepareSideload(game types.Game, preview bool, extra []string) (*prepared, error) {
	// The library sets Native, but previews from the settings draft (or any
	// hand-built game) may carry a stale flag with a fresh run_mode: resolve
	// again so the preview is honest.
	game.Native = a.customNative(game.Executable, game.Settings.RunMode)
	return a.prepareCustomLaunch(game, preview, extra)
}

// isCustomLaunch says whether the game launches as a sideloaded executable
// (no store launch spec): source custom, or a custom id the caller passed by
// hand.
func (a *App) isCustomLaunch(game types.Game) bool {
	if game.Source == "" || game.Source == types.SourceCustom {
		return true
	}
	return a.isCustomGameID(game.ID)
}

// prepareCustomLaunch builds the launch for a sideloaded game (issue #47):
// native games run directly with no runner and no Wine prefix (GameMode,
// MangoHud and Gamescope still wrap them), Windows games go through the
// runner as before. The working directory defaults to the binary's folder.
// A script without the execute bit runs through the host's interpreter
// (issue #81: the POSIX shell on Unix, cmd.exe or PowerShell on Windows); any
// other native binary without it fails with a clear error instead of a raw
// exec failure (the UI offers to set the bit first).
func (a *App) prepareCustomLaunch(game types.Game, preview bool, extra []string) (*prepared, error) {
	if !game.Native {
		dir := game.Settings.WorkingDir
		if dir == "" && game.Executable != "" {
			dir = filepath.Dir(game.Executable)
		}
		p, err := a.wrapLaunch(game, append([]string{game.Executable}, extra...), nil, dir, true, preview, nil)
		if err != nil {
			return nil, err
		}
		p.extra = len(extra)
		return p, nil
	}
	st, err := os.Stat(game.Executable)
	if err != nil {
		return nil, apperr.Wrap("sideload.executable.unreadable",
			fmt.Errorf("executable: %w", err), map[string]string{"executable": game.Executable})
	}
	executable := st.Mode().Perm()&0o111 != 0
	command := game.Executable
	args := []string{}
	if !executable {
		target, isScript, err := runner.ScriptCommand(game.Executable)
		if err != nil {
			return nil, apperr.New("sideload.scriptUnsupported", err.Error(),
				map[string]string{"executable": game.Executable})
		}
		if !isScript {
			return nil, apperr.New("sideload.notExecutable",
				fmt.Sprintf("%s is not executable; make it executable or it can't start", game.Executable),
				map[string]string{"executable": game.Executable})
		}
		command = target.Exe
		args = append(args, target.Args...)
	}
	dir := game.Settings.WorkingDir
	if dir == "" && game.Executable != "" {
		dir = filepath.Dir(game.Executable)
	}
	p, err := a.wrapLaunch(game, append(append([]string{command}, args...), extra...), nil, dir, false, preview, nil)
	if err != nil {
		return nil, err
	}
	p.extra = len(extra)
	return p, nil
}

// shown is the command line with env, redacted for previews and logs. Join
// arguments are left out: they are another user's data (server addresses,
// lobby ids) and never reach a log.
func (p *prepared) shown() string {
	keys := make([]string, 0, len(p.env))
	for k := range p.env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys)+len(p.args))
	for _, k := range keys {
		parts = append(parts, k+"="+p.env[k])
	}
	args := p.args
	if p.extra > 0 && p.extra <= len(args) {
		args = args[:len(args)-p.extra]
	}
	return strings.Join(append(parts, stores.RedactArgs(args, p.redact)...), " ")
}

// stopHook asks the game's wineserver to terminate when the game is stopped;
// wineserver daemonizes, so it outlives the launch's process group. Native
// games have none.
func (p *prepared) stopHook() func(force bool) {
	if p.stop == nil {
		return func(bool) {}
	}
	return p.stop
}

// PreviewLaunchCommand returns the exact command line that will be used.
func (a *App) PreviewLaunchCommand(game types.Game) (string, error) {
	p, err := a.prepareLaunch(game, true)
	if err != nil {
		return "", err
	}
	return p.shown(), nil
}

// LaunchGame starts the game. Progress (running, stopped, failed) arrives on
// the "session" event; the returned string is only a status line. For a game
// with cloud saves it first syncs them: when the user has to decide (a
// conflict, an unreachable store, the store's client running) nothing is
// launched, the "cloud" event carries the prompt, and the answer is another
// launch (LaunchGameAnyway, LaunchGameViaClient) or a resolve and a retry.
func (a *App) LaunchGame(game types.Game) (types.Notice, error) {
	return a.launchGame(game, false)
}

// LaunchWithArgs starts a game with a game invite's join fragment appended
// to its launch spec: kind "connect" (a +connect/+invite command line) or
// kind "lobby" (a Steam lobby id). The fragment is parsed and checked
// against the strict join allowlist here, before anything runs: the remote
// friend controls launch argv, so nothing pre-split ever reaches an exec.
// Direct launches run the args as argv; store-client launches pass them
// after the app id, which is what the client's own run URL does.
func (a *App) LaunchWithArgs(game types.Game, kind, connect, lobbyID string) (types.Notice, error) {
	game.Join = &types.LaunchJoin{Kind: kind, Connect: connect, LobbyID: lobbyID}
	return a.launchGame(game, false)
}

// joinArgs is the argv a launch's join adds to its launch spec, nil for a
// plain launch.
func joinArgs(game types.Game) ([]string, error) {
	if game.Join == nil {
		return nil, nil
	}
	args, ok := social.ParseJoinArgs(game.Join.Kind, game.Join.Connect, game.Join.LobbyID)
	if !ok {
		return nil, apperr.New("game.badJoinArg",
			fmt.Sprintf("the invite for %s doesn't name a usable join", game.Title),
			map[string]string{"title": game.Title})
	}
	return args, nil
}

// launchGame starts a game, with its join's arguments appended to its launch
// spec. anyway is the user's "launch anyway" for this one launch: it skips the
// cloud step and nothing after it.
func (a *App) launchGame(game types.Game, anyway bool) (types.Notice, error) {
	extra, err := joinArgs(game)
	if err != nil {
		return types.Notice{}, err
	}
	if _, ok := a.plugins.Plugin(game.Source); ok {
		a.stats.noteSource(game.ID, game.Source)
	}
	unlock := a.lockGame(game.ID)
	defer unlock()
	if a.isRunning(game.ID) {
		return types.Notice{}, apperr.New("game.running", fmt.Sprintf("%s is already running", game.Title), map[string]string{"title": game.Title})
	}
	if err := a.heldByJob(game); err != nil {
		return types.Notice{}, err
	}
	p, err := a.prepareLaunchArgs(game, false, extra)
	if err != nil {
		return types.Notice{}, err
	}
	if p.client != nil && p.client.Wine != nil {
		// The client starts the game: refuse while its setup holds it, even
		// when the library didn't flag this game as client-launched (S4).
		if _, ok := a.jobs.Holding(stores.ClientGameID(game.Source), jobs.KindClientSetup); ok {
			return types.Notice{}, apperr.New("game.launchBusy",
				fmt.Sprintf("%s is being set up; launch it once that finishes", game.Title),
				map[string]string{"title": game.Title, "what": "set up"})
		}
		if err := a.launchHeldByClient(game); err != nil {
			return types.Notice{}, err
		}
	}
	filtered := make([]string, 0, len(p.args))
	for _, arg := range p.args {
		if strings.TrimSpace(arg) != "" {
			filtered = append(filtered, arg)
		}
	}
	if len(filtered) == 0 {
		return types.Notice{}, apperr.New("game.noLaunchTarget", fmt.Sprintf("game %q has no launch target", game.Title), map[string]string{"title": game.Title})
	}

	a.noteSocialGame(game)
	cmd := exec.Command(filtered[0], filtered[1:]...)
	cmd.Env = os.Environ()
	for k, v := range p.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Dir = p.dir

	if cl := p.client; cl != nil {
		var extra []session.StartOption
		if cl.Wine == nil {
			// A native store client owns its processes; Platypus only
			// follows the game. A wine client runs in a Platypus-managed
			// prefix, but stopping the game must still never kill the
			// client (or other games in the prefix): only the found game
			// pid and its descendants are signaled (B2).
			extra = append(extra, session.WithStopHook(p.stopHook()))
		}
		return a.startClient(game, cmd, cl, extra...)
	}
	opts := []session.StartOption{session.WithStopHook(p.stopHook())}
	push, note, blocked := a.cloudBeforeLaunch(game, anyway)
	if blocked {
		return note, nil
	}
	opts = append(opts, push.options()...)
	// The session hooks run in order: the cloud push first, the save backup
	// second (issue #42; the backup waits, bounded, while a cloud job runs).
	opts = append(opts, a.afterSessionHook(game))
	pid, err := a.sessions.StartDirect(game.ID, cmd, p.shown(), p.redact, opts...)
	if err != nil {
		if errors.Is(err, session.ErrAlreadyRunning) {
			// Never abandon here: the record Launching wrote may belong to the game that runs.
			return types.Notice{}, apperr.New("game.running", fmt.Sprintf("%s is already running", game.Title), map[string]string{"title": game.Title})
		}
		push.abandon()
		return types.Notice{}, err
	}
	return types.NewNotice("launch.started", fmt.Sprintf("Started %s (PID %d)", game.Title, pid),
		map[string]string{"title": game.Title, "pid": strconv.Itoa(pid)}).With(note), nil
}

// startClient runs the command that asks the store's client to start the game
// and follows the game itself. With the client running, the command forwards
// the request and exits; if not, it becomes the client and keeps running.
// Either way, follow the game itself (Steam: its reaper process), not this PID.
// The after-session backup hook runs when the client-tracked session ends,
// like for direct launches. A wine-client launch's client command is logged
// to the game's session log (protocol 1.20, S6), like a direct launch.
func (a *App) startClient(game types.Game, cmd *exec.Cmd, cl *stores.ClientLaunch, extra ...session.StartOption) (types.Notice, error) {
	var sessLog io.WriteCloser
	if cl.Wine != nil {
		if lw, err := a.sessions.OpenSessionLog(game.ID, redactedCommand(cmd, cl.Wine.Redact), cl.Wine.Redact); err == nil {
			sessLog = lw
			cmd.Stdout, cmd.Stderr = lw, lw
			extra = append(extra, session.WithSessionLog(lw))
		}
	}
	var iso *stores.Isolation
	if cl.Wine != nil {
		iso = cl.Wine.Isolation
	}
	freeClient := func() {}
	// failed undoes what a start that didn't happen left behind.
	failed := func(err error) (types.Notice, error) {
		if sessLog != nil {
			_ = sessLog.Close()
		}
		freeClient()
		return types.Notice{}, err
	}
	find := cl.Find
	if find == nil && cl.ClientStatus == nil {
		return failed(fmt.Errorf("%s client: the launch can't be followed (no find and no client status)", strings.ToLower(cl.Client)))
	}
	if cl.Wine != nil {
		// Noted before the client can exit, so its exit always clears it.
		freeClient = a.noteWineClient(game.Source)
		// Again now that the launch is noted: a library refresh starts by itself.
		if err := a.launchHeldByClient(game); err != nil {
			return failed(err)
		}
	}
	// An isolated run reports its game from when it started: its namespace
	// can take seconds to come up.
	asked := time.Now()
	started, run, err := a.startClientCommand(cmd, iso, game.Source, cl.Client, "")
	if err != nil {
		return failed(clientFailed(strings.ToLower(cl.Client)+" client", cl.Client, err))
	}
	opts := append([]session.StartOption{a.afterSessionHook(game)}, extra...)
	if cl.Wine != nil {
		opts = append(opts, session.WithOnEnd(func(ran bool) {
			if ran {
				freeClient()
				return
			}
			go func() { // the client is still there, or takes seconds to stop
				<-started.exited
				freeClient()
			}()
		}))
	}
	status := cl.ClientStatus
	giveUp := func() {}
	if find == nil {
		// An isolated client run reports its game over its bridge (protocol
		// 1.26): the game runs while the run lasts and the plugin says
		// "running". Stopping it closes the game alone where the core can
		// tell it from the client (clientGameStop), else it ends the run (its
		// namespace takes the game down). The run is the client: its exit
		// clears the note.
		giveUp = run.giveUp
		run.launches(game.ID)
		status = func(time.Time) (*types.ClientStatus, error) { return cl.ClientStatus(asked) }
		find = clientRunFind(run, status)
		opts = append(opts, session.WithClientRun(started.exited, started.stop, giveUp))
		if stop := a.clientGameStop(game, cl, cmd, run); stop != nil {
			opts = append(opts, stop)
		}
		go func() {
			<-started.exited
			freeClient()
		}()
	}
	// The status is always polled: it is what keeps a client that updates or
	// compiles shaders from being called a failed launch. "Store client
	// notices" off only hides it from the user (issue #149).
	if status != nil {
		opts = append(opts, session.WithClientStatus(status), session.WithClientNotices(a.settings == nil || a.settings.ClientNotices()))
	}
	if !a.sessions.WatchClient(game.ID, cl.Client, find, cl.StartTimeout, opts...) {
		go giveUp()
		return failed(apperr.New("game.running", fmt.Sprintf("%s is already running", game.Title), map[string]string{"title": game.Title}))
	}
	return types.NewNotice("launch.asked", "Asked "+cl.Client+" to start "+game.Title,
		map[string]string{"client": cl.Client, "title": game.Title}), nil
}

// clientRunFind follows a game an isolated client run reports over its
// bridge: it is the run's pid (what a stop looks for the game under, or
// ends with the game in it) while the run lasts and the plugin's game.clientStatus says
// "running", else 0. A status the plugin can't answer keeps the last one,
// and so does a run whose plugin exited: the next one knows nothing of it.
func clientRunFind(run *bridgeRun, status func(time.Time) (*types.ClientStatus, error)) func() int {
	return func() int {
		select {
		case <-run.proc.exited:
			return 0
		default:
		}
		if !run.orphaned.Load() {
			if st, err := status(time.Time{}); err == nil {
				run.playing.Store(st != nil && st.State == "running")
			}
		}
		if !run.playing.Load() {
			return 0
		}
		return run.proc.cmd.Process.Pid
	}
}

// redactedCommand renders cmd for the session log with secret values hidden,
// like the launch preview (stores.RedactArgs).
func redactedCommand(cmd *exec.Cmd, redact []string) string {
	return strings.Join(stores.RedactArgs(cmd.Args, redact), " ")
}

// StopGame asks a running game to quit: SIGTERM to its processes (and the
// Wine prefix's wineserver), then SIGKILL after a few seconds. It returns once
// the request is delivered; the "session" event reports "stopping", then
// "stopped". Stopping a game that is already stopping does nothing.
func (a *App) StopGame(gameID string) error {
	return a.stopGame(gameID, false)
}

// ForceStopGame kills the game's processes right away.
func (a *App) ForceStopGame(gameID string) error {
	return a.stopGame(gameID, true)
}

func (a *App) stopGame(gameID string, force bool) error {
	err := a.sessions.Stop(gameID, force)
	if errors.Is(err, session.ErrNotRunning) {
		return apperr.New("game.notRunning", "that game is not running", nil)
	}
	return err
}

func (a *App) launcherSettings() types.LauncherSettings {
	w := a.settings.UpdateWindow()
	return types.LauncherSettings{
		GamesFolder:           a.settings.GamesFolder(),
		DefaultGamesFolder:    settings.DefaultGamesFolderFor(a.homeDir()),
		CancelCleanupDays:     a.settings.CancelCleanupDays(),
		DownloadLimit:         a.settings.DownloadLimit(),
		UpdateWindowEnabled:   w.Enabled,
		UpdateWindowStart:     w.Start,
		UpdateWindowEnd:       w.End,
		AutoUpdate:            a.settings.AutoUpdate(),
		RatingsOnline:         a.settings.RatingsOnline(),
		ProtectionOnline:      a.settings.ProtectionOnline(),
		ClientNotices:         a.settings.ClientNotices(),
		ArtworkOnline:         a.settings.ArtworkOnline(),
		GameInfoOnline:        a.settings.GameInfoOnline(),
		ChatDesktopNotify:     a.settings.ChatDesktopNotify(),
		PrefixesFolder:        a.settings.PrefixesFolder(),
		DefaultPrefixesFolder: settings.DefaultPrefixesFolderFor(a.resolvedDataDir()),
		Language:              a.settings.Language(),
		MinimizeToTray:        a.settings.MinimizeToTray(),
		Theme:                 a.settings.Theme(),
		DefaultRunnerID:       a.settings.DefaultRunnerID(),
		GameTone:              a.settings.GameTone(),
		ColorScheme:           a.settings.ColorScheme(),
		DefaultAccent:         a.settings.DefaultAccent(),
	}
}

// SetPrefixesFolder saves where Wine prefixes are created ("" resets it to
// the default). Games whose prefix already exists in the old folder keep it:
// their wine_prefix is pinned to the existing path, so changing the folder
// never strands their saves. Nothing is moved or deleted.
func (a *App) SetPrefixesFolder(path string) (types.LauncherSettings, error) {
	old := a.settings.PrefixesFolder()
	if old == "" {
		old = settings.DefaultPrefixesFolderFor(a.resolvedDataDir())
	}
	if err := a.pinExistingPrefixes(old); err != nil {
		return a.launcherSettings(), err
	}
	if _, err := a.settings.SetPrefixesFolder(path); err != nil {
		return a.launcherSettings(), err
	}
	return a.launcherSettings(), nil
}

// pinExistingPrefixes pins every game's prefix that already exists as a
// folder of the old effective prefixes folder: a game with no wine_prefix of
// its own gets one pointing at the existing path. The pins are ordinary
// per-game settings, so they show in that game's settings. Folders that are
// not games cannot be told apart, so every subfolder counts; hidden names and
// non-folders are ignored. Nothing is moved or deleted. A missing old folder
// means there is nothing to keep.
func (a *App) pinExistingPrefixes(old string) error {
	entries, err := os.ReadDir(old)
	if err != nil {
		return nil
	}
	saved := a.settings.GameSettings()
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		id := e.Name()
		if cur, ok := saved[id]["wine_prefix"]; ok {
			if s, _ := cur.(string); strings.TrimSpace(s) != "" {
				continue // the game already has a prefix of its own
			}
		}
		next := maps.Clone(saved[id])
		if next == nil {
			next = map[string]any{}
		}
		next["wine_prefix"] = filepath.Join(old, id)
		if err := a.settings.SetGameSettings(id, next); err != nil {
			return err
		}
	}
	return nil
}

// prefixesFolder is where Wine prefixes are created: the user's choice, or ""
// for the default (the runner plugin's PrefixPath rule).
func (a *App) prefixesFolder() string {
	if a.settings == nil {
		return ""
	}
	return a.settings.PrefixesFolder()
}

// wineGames returns every game Platypus launches through Wine, as launches
// see them: the sideloaded games plus the installed games of the current
// library, with each game's wine_prefix pin from the settings overlaid (the
// cached listings don't carry it). Callers apply their own skips: native
// games and store-client launches have no Platypus prefix (issue #52).
func (a *App) wineGames() []types.Game {
	out := a.customGames()
	var saved map[string]map[string]any
	if a.settings != nil {
		saved = a.settings.GameSettings()
	}
	a.library.mu.Lock()
	entries := make([]libraryCacheEntry, 0, len(a.library.entries))
	for _, e := range a.library.entries {
		entries = append(entries, e)
	}
	a.library.mu.Unlock()
	for _, e := range entries {
		for _, g := range e.games {
			if !g.IsInstalled {
				continue
			}
			if m, ok := saved[g.ID]; ok {
				if s, _ := m["wine_prefix"].(string); strings.TrimSpace(s) != "" {
					g.Settings.WinePrefix = s
				}
			}
			out = append(out, g)
		}
	}
	return out
}

// PrefixUsage groups the Wine games by the prefix they resolve to (issue
// #52): the picker lists these, with the games sharing each prefix. Native
// games have no prefix and are left out, as are games their store client
// launches itself (the client owns their compat data, not Platypus).
func (a *App) PrefixUsage() []types.PrefixShare {
	folder := a.effectivePrefixesFolder()
	byPath := map[string][]types.PrefixGame{}
	for _, g := range a.wineGames() {
		if g.Native || g.ClientLaunch {
			continue
		}
		p := paths.GameDataDir(g.ID, g.Settings.WinePrefix, folder)
		byPath[p] = append(byPath[p], types.PrefixGame{ID: g.ID, Title: g.Title})
	}
	out := make([]types.PrefixShare, 0, len(byPath))
	for path, games := range byPath {
		sort.Slice(games, func(i, j int) bool { return games[i].ID < games[j].ID })
		out = append(out, types.PrefixShare{Path: path, Games: games})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// SetLanguage saves the UI language ("" for System, issue #39). When the
// effective locale changes it notifies plugins that speak protocol 1.14 and
// drops the localized store-data caches, so the next game page fetches in
// the new language.
func (a *App) SetLanguage(lang string) (types.LauncherSettings, error) {
	before := a.Locale()
	if err := a.settings.SetLanguage(lang); err != nil {
		return a.launcherSettings(), err
	}
	if after := a.Locale(); after != before {
		a.applyLocaleChange(after)
	}
	return a.launcherSettings(), nil
}

// GetLauncherSettings returns Platypus-wide settings.
func (a *App) GetLauncherSettings() types.LauncherSettings {
	return a.launcherSettings()
}

func (a *App) chooseFolder(title, start string) (string, error) {
	if _, err := os.Stat(start); err != nil {
		start = a.homeDir()
	}
	return a.host.OpenDirectory(DirectoryDialog{Title: title, Default: start, CanCreate: true})
}

// GetGameSettings returns every saved per-game settings object by game ID.
func (a *App) GetGameSettings() map[string]map[string]any {
	return a.settings.GameSettings()
}

// cleanGameSettingsPaths validates the path fields of per-game settings and
// stores them cleaned: working_dir must be an absolute path to an existing
// directory when set, wine_prefix an absolute path (it is created on demand,
// so it need not exist yet, but it must not be a file). "~" is expanded and
// the result Cleaned, so "~/x" is stored as the full path. Empty means the
// fallback. It mutates gameSettings in place.
func (a *App) cleanGameSettingsPaths(gameSettings map[string]any) error {
	home := a.homeDir()
	if v, ok := gameSettings["working_dir"]; ok {
		if s, _ := v.(string); strings.TrimSpace(s) != "" {
			clean, err := settings.CleanFolderFor(s, home)
			if err != nil {
				return apperr.Wrap("settings.workdir.invalid", fmt.Errorf("working directory: %w", err), map[string]string{"path": s})
			}
			st, err := os.Stat(clean)
			if err != nil {
				return apperr.Wrap("settings.workdir.invalid", fmt.Errorf("working directory: %w", err), map[string]string{"path": clean})
			}
			if !st.IsDir() {
				return apperr.New("settings.workdir.notFolder", fmt.Sprintf("%s is a file, not a folder", clean), map[string]string{"path": clean})
			}
			gameSettings["working_dir"] = clean
		}
	}
	if v, ok := gameSettings["wine_prefix"]; ok {
		if s, _ := v.(string); strings.TrimSpace(s) != "" {
			clean, err := settings.CleanFolderFor(s, home)
			if err != nil {
				return apperr.Wrap("settings.prefix.invalid", fmt.Errorf("wine prefix: %w", err), map[string]string{"path": s})
			}
			gameSettings["wine_prefix"] = clean
		}
	}
	if v, ok := gameSettings["run_mode"]; ok {
		if s, _ := v.(string); strings.TrimSpace(s) != "" && !validRunMode(s) {
			return apperr.New("settings.runMode.invalid",
				fmt.Sprintf("run mode must be auto, native or wine, got %q", s),
				map[string]string{"value": s})
		}
		if s, _ := v.(string); strings.TrimSpace(s) == "" {
			delete(gameSettings, "run_mode")
		} else if s, _ := v.(string); strings.EqualFold(strings.TrimSpace(s), "auto") {
			gameSettings["run_mode"] = "auto"
		} else {
			gameSettings["run_mode"] = strings.ToLower(strings.TrimSpace(s))
		}
	}
	return nil
}

func validRunMode(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "auto", "native", "wine":
		return true
	default:
		return false
	}
}

// SaveGameSettings persists one game's settings as the UI holds them.
func (a *App) SaveGameSettings(gameID string, gameSettings map[string]any) error {
	if err := a.cleanGameSettingsPaths(gameSettings); err != nil {
		return err
	}
	if err := a.settings.SetGameSettings(gameID, gameSettings); err != nil {
		return err
	}
	return nil
}
