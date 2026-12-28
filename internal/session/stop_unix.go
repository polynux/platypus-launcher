//go:build !windows

package session

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// prepareProcess starts the game in its own process group, so a stop reaches
// everything it spawned.
func prepareProcess(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// The game jobs are Windows-only: Unix stops reach the whole process group or
// the token-tagged tree, so there is no job to track.
func assignGameJob(int)  {}
func waitGameJob(int)    {}
func releaseGameJob(int) {}

// killProcesses signals the session: its process group for a direct launch,
// else the tree below pid; a forced stop also kills anything carrying token.
func killProcesses(pid int, direct bool, token string, force bool) {
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	if direct {
		killGroup(pid, sig)
	} else {
		for _, p := range descendants(pid) {
			_ = syscall.Kill(p, sig)
		}
		_ = syscall.Kill(pid, sig)
	}
	if force && token != "" {
		for _, p := range pidsWithToken(token) {
			_ = syscall.Kill(p, syscall.SIGKILL)
		}
	}
}

// killGroup signals pid's process group, but only when pid leads its own group
// (never Platypus's); otherwise just pid.
func killGroup(pid int, sig syscall.Signal) {
	if pg, err := syscall.Getpgid(pid); err == nil && pg == pid && pg != syscall.Getpgrp() {
		_ = syscall.Kill(-pid, sig)
		return
	}
	_ = syscall.Kill(pid, sig)
}

// parentOf reads /proc/<pid>/stat and returns the parent pid, or 0.
func parentOf(pid int) int {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0
	}
	f := bytes.Fields(b[i+1:])
	if len(f) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(string(f[1]))
	return ppid
}

// descendants returns every process below root, found through parent links.
func descendants(root int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	children := map[int][]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err == nil {
			if pp := parentOf(pid); pp > 0 {
				children[pp] = append(children[pp], pid)
			}
		}
	}
	var out, queue []int
	queue = append(queue, root)
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, c := range children[p] {
			out = append(out, c)
			queue = append(queue, c)
		}
	}
	return out
}

// gameProcesses finds the game in a client run: the processes below run whose
// Windows programs are all in its folder, and those programs' file names.
// Parent links can't tell the game from the client: Wine gives every process
// it starts to the namespace's init. A file name that a running program of the
// client's or of Wine's has too is left out, so that closing by name never
// reaches them.
func gameProcesses(run int, game *ClientGame) (pids []int, programs []string) {
	var theirs []string
	for _, pid := range descendants(run) {
		var names []string
		outside := false
		for _, exe := range windowsPrograms(pid) {
			if strings.HasPrefix(exe, game.Dir+"/") {
				names = append(names, filepath.Base(exe))
				continue
			}
			outside = true
			if clientOrWine(exe, game.ClientDir) {
				theirs = append(theirs, filepath.Base(exe))
			}
		}
		if len(names) > 0 && !outside {
			pids = append(pids, pid)
			programs = append(programs, names...)
		}
	}
	slices.Sort(programs)
	programs = slices.DeleteFunc(slices.Compact(programs), func(name string) bool {
		return slices.ContainsFunc(theirs, func(their string) bool { return strings.EqualFold(their, name) })
	})
	return pids, programs
}

// clientOrWine says whether a program outside the game's folder is the
// client's, or one of Wine's own: in its build (…/x86_64-windows) or in the
// prefix's Windows folder. Any other may be a helper of the game's.
func clientOrWine(exe, clientDir string) bool {
	return strings.HasPrefix(exe, clientDir+"/") || strings.HasSuffix(filepath.Dir(exe), "-windows") ||
		strings.Contains(strings.ToLower(exe), "/drive_c/windows/")
}

// windowsPrograms lists the .exe files pid has in memory: Wine maps the
// program a process runs from its file.
func windowsPrograms(pid int) []string {
	maps, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "maps"))
	if err != nil {
		return nil
	}
	var out []string
	for line := range strings.Lines(string(maps)) {
		// address perms offset dev inode path; only the path holds a slash.
		i := strings.IndexByte(line, '/')
		if i < 0 {
			continue
		}
		path := strings.TrimSuffix(strings.TrimSuffix(line[i:], "\n"), " (deleted)")
		if strings.EqualFold(filepath.Ext(path), ".exe") && !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	return out
}

// pidsWithToken lists the processes whose environment carries this launch's
// session token.
func pidsWithToken(token string) []int {
	needle := []byte(tokenEnv + "=" + token + "\x00")
	self := os.Getpid()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		env, err := os.ReadFile(filepath.Join("/proc", e.Name(), "environ"))
		if err == nil && bytes.Contains(env, needle) {
			out = append(out, pid)
		}
	}
	return out
}
