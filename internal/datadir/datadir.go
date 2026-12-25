// Package datadir names Platypus's data folder, ~/.local/share/platypus.
// It is a leaf package so the settings, runner and session packages agree on
// one answer.
package datadir

import "path/filepath"

// Path is the data folder of the user whose home is home.
func Path(home string) string {
	return filepath.Join(home, ".local/share", "platypus")
}
