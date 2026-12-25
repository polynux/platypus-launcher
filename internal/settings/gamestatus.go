package settings

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"platypus/internal/apperr"
	"platypus/internal/types"
)

// GameStatus is the status the user gave a game, "" when none was chosen.
// A stored "none" row means the user picked none over a store's hint (issue
// #51): it reads "" like a game that was never given one, but its presence
// keeps applyGameStatus from filling the hint back in.
func (s *Store) GameStatus(gameID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.GameStatuses[gameID] == "none" {
		return ""
	}
	return s.data.GameStatuses[gameID]
}

// SetGameStatus saves a game's status; "" (or "none") stores an explicit
// none row, so a store's hint never comes back for it. The row reads "".
func (s *Store) SetGameStatus(gameID, status string) error {
	if gameID == "" {
		return errors.New("game id is empty")
	}
	if status != "" && status != "none" && !types.ValidGameStatus(status) {
		return fmt.Errorf("game status must be backlog, playing, finished or abandoned, got %q", status)
	}
	store := status
	if store == "" {
		store = "none"
	}
	return saveRow(s, &s.data.GameStatuses, gameID, store)
}

// GameNotes are the user's own notes on a game, plain text ("" when none).
// The cap is types.MaxGameNotes, which bounds both the stored value and a
// store's hint (protocol 1.16).
func (s *Store) GameNotes(gameID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.GameNotes[gameID]
}

// SetGameNotes saves a game's notes; blank stores an explicit empty row,
// so a store's hint never comes back for it. Notes are plain text: control
// characters other than newline and tab are refused.
func (s *Store) SetGameNotes(gameID, notes string) error {
	if gameID == "" {
		return errors.New("game id is empty")
	}
	notes = strings.TrimSpace(notes)
	if notes != "" {
		if len(notes) > types.MaxGameNotes {
			return apperr.New("settings.notes.tooLong", fmt.Sprintf("notes are longer than %d bytes", types.MaxGameNotes), nil)
		}
		for _, r := range notes {
			if unicode.IsControl(r) && r != '\n' && r != '\t' {
				return apperr.New("settings.notes.badCharacter", "notes have a control character", nil)
			}
		}
	}
	return saveRow(s, &s.data.GameNotes, gameID, notes)
}

// GameStatusNotes returns every saved status and notes by game id, for
// decorating a whole library without taking the lock per game.
func (s *Store) GameStatusNotes() (statuses, notes map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	statuses = make(map[string]string, len(s.data.GameStatuses))
	for id, st := range s.data.GameStatuses {
		statuses[id] = st
	}
	notes = make(map[string]string, len(s.data.GameNotes))
	for id, n := range s.data.GameNotes {
		notes[id] = n
	}
	return statuses, notes
}
