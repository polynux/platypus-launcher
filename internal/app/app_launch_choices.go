package app

import (
	"context"
	"slices"
	"time"

	"platypus/internal/stores"
	"platypus/internal/types"
)

// launchChoicesTimeout bounds game.launchChoices: the user waits on Play, and
// the plugin answers from what it already knows.
const launchChoicesTimeout = 5 * time.Second

// GetLaunchChoices returns the game's launch entries (protocol 1.28), the
// remembered pick, and whether Play asks first. A game with nothing to pick
// from, and a store that can't say right now, answer no choices: the game then
// starts as it always did.
func (a *App) GetLaunchChoices(game types.Game) types.LaunchChoices {
	c, err := a.launchChoices(game)
	if err != nil {
		a.warnf("launch choices of %s: %v", game.Title, err)
	}
	if len(c.Choices) == 0 {
		return types.LaunchChoices{Choices: []types.LaunchChoice{}}
	}
	remembered := a.settings.LaunchChoice(game.ID)
	c.Ask = remembered == ""
	if listsChoice(c, remembered) {
		c.Picked = remembered
	}
	return c
}

// SetLaunchChoice remembers the launch entry a game starts with; "" forgets
// it, so Play asks again.
func (a *App) SetLaunchChoice(gameID, choiceID string) error {
	return a.settings.SetLaunchChoice(gameID, choiceID)
}

func (a *App) launchChoices(game types.Game) (types.LaunchChoices, error) {
	s, ok := a.stores.Get(sourceOf(game))
	chooser, chooses := s.(stores.LaunchChooser)
	if !ok || !chooses {
		return types.LaunchChoices{}, nil
	}
	ctx, cancel := context.WithTimeout(a.ctxOrBackground(), launchChoicesTimeout)
	defer cancel()
	return chooser.LaunchChoices(ctx, game)
}

// launchChoice is the entry to start the game with: the one picked for this
// launch, else the remembered one. An id the store no longer lists is ignored
// (its default applies) and stays saved: the entry may come back. A list that
// can't be read says nothing about the pick, which then goes to the plugin.
func (a *App) launchChoice(game types.Game) string {
	id := game.LaunchChoice
	if id == "" && a.settings != nil {
		id = a.settings.LaunchChoice(game.ID)
	}
	if id == "" {
		return ""
	}
	if c, err := a.launchChoices(game); err == nil && !listsChoice(c, id) {
		return ""
	}
	return id
}

func listsChoice(c types.LaunchChoices, id string) bool {
	return slices.ContainsFunc(c.Choices, func(l types.LaunchChoice) bool { return l.ID == id })
}
