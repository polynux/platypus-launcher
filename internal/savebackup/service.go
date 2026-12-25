package savebackup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"platypus/internal/apperr"
	"platypus/internal/settings"
	"platypus/internal/types"
)

// EventKind names the backup event channel messages ("backups").
type EventKind string

const (
	EvDone     EventKind = "done"
	EvFailed   EventKind = "failed"
	EvManifest EventKind = "manifest"
)

// Event is one message on the backups channel. It carries ids and counts,
// never paths.
type Event struct {
	Kind     EventKind `json:"kind"`
	GameID   string    `json:"game_id,omitempty"`
	BackupID string    `json:"backup_id,omitempty"`
	Trigger  string    `json:"trigger,omitempty"`
	Files    int       `json:"files,omitempty"`
	Bytes    int64     `json:"bytes,omitempty"`
	Warned   bool      `json:"warned,omitempty"`
	Message  string    `json:"message,omitempty"`
}

// Service orchestrates manifest refreshes, backups and restores.
type Service struct {
	settings *settings.Store
	dataDir  string
	cacheDir string
	home     string

	manifestURL string
	client      *http.Client
	emit        func(Event)

	mu       sync.Mutex
	fetching bool
}

// Options configures a Service.
type Options struct {
	Settings    *settings.Store
	DataDir     string
	CacheDir    string
	Home        string
	ManifestURL string
	Client      *http.Client
	Emit        func(Event)
}

// New makes a Service. It cleans stale .tmp files at startup.
func New(o Options) *Service {
	url := o.ManifestURL
	if url == "" {
		url = DefaultManifestURL
	}
	s := &Service{
		settings: o.Settings, dataDir: o.DataDir, cacheDir: o.CacheDir, home: o.Home,
		manifestURL: url, client: o.Client, emit: o.Emit,
	}
	CleanStaleTmp(s.backupsRoot())
	return s
}

func (s *Service) backupsRoot() string {
	if s.settings != nil {
		return s.settings.ResolvedBackupsDir(s.dataDir)
	}
	return filepath.Join(s.dataDir, "backups")
}

func (s *Service) emitEv(e Event) {
	if s.emit != nil {
		s.emit(e)
	}
}

// ManifestStateV reports the visible manifest state.
func (s *Service) ManifestStateV() string {
	s.mu.Lock()
	fetching := s.fetching
	s.mu.Unlock()
	if fetching {
		return "fetching"
	}
	return ManifestState(s.cacheDir)
}

// MaybeRefresh refreshes the manifest in the background when it is older
// than 7 days. It never blocks the caller.
func (s *Service) MaybeRefresh(ctx context.Context) {
	if ManifestFetchedAt(s.cacheDir) != 0 && time.Since(time.Unix(ManifestFetchedAt(s.cacheDir), 0)) < ManifestRefreshInterval {
		return
	}
	go s.Refresh(ctx)
}

// Refresh fetches the manifest now (the "Update save list" button). A 304
// keeps the cache; a 200 rebuilds the index. Concurrent refreshes coalesce.
func (s *Service) Refresh(ctx context.Context) error {
	s.mu.Lock()
	if s.fetching {
		s.mu.Unlock()
		return nil
	}
	s.fetching = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.fetching = false
		s.mu.Unlock()
	}()
	etag := StoredEtag(s.cacheDir)
	changed, newEtag, data, err := FetchManifest(s.cacheDir, s.manifestURL, etag, s.client)
	if err != nil {
		s.emitEv(Event{Kind: EvManifest, Message: err.Error()})
		return err
	}
	if !changed {
		// Touch the meta so the next MaybeRefresh waits another interval.
		touchManifest(s.cacheDir)
		s.emitEv(Event{Kind: EvManifest, Message: "up to date"})
		return nil
	}
	if _, err := StoreManifest(s.cacheDir, data, newEtag); err != nil {
		s.emitEv(Event{Kind: EvManifest, Message: err.Error()})
		return err
	}
	s.emitEv(Event{Kind: EvManifest, Message: "updated"})
	return nil
}

// touchManifest records that the manifest was fetched now, new data or not (304).
func touchManifest(cacheDir string) {
	meta := manifestMeta{FetchedAt: time.Now().Unix()}
	_ = os.MkdirAll(savesCacheDir(cacheDir), 0o755)
	b, _ := json.Marshal(meta)
	_ = os.WriteFile(metaPath(cacheDir), b, 0o644)
}

// GameIDs splits a game's store identity: the compat Steam AppID (or the
// store id of a Steam game) and the GOG id (the store id of a GOG game, or
// info_source "gog:<id>"). Another store's id says nothing here: Ubisoft's are
// numbers too, and would name an unrelated Steam game.
func GameIDs(game types.Game, compatAppID, infoSource string) (steamID, gogID string) {
	if game.Source != "" && game.Source != types.SourceCustom {
		if isSteamSource(game) {
			steamID = game.StoreAppID
		} else if isGogSource(game) {
			gogID = game.StoreAppID
		}
	}
	if compatAppID != "" {
		steamID = compatAppID
	}
	if strings.HasPrefix(infoSource, "gog:") {
		gogID = strings.TrimPrefix(infoSource, "gog:")
	}
	return steamID, gogID
}

func isSteamSource(game types.Game) bool {
	return game.Source == types.SourceSteam || game.Store == types.StoreSteam
}

func isGogSource(game types.Game) bool {
	return game.Store == types.StoreGOG
}

// ResolveFor resolves a game's save locations: user paths first, then the
// manifest match. steamID/gogID are the game's store ids (see GameIDs);
// prefix carries the runner and store context.
func (s *Service) ResolveFor(game types.Game, steamID, gogID string, prefix Prefix, userPaths []string) ([]types.SavePath, []resolvedPattern, *GameEntry, Context, int) {
	ctx := NewContextFor(game, s.home, prefix)
	ctx.SteamID, ctx.GogID = steamID, gogID
	ctx.AddUserRoots(userPaths)
	var entry *GameEntry
	if idx := LoadIndex(s.cacheDir); idx != nil {
		entry = Match(idx, game.OriginalTitle(), steamID, gogID)
	}
	roots, patterns, unresolved := ResolvePaths(game, userPaths, entry, ctx, steamID, gogID)
	return roots, patterns, entry, ctx, unresolved
}

// BackupOptions tunes one backup run.
type BackupOptions struct {
	Prefix    Prefix
	UserPaths []string
	SteamID   string
	GogID     string
	Now       time.Time
	// Restoring is the version a queued or running restore reads: pruning
	// never deletes it, whatever the keep limit.
	Restoring string
}

// Backup backs up a game's saves under trigger. It returns the backup (with
// Unchanged set when the saves equal the newest backup and nothing was
// written), whether the 1 GiB warning tripped, and the skipped/unresolved
// counts. Above 10 GiB it refuses.
// ErrNothingFound means no save file is on disk for the game: Backup writes
// no (empty) version then.
var ErrNothingFound = errors.New("no save files found")

// unknownBackup is a backup version that isn't there, or can't be read.
func unknownBackup(id string) error {
	return apperr.New("savebackup.unknown", fmt.Sprintf("unknown backup %q", id), nil)
}

// ErrNothingRestored means a restore placed no file at all.
var ErrNothingRestored error = apperr.New("savebackup.nothingRestored", "nothing was restored: none of this backup's files belong in the game's current save folders", nil)

func (s *Service) Backup(game types.Game, trigger string, o BackupOptions) (*types.SaveBackup, bool, int, int, error) {
	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}
	ctx := NewContextFor(game, s.home, o.Prefix)
	ctx.SteamID, ctx.GogID = o.SteamID, o.GogID
	ctx.AddUserRoots(o.UserPaths)
	var entry *GameEntry
	if idx := LoadIndex(s.cacheDir); idx != nil {
		entry = Match(idx, game.OriginalTitle(), o.SteamID, o.GogID)
	}
	_, patterns, unresolved := ResolvePaths(game, o.UserPaths, entry, ctx, o.SteamID, o.GogID)
	files, skipped, _, _, bytes := Enumerate(patterns, ctx)
	if len(files) == 0 {
		return nil, false, skipped, unresolved, ErrNothingFound
	}
	tag := StoredEtag(s.cacheDir)
	if tag == "" {
		tag = "user"
	}
	// Dedupe: path+size+mtime equal the newest backup → return it unchanged.
	if newest := newestBackup(s.backupsRoot(), game.ID); newest != nil {
		if meta, ok := ReadBackupMeta(s.backupsRoot(), game.ID, newest.ID); ok && DedupeEqual(files, meta) {
			cp := *newest
			cp.Unchanged, cp.Skipped = true, skipped
			return &cp, bytes > WarnBytes, skipped, unresolved, nil
		}
	}
	rootAbs := map[string]string{}
	for label, root := range ctx.Roots {
		rootAbs[label] = root
	}
	b, total, err := WriteBackup(s.backupsRoot(), game, trigger, files, rootAbs, tag, unresolved, skipped, now)
	if err != nil {
		s.emitEv(Event{Kind: EvFailed, GameID: game.ID, Trigger: trigger, Message: err.Error()})
		return nil, false, skipped, unresolved, err
	}
	warned := total > WarnBytes
	keep := DefaultKeep(s.settings)
	PruneOldest(s.backupsRoot(), game.ID, keep, o.Restoring)
	s.emitEv(Event{Kind: EvDone, GameID: game.ID, BackupID: b.ID, Trigger: trigger, Files: b.Files, Bytes: b.Bytes, Warned: warned})
	return b, warned, b.Skipped, unresolved, nil
}

// DefaultKeep is the versions kept per game from settings (default 10).
func DefaultKeep(st *settings.Store) int {
	if st == nil {
		return 10
	}
	return st.KeepBackups()
}

func newestBackup(root, gameID string) *types.SaveBackup {
	list := ListBackups(root, gameID)
	if len(list) == 0 {
		return nil
	}
	b := list[0]
	return &b
}

// List lists a game's backups, newest first.
func (s *Service) List(gameID string) []types.SaveBackup {
	return ListBackups(s.backupsRoot(), gameID)
}

// Delete removes one backup version. The id is the zip's base name, with or
// without the .zip suffix.
func (s *Service) Delete(gameID, backupID string) error {
	p, ok := backupZip(s.backupsRoot(), gameID, backupID)
	if !ok {
		return unknownBackup(backupID)
	}
	if _, _, ok := readMeta(p); !ok {
		return unknownBackup(backupID)
	}
	if err := os.Remove(p); err != nil {
		return apperr.Wrap("savebackup.deleteFailed", err, nil)
	}
	return nil
}

// RestorePreview previews a restore.
func (s *Service) RestorePreview(gameID, backupID string, ctx Context) (types.RestorePreview, error) {
	pv, _, err := PreviewRestore(s.backupsRoot(), gameID, backupID, ctx)
	return pv, err
}

// Restore restores a backup, after taking a before-restore backup first (with
// BackupOptions.Restoring set, so it can't prune the chosen one). If the
// safety backup fails, the restore is blocked. It returns the overwritten,
// added and skipped counts.
func (s *Service) Restore(game types.Game, backupID string, ctx Context, safety func() error) (int, int, int, error) {
	if safety != nil {
		if err := safety(); err != nil {
			return 0, 0, 0, restoreBlocked(err)
		}
	}
	return Restore(s.backupsRoot(), game.ID, backupID, ctx)
}

// restoreBlocked is a restore that wrote nothing because the backup before it
// failed. The outermost code is the one shown, so it says both.
func restoreBlocked(err error) error {
	blocked := fmt.Errorf("before-restore backup failed, restore blocked: %w", err)
	if apperr.CodeOf(err) == tooBigCode {
		return apperr.Wrap("savebackup.restoreBlockedTooBig", blocked, nil)
	}
	return apperr.Wrap("savebackup.restoreBlocked", blocked, map[string]string{"error": err.Error()})
}

// BackupsApplies says whether backups apply to a game: its own setting wins,
// and a game that follows the global mode is backed up unless that is off.
func BackupsApplies(st *settings.Store, gameID string) bool {
	if st == nil {
		return true
	}
	switch st.GameSaveBackup(gameID) {
	case "on":
		return true
	case "off":
		return false
	}
	return st.BackupsMode() != settings.BackupsOff
}
