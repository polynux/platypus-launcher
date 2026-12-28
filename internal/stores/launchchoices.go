package stores

import (
	"context"
	"slices"

	"platypus/internal/plugins"
	"platypus/internal/sanitize"
	"platypus/internal/types"
)

// maxLaunchChoices bounds a game's launch entries: they fill a dialog.
const maxLaunchChoices = 50

// LaunchChooser is a store whose games may have several launch entries
// (protocol 1.28).
type LaunchChooser interface {
	LaunchChoices(ctx context.Context, game types.Game) (types.LaunchChoices, error)
}

// LaunchChoices asks the plugin for the game's launch entries, the store's
// default first when it names one. Fewer than two usable entries are none: there is nothing to
// ask. So is an executable of the user's own, which replaces them all, and a
// plugin older than 1.28, which is never asked.
func (s *Plugin) LaunchChoices(ctx context.Context, game types.Game) (types.LaunchChoices, error) {
	if game.Executable != "" || !s.speaksLaunchChoices() {
		return types.LaunchChoices{}, nil
	}
	var res plugins.LaunchChoices
	if err := s.m.Call(ctx, s.ID(), "game.launchChoices", map[string]any{"id": game.StoreAppID}, &res); err != nil {
		if isMethodNotFound(err) {
			return types.LaunchChoices{}, nil
		}
		return types.LaunchChoices{}, err
	}
	return normalizeChoices(res), nil
}

func normalizeChoices(res plugins.LaunchChoices) types.LaunchChoices {
	out := types.LaunchChoices{Default: res.Default}
	seen := map[string]bool{}
	for _, c := range res.Choices {
		if c.ID == "" || len(c.ID) > types.MaxLaunchChoiceID || seen[c.ID] || len(out.Choices) == maxLaunchChoices {
			continue
		}
		seen[c.ID] = true
		label := sanitize.Clip(c.Label, maxCopyText)
		if label == "" {
			label = sanitize.Clip(c.ID, maxCopyText)
		}
		out.Choices = append(out.Choices, types.LaunchChoice{ID: c.ID, Label: label, Detail: sanitize.Clip(c.Detail, maxCopyText)})
	}
	if len(out.Choices) < 2 {
		return types.LaunchChoices{}
	}
	switch i := slices.IndexFunc(out.Choices, func(c types.LaunchChoice) bool { return c.ID == out.Default }); {
	case i < 0:
		out.Default = "" // a launch without a choice starts none of them
	case i > 0:
		def := out.Choices[i]
		out.Choices = slices.Insert(slices.Delete(out.Choices, i, i+1), 0, def)
	}
	return out
}

// speaksLaunchChoices reports whether the plugin takes game.launchChoices and
// the choice of game.launchSpec (protocol 1.28).
func (s *Plugin) speaksLaunchChoices() bool {
	return s.m.OffersProtocol(s.ID(), plugins.LaunchChoicesVersion)
}

// addChoice names the launch entry to start in game.launchSpec's params;
// without one the plugin starts the store's default. An executable of the
// user's own replaces them all.
func (s *Plugin) addChoice(params map[string]any, game types.Game) {
	if game.LaunchChoice != "" && game.Executable == "" && s.speaksLaunchChoices() {
		params["choice"] = game.LaunchChoice
	}
}
