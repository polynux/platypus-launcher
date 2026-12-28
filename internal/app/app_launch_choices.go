package app

import (
	"context"
	"errors"
	"slices"
	"time"

	"platypus/internal/stores"
	"platypus/internal/types"
)

// launchChoicesTimeout bounds game.launchChoices: the user waits on Play, and
// the plugin answers from what it already knows. Tests shorten it.
var launchChoicesTimeout = 5 * time.Second

// GetLaunchChoices returns the game's launch entries (protocol 1.28) and what
// Play does with them: ask, start the store's default, or start the picked one.
// A game with fewer than two, and a store that can't say right now, answer no
// choices: there is nothing to ask. Play hands the pick back with the launch
// (Game.LaunchPick), so the store is asked once.
//
// The saved pick counts as long as the store lists that entry, even alone. One
// it dropped reads as the store's default, and stays saved: the entry may come
// back. A list that can't be read says nothing about the pick: it stays as it
// is, and the plugin starts its default for an id it doesn't know.
func (a *App) GetLaunchChoices(game types.Game) types.LaunchChoices {
	c, err := a.launchChoices(game)
	if err != nil && !errors.Is(err, errRefreshing) {
		a.warnf("launch choices of %s: %v", game.Title, err)
	}
	c.Pick = a.settings.LaunchPick(game.ID)
	listed := func(l types.LaunchChoice) bool { return l.ID == c.Pick.ID }
	if err == nil && c.Pick.Kind == types.LaunchPickEntry && !slices.ContainsFunc(c.Choices, listed) {
		c.Pick = types.LaunchPick{Kind: types.LaunchPickDefault}
	}
	if len(c.Choices) < 2 {
		c.Choices, c.Default = []types.LaunchChoice{}, ""
	}
	return c
}

// SetLaunchPick saves what Play does with a game's launch entries.
func (a *App) SetLaunchPick(gameID string, pick types.LaunchPick) error {
	return a.settings.SetLaunchPick(gameID, pick)
}

// errRefreshing: the store's library refresh refuses every launch at once
// (heldByJob), so nothing is asked of the store or the user before the
// refusal. Like any list that can't be read, it leaves the pick as it is.
var errRefreshing = errors.New("the library is being refreshed")

func (a *App) launchChoices(game types.Game) (types.LaunchChoices, error) {
	if a.clientRunKind(sourceOf(game)) == kindRefresh {
		return types.LaunchChoices{}, errRefreshing
	}
	s, ok := a.stores.Get(sourceOf(game))
	chooser, chooses := s.(stores.LaunchChooser)
	if !ok || !chooses {
		return types.LaunchChoices{}, nil
	}
	ctx, cancel := context.WithTimeout(a.ctxOrBackground(), launchChoicesTimeout)
	defer cancel()
	return chooser.LaunchChoices(ctx, game)
}

// launchPick is what a launch goes by: the pick Play handed it, else (an
// invite's Join) the saved one. Only a saved entry has to be checked against
// the store's list.
func (a *App) launchPick(game types.Game) *types.LaunchPick {
	if game.LaunchPick != nil || a.settings == nil {
		return game.LaunchPick
	}
	pick := a.settings.LaunchPick(game.ID)
	if pick.Kind == types.LaunchPickEntry {
		pick = a.GetLaunchChoices(game).Pick
	}
	return &pick
}
