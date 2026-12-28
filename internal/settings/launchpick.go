package settings

import (
	"errors"

	"platypus/internal/types"
)

// LaunchPick is what Play does with a game that has several launch entries
// (protocol 1.28): it asks until the user saved a pick. A row that isn't a
// pick (a file edited by hand) counts as none.
func (s *Store) LaunchPick(gameID string) types.LaunchPick {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.data.LaunchPicks[gameID]; ok && p.Validate() == nil {
		return p
	}
	return types.LaunchPick{Kind: types.LaunchPickAsk}
}

// SetLaunchPick saves it; asking is having no row.
func (s *Store) SetLaunchPick(gameID string, pick types.LaunchPick) error {
	if gameID == "" {
		return errors.New("game id is empty")
	}
	if err := pick.Validate(); err != nil {
		return err
	}
	if pick.Kind == types.LaunchPickAsk {
		return forgetRow(s, &s.data.LaunchPicks, gameID)
	}
	return saveRow(s, &s.data.LaunchPicks, gameID, pick)
}
