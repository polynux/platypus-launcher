package main

import (
	"os"
	"os/exec"
	"syscall"
)

// usernsProbe answers AppRun (packaging/AppRun): exit code 0 when a program of
// ours can create a user namespace and holds capabilities in it, which is what
// Chromium's sandbox needs. AppArmor answers per program, and lets a blocked
// one create a namespace without power, so only trying it from here tells.
func usernsProbe(args []string) int {
	if len(args) > 0 {
		return 0 // the child below: it runs, so both steps worked
	}
	cmd := exec.Command("/proc/self/exe", usernsProbeArg, "child")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
		// Needs CAP_SYS_ADMIN in the new user namespace.
		Unshareflags: syscall.CLONE_NEWNET,
	}
	if cmd.Run() != nil {
		return 1
	}
	return 0
}
