//go:build !windows

package app

import (
	"os/exec"
	"syscall"
	"time"
)

// detachProcess puts the installer in its own process group, so a cancel
// reaches everything it spawned and never Platypus.
func detachProcess(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// killProcessTree signals the installer's process group, then kills it after
// a grace period. Only the group leader's group is signaled, never
// Platypus's: the installer always leads its own group (see detachProcess).
func killProcessTree(cmd *exec.Cmd) { killProcessTreeAfter(cmd, clientStopGrace) }

const clientStopGrace = 3 * time.Second

// isolatedStopGrace outlasts the namespace helper's own stop (5 s for the
// client and its wineserver to exit and save the prefix's registry).
const isolatedStopGrace = 8 * time.Second

// killProcessTreeAfter is killProcessTree with its grace before SIGKILL.
func killProcessTreeAfter(cmd *exec.Cmd, grace time.Duration) {
	if cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-pid, 0); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
