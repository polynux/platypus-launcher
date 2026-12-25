package settings

// Theme is the picked theme's id (issue #93): "" is the built-in default.
func (s *Store) Theme() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.Theme
}

// SetTheme saves the picked theme's id ("" for the default). The app checks
// that the theme exists and can be used before it gets here.
func (s *Store) SetTheme(id string) error {
	return saveField(s, &s.data.Theme, id)
}
