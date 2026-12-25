package settings

import (
	"fmt"
	"path/filepath"
	"strings"

	"platypus/internal/apperr"
	"platypus/internal/platform"
)

// Save-backup settings (issue #42). The backups live under <dataDir>/backups
// by default, never the cache dir; BackupsFolder may point at a synced folder.

const (
	// DefaultKeepBackups is the versions kept per game.
	DefaultKeepBackups = 10
	// MaxKeepBackups bounds the per-game history.
	MaxKeepBackups = 100
)

// Backups modes: "destructive" (default, before destructive actions only),
// "all" (also after sessions) and "off".
const (
	BackupsDestructive = "destructive"
	BackupsAll         = "all"
	BackupsOff         = "off"
)

// DefaultBackupsFolderFor is <dataDir>/backups for the data dir in use.
func DefaultBackupsFolderFor(dataDir string) string {
	return filepath.Join(dataDir, "backups")
}

// BackupsFolder is the user's backups folder, or "" for the default.
func (s *Store) BackupsFolder() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.BackupsFolder
}

// SetBackupsFolder saves the backups folder ("" restores the default). It is
// validated like the other folders: a clean absolute path.
func (s *Store) SetBackupsFolder(path string) (string, error) {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return "", saveField(s, &s.data.BackupsFolder, "")
	}
	if clean == "~" || strings.HasPrefix(clean, "~/") {
		if s.home == "" {
			return "", apperr.New("settings.folder.noHome", "cannot expand ~ without a home folder", nil)
		}
		clean = filepath.Join(s.home, strings.TrimPrefix(clean, "~/"))
	}
	if !filepath.IsAbs(clean) || filepath.Clean(clean) != clean {
		return "", apperr.New("settings.folder.notAbsolute",
			fmt.Sprintf("folder %q is not a clean absolute path", path), map[string]string{"path": path})
	}
	if platform.IsRoot(clean) {
		return "", apperr.New("settings.folder.isRoot", "the backups folder cannot be the filesystem root", nil)
	}
	if err := saveField(s, &s.data.BackupsFolder, clean); err != nil {
		return "", err
	}
	return clean, nil
}

// KeepBackups is the versions kept per game (default 10).
func (s *Store) KeepBackups() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.KeepBackups <= 0 {
		return DefaultKeepBackups
	}
	return s.data.KeepBackups
}

// SetKeepBackups saves how many versions are kept per game (1-100).
func (s *Store) SetKeepBackups(n int) error {
	if n < 1 || n > MaxKeepBackups {
		return apperr.New("settings.keepBackups.invalid",
			fmt.Sprintf("keep between 1 and %d backups, got %d", MaxKeepBackups, n),
			map[string]string{"keep": fmt.Sprintf("%d", n)})
	}
	return saveField(s, &s.data.KeepBackups, n)
}

// BackupsMode is the global backups mode (default "destructive").
func (s *Store) BackupsMode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.data.BackupsMode {
	case BackupsAll, BackupsOff:
		return s.data.BackupsMode
	default:
		return BackupsDestructive
	}
}

// SetBackupsMode saves the global backups mode.
func (s *Store) SetBackupsMode(mode string) error {
	switch mode {
	case "", BackupsDestructive, BackupsAll, BackupsOff:
	default:
		return apperr.New("settings.backupsMode.invalid",
			fmt.Sprintf("unknown backups mode %q", mode), map[string]string{"mode": mode})
	}
	if mode == "" {
		mode = BackupsDestructive
	}
	return saveField(s, &s.data.BackupsMode, mode)
}

// BackupAfterSession says whether a backup runs after each session: on by
// default (unset means on), explicit false switches it off.
func (s *Store) BackupAfterSession() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.BackupAfterSession == nil {
		return true
	}
	return *s.data.BackupAfterSession
}

// SetBackupAfterSession saves the after-session switch.
func (s *Store) SetBackupAfterSession(on bool) error {
	return saveField(s, &s.data.BackupAfterSession, &on)
}

// GameSaveBackup is one game's backup override: "" follows the global mode,
// "on" always backs up, "off" never does.
func (s *Store) GameSaveBackup(gameID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.GameSaveBackup[gameID]
}

// SetGameSaveBackup saves one game's backup override ("" follows the global mode).
func (s *Store) SetGameSaveBackup(gameID, mode string) error {
	switch mode {
	case "", "on", "off":
	default:
		return apperr.New("settings.saveBackup.invalid",
			fmt.Sprintf("unknown per-game backup mode %q", mode), map[string]string{"mode": mode})
	}
	if gameID == "" {
		return apperr.New("settings.game.missing", "game id is empty", nil)
	}
	if mode == "" {
		return forgetRow(s, &s.data.GameSaveBackup, gameID)
	}
	return saveRow(s, &s.data.GameSaveBackup, gameID, mode)
}

// GameSavePaths are the user-set save paths of one game (per-game override).
func (s *Store) GameSavePaths(gameID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.data.GameSavePaths[gameID]...)
}

// SetGameSavePaths saves one game's user save paths (raw strings, resolved later).
func (s *Store) SetGameSavePaths(gameID string, paths []string) error {
	if gameID == "" {
		return apperr.New("settings.game.missing", "game id is empty", nil)
	}
	cleaned := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		cleaned = append(cleaned, p)
	}
	if len(cleaned) == 0 {
		return forgetRow(s, &s.data.GameSavePaths, gameID)
	}
	return saveRow(s, &s.data.GameSavePaths, gameID, cleaned)
}

// ResolvedBackupsDir is the backups folder in use: the user's choice or the default.
func (s *Store) ResolvedBackupsDir(dataDir string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.BackupsFolder != "" {
		return s.data.BackupsFolder
	}
	return DefaultBackupsFolderFor(dataDir)
}
