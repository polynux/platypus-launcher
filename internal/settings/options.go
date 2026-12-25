package settings

import (
	"errors"

	"platypus/internal/types"
)

// Options returns the install-option choices the user made for a game, as
// saved. A game never asked has none.
func (s *Store) Options(gameID string) (types.InstallOptions, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.data.InstallOptions[gameID]
	return o, ok
}

// SetOptions remembers the choices for a game's next install or update.
// Options are checked by the caller against the store's groups first.
func (s *Store) SetOptions(gameID string, options types.InstallOptions) error {
	if gameID == "" {
		return errors.New("game id is empty")
	}
	if options = types.NormalizeChoices(options); options == nil {
		return forgetRow(s, &s.data.InstallOptions, gameID)
	}
	return saveRow(s, &s.data.InstallOptions, gameID, options)
}
