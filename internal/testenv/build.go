package testenv

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sync"
	"testing"
)

// startEnv is the environment before any test changes it. A build under a
// test's own HOME would start with an empty Go cache: about 8 s instead of
// 0.4 s, and read-only module files in a folder the test must delete.
var startEnv = os.Environ()

// goProgram is go as found then: a test may change PATH too.
var goProgram, goErr = exec.LookPath("go")

var built struct {
	sync.Mutex
	dir      string
	programs map[string]func() (string, error)
}

// Build compiles the Go program pkg once per test run and returns its path.
// Tests share the file: copy it, don't change it. The package's TestMain must
// call RunTests.
func Build(t testing.TB, pkg string) string {
	t.Helper()
	built.Lock()
	program := built.programs[pkg]
	if program == nil {
		if built.dir == "" {
			dir, err := os.MkdirTemp("", "platypus-test-bin-")
			if err != nil {
				built.Unlock()
				t.Fatal(err)
			}
			built.dir, built.programs = dir, map[string]func() (string, error){}
		}
		// A folder each, so one can be put on PATH alone.
		out := filepath.Join(built.dir, fmt.Sprint(len(built.programs)), path.Base(pkg))
		program = sync.OnceValues(func() (string, error) {
			if goErr != nil {
				return "", goErr
			}
			cmd := exec.Command(goProgram, "build", "-o", out, pkg)
			cmd.Env = startEnv
			if text, err := cmd.CombinedOutput(); err != nil {
				return "", fmt.Errorf("build %s: %w: %s", pkg, err, text)
			}
			return out, nil
		})
		built.programs[pkg] = program
	}
	built.Unlock()
	file, err := program()
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// RunTests runs a package's tests, then deletes the programs Build made. It
// returns the exit code.
func RunTests(m *testing.M) int {
	defer func() {
		if built.dir != "" {
			os.RemoveAll(built.dir)
		}
	}()
	return m.Run()
}
