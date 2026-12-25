package settings

import (
	"path/filepath"
	"strings"
)

// DefaultPrefixesFolderFor is where Wine prefixes are created unless the user
// chose another folder: <dataDir>/prefixes, one folder per game inside it.
func DefaultPrefixesFolderFor(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, "prefixes")
}

// PrefixesFolder is where Wine prefixes are created: the user's choice, or
// "" for the default (DefaultPrefixesFolderFor).
func (s *Store) PrefixesFolder() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.PrefixesFolder
}

// SetPrefixesFolder saves where Wine prefixes are created. An empty path
// resets it to the default. Anything else must be an absolute path; it is
// created on demand at launch, so it need not exist yet. Changing the folder
// never moves or deletes existing prefixes (App.SetPrefixesFolder pins the
// ones already there to their paths first). Returns the saved path.
func (s *Store) SetPrefixesFolder(path string) (string, error) {
	clean := ""
	if strings.TrimSpace(path) != "" {
		var err error
		if clean, err = CleanFolderFor(path, s.home); err != nil {
			return "", err
		}
	}
	if err := saveField(s, &s.data.PrefixesFolder, clean); err != nil {
		return "", err
	}
	return clean, nil
}
