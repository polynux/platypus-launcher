package stores

import (
	"os"
	"testing"
)

// sharedBinDir holds the binaries a test run builds once; TestMain removes it.
var sharedBinDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "platypus-test-bin-")
	if err != nil {
		panic(err)
	}
	sharedBinDir = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
