package settings

// SocialEnabled says whether a plugin's friends list is on. A plugin that
// offers the social capability is on unless the user switched it off.
func (s *Store) SocialEnabled(pluginID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	on, ok := s.data.SocialPlugins[pluginID]
	return !ok || on
}

// SetSocialEnabled saves whether a plugin's friends list is on.
func (s *Store) SetSocialEnabled(pluginID string, enabled bool) error {
	return saveRow(s, &s.data.SocialPlugins, pluginID, enabled)
}

// SocialPlaying says whether friends see the game the user plays on a plugin.
// On unless the user switched it off.
func (s *Store) SocialPlaying(pluginID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	on, ok := s.data.SocialPlaying[pluginID]
	return !ok || on
}

// SetSocialPlaying saves whether friends see the game the user plays on a plugin.
func (s *Store) SetSocialPlaying(pluginID string, show bool) error {
	return saveRow(s, &s.data.SocialPlaying, pluginID, show)
}
