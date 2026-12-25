//go:build windows

package app

import (
	"os/exec"
	"time"
)

// detachProcess is a no-op on Windows: installers run natively and are
// stopped with Process.Kill (see killProcessTree).
func detachProcess(cmd *exec.Cmd) {}

// killProcessTree kills the installer process. Descendants are best effort:
// the wineserver stop that follows a cancel ends what runs in the prefix.
func killProcessTree(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// killProcessTreeAfter is killProcessTree: Windows has no grace to give.
func killProcessTreeAfter(cmd *exec.Cmd, _ time.Duration) { killProcessTree(cmd) }

const (
	clientStopGrace   = 3 * time.Second
	isolatedStopGrace = 8 * time.Second
)
