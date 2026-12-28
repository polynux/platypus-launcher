//go:build !windows

package session

import (
	"fmt"
	"os"
	"testing"

	"platypus/internal/datadir"
)

// TestMain fails the run when a test writes to the default data folder, the
// user's own (a Tracker without SetLogDir logs there). HOME is an empty folder
// here, so a test that forgets writes nothing real.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "platypus-session-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", home)
	code := m.Run()
	if _, err := os.Stat(datadir.Path(home)); err == nil {
		fmt.Fprintln(os.Stderr, "a test wrote to the default data folder: give its Tracker a SetLogDir(t.TempDir())")
		code = 1
	}
	os.RemoveAll(home)
	os.Exit(code)
}
