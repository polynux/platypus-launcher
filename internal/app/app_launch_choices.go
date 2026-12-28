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

// GetLaunchChoices returns the game's launch entries (protocol 1.28) and what
// Play does with them: ask, start the store's default, or start the picked one.
// A game with nothing to pick from, and a store that can't say right now, answer
// no choices: the game then starts as it always did.
func (a *App) GetLaunchChoices(game types.Game) types.LaunchChoices {
	c, err := a.launchChoices(game)
	if err != nil {
		a.warnf("launch choices of %s: %v", game.Title, err)
	}
	c.Pick = a.settings.LaunchPick(game.ID)
	if len(c.Choices) == 0 {
		c.Choices = []types.LaunchChoice{}
	} else if c.Pick.Kind == types.LaunchPickEntry && !listsChoice(c, c.Pick.ID) {
		c.Pick = types.LaunchPick{Kind: types.LaunchPickDefault}
	}
	return c
}

// SetLaunchPick saves what Play does with a game's launch entries.
func (a *App) SetLaunchPick(gameID string, pick types.LaunchPick) error {
	return a.settings.SetLaunchPick(gameID, pick)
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
// launch, else the saved one, else "" for the store's default. An id the store
// no longer lists is ignored (its default applies) and stays saved: the entry
// may come back. A list that
// can't be read says nothing about the pick, which then goes to the plugin.
func (a *App) launchChoice(game types.Game) string {
	id := game.LaunchChoice
	if id == "" && a.settings != nil {
		id = a.settings.LaunchPick(game.ID).ID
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
