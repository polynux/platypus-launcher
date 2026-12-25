package settings

import (
	"errors"
	"maps"
)

// PluginGameValues are one game's values for a plugin's per-game settings
// (the `settings` capability). StoreID is the game's id in the plugin, which
// core sends as gameId when it applies the values again on plugin start.
type PluginGameValues struct {
	Source  string         `json:"source"`
	StoreID string         `json:"store_id"`
	Values  map[string]any `json:"values"`
}

// PluginValues returns the saved plugin-wide values of a plugin's settings. A
// copy: the caller may keep it. Nothing saved is an empty map.
func (s *Store) PluginValues(pluginID string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.data.PluginSettings[pluginID])
}

// SetPluginValues replaces the plugin-wide values of a plugin's settings. The
// caller checks them against the plugin's schema first.
func (s *Store) SetPluginValues(pluginID string, values map[string]any) error {
	if pluginID == "" {
		return errors.New("plugin id is empty")
	}
	if len(values) == 0 {
		return forgetRow(s, &s.data.PluginSettings, pluginID)
	}
	return saveRow(s, &s.data.PluginSettings, pluginID, maps.Clone(values))
}

// PluginGameSettings returns the saved per-game values of a game, if any.
func (s *Store) PluginGameSettings(gameID string) (PluginGameValues, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data.PluginGameSettings[gameID]
	v.Values = maps.Clone(v.Values)
	return v, ok
}

// PluginGameSettingsFor lists the saved per-game values of one plugin's games,
// so they can be applied again when the plugin starts.
func (s *Store) PluginGameSettingsFor(source string) []PluginGameValues {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []PluginGameValues
	for _, v := range s.data.PluginGameSettings {
		if v.Source == source {
			v.Values = maps.Clone(v.Values)
			out = append(out, v)
		}
	}
	return out
}

// SetPluginGameSettings replaces a game's per-game values. Empty values forget
// the game's entry.
func (s *Store) SetPluginGameSettings(gameID string, v PluginGameValues) error {
	if gameID == "" {
		return errors.New("game id is empty")
	}
	if len(v.Values) == 0 {
		return forgetRow(s, &s.data.PluginGameSettings, gameID)
	}
	v.Values = maps.Clone(v.Values)
	return saveRow(s, &s.data.PluginGameSettings, gameID, v)
}

// PrunePlugins forgets the settings of the plugins keep rejects, plugin-wide
// and per-game alike: a plugin that is gone takes its values with it.
func (s *Store) PrunePlugins(keep func(pluginID string) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var undo []func()
	for id := range s.data.PluginSettings {
		if !keep(id) {
			undo = append(undo, dropRow(s.data.PluginSettings, id))
		}
	}
	for id, v := range s.data.PluginGameSettings {
		if !keep(v.Source) {
			undo = append(undo, dropRow(s.data.PluginGameSettings, id))
		}
	}
	if len(undo) == 0 {
		return nil
	}
	return s.saveOr(undo...)
}

// PruneGames forgets the per-game values of one plugin's games that are not in
// keep (Platypus game ids). Call it with a library that was listed in full: a
// game missing from a partial list would lose its values.
func (s *Store) PruneGames(source string, keep map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var undo []func()
	for id, v := range s.data.PluginGameSettings {
		if v.Source == source && !keep[id] {
			undo = append(undo, dropRow(s.data.PluginGameSettings, id))
		}
	}
	if len(undo) == 0 {
		return nil
	}
	return s.saveOr(undo...)
}
