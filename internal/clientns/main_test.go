package clientns

import (
	"os"
	"testing"
)

// TestMain lets the test binary stand in for platypus-core's helper and
// for the fake clients the isolation tests run.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		if run, ok := subcommands[os.Args[1]]; ok {
			os.Exit(run(os.Args[2:]))
		}
	}
	os.Exit(m.Run())
}

// subcommands are the test binary's other roles, by first argument.
var subcommands = map[string]func(args []string) int{
	HelperArg: HelperMain,
}
