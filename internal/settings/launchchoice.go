package settings

import (
	"errors"
	"fmt"

	"platypus/internal/types"
)

// LaunchChoice is the launch entry the user picked for a game (protocol
// 1.28), "" when none is remembered.
func (s *Store) LaunchChoice(gameID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.LaunchChoices[gameID]
}

// SetLaunchChoice remembers the launch entry a game starts with; "" forgets it.
func (s *Store) SetLaunchChoice(gameID, choiceID string) error {
	if gameID == "" {
		return errors.New("game id is empty")
	}
	if len(choiceID) > types.MaxLaunchChoiceID {
		return fmt.Errorf("a launch entry's id has at most %d characters", types.MaxLaunchChoiceID)
	}
	if choiceID == "" {
		return forgetRow(s, &s.data.LaunchChoices, gameID)
	}
	return saveRow(s, &s.data.LaunchChoices, gameID, choiceID)
}
