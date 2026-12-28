package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The signin heuristic (no account, no client API): the plugin scans /proc
// for a process naming the client executable (UbisoftConnect.exe / upc.exe)
// whose WINEPREFIX is this prefix (or whose command line holds it when no
// environ is visible; other users' processes never count; rescanned at most
// every 2 s).

// proc is one process seen in /proc: its pid, its WINEPREFIX (hasPrefix false
// when its environ isn't visible or has none), the lower-cased basenames of
// its command-line parts, and the parts.
type proc struct {
	pid        string
	wineprefix string
	hasPrefix  bool
	basenames  map[string]bool
	parts      []string
}

const procCacheSeconds = 2.0

var (
	procMu    sync.Mutex
	procAt    time.Time
	procCache []proc
)

// scanProcesses is one /proc pass (cached for procCacheSeconds). Only the
// user's own processes count.
func scanProcesses() []proc {
	now := time.Now()
	procMu.Lock()
	if !procAt.IsZero() && now.Sub(procAt).Seconds() < procCacheSeconds {
		procs := procCache
		procMu.Unlock()
		return procs
	}
	procMu.Unlock()
	var procs []proc
	for _, pid := range listDir("/proc") {
		if pid == "" || strings.Trim(pid, "0123456789") != "" {
			continue
		}
		base := "/proc/" + pid
		fi, err := os.Stat(base)
		if err != nil || !ownedByMe(fi) {
			continue
		}
		cmdline, err := os.ReadFile(base + "/cmdline")
		if err != nil {
			continue
		}
		p := proc{pid: pid}
		for _, part := range bytes.Split(cmdline, []byte{0}) {
			if len(part) > 0 {
				p.parts = append(p.parts, decodeUTF8(part))
			}
		}
		if env, err := os.ReadFile(base + "/environ"); err == nil {
			for _, v := range bytes.Split(env, []byte{0}) {
				if value, ok := bytes.CutPrefix(v, []byte("WINEPREFIX=")); ok {
					p.wineprefix, p.hasPrefix = decodeUTF8(value), true
					break
				}
			}
		}
		p.basenames = map[string]bool{}
		for _, text := range p.parts {
			if name := strings.ToLower(pyBase(strings.ReplaceAll(text, `\`, "/"))); name != "" {
				p.basenames[name] = true
			}
		}
		procs = append(procs, p)
	}
	procMu.Lock()
	procAt, procCache = now, procs
	procMu.Unlock()
	return procs
}

// forgetProcesses makes the next scan a fresh one: a start must not be
// refused for a client that quit a moment ago.
func forgetProcesses() {
	procMu.Lock()
	procAt = time.Time{}
	procMu.Unlock()
}

// prefixForms is every path a process's WINEPREFIX may name this prefix
// by: the prefix and its pfx/ (umu and Proton run Wine there; in a
// Platypus-made prefix pfx is a symlink to the prefix itself), lexically
// and with symlinks resolved (umu resolves them).
func prefixForms(prefix string) map[string]bool {
	forms := map[string]bool{}
	for _, p := range []string{prefix, pyJoin(prefix, "pfx")} {
		forms[normPath(p)] = true
		if real, err := filepath.EvalSymlinks(p); err == nil {
			forms[normPath(real)] = true
		}
	}
	return forms
}

// procInPrefix reports whether a process naming one of names runs in this
// prefix: its WINEPREFIX names it (prefixForms), or (no environ visible)
// its command line holds the prefix path.
func procInPrefix(procs []proc, prefix string, names map[string]bool) bool {
	want := prefixForms(prefix)
	for _, p := range procs {
		named := false
		for name := range p.basenames {
			if names[name] {
				named = true
				break
			}
		}
		if !named {
			continue
		}
		if p.runsIn(prefix, want) {
			return true
		}
	}
	return false
}

// runsIn is procInPrefix for one process, whatever it runs; want is the
// prefix's prefixForms.
func (p proc) runsIn(prefix string, want map[string]bool) bool {
	if p.hasPrefix {
		if want[normPath(p.wineprefix)] {
			return true
		}
		real, err := filepath.EvalSymlinks(p.wineprefix)
		return err == nil && want[normPath(real)]
	}
	for _, part := range p.parts {
		if strings.Contains(part, prefix) {
			return true
		}
	}
	return false
}

// normPath is os.path.normpath on POSIX: "." and ".." resolved lexically,
// repeated slashes collapsed, exactly two leading slashes kept.
func normPath(path string) string {
	if path == "" {
		return "."
	}
	lead := ""
	if strings.HasPrefix(path, "/") {
		lead = "/"
		if strings.HasPrefix(path, "//") && !strings.HasPrefix(path, "///") {
			lead = "//"
		}
	}
	var parts []string
	for _, part := range strings.Split(path, "/") {
		switch {
		case part == "" || part == ".":
		case part != ".." || (lead == "" && len(parts) == 0) || (len(parts) > 0 && parts[len(parts)-1] == ".."):
			parts = append(parts, part)
		case len(parts) > 0:
			parts = parts[:len(parts)-1]
		}
	}
	out := lead + strings.Join(parts, "/")
	if out == "" {
		return "."
	}
	return out
}

// clientRunning reports whether the store client runs in this prefix.
func clientRunning(prefix string) bool {
	return procInPrefix(scanProcesses(), prefix, clientNamesLower)
}

// programIn is the pid of a process of this prefix that runs a Windows program
// from dir (a resolved folder), or "": known, while it still does, else one of
// the last scan's.
func programIn(prefix, dir, known string) string {
	if dir == "" || known != "" && runsFrom(known, dir) {
		return known
	}
	want := prefixForms(prefix)
	for _, p := range scanProcesses() {
		if p.runsIn(prefix, want) && runsFrom(p.pid, dir) {
			return p.pid
		}
	}
	return ""
}

// runsFrom says whether the .exe files pid has in memory (Wine maps the
// program a process runs from its file) are all in dir. The core's stop tells
// the game by the same rule (internal/session, gameProcesses): Wine's own
// programs and the client's are elsewhere.
func runsFrom(pid, dir string) bool {
	maps, err := os.ReadFile("/proc/" + pid + "/maps")
	if err != nil {
		return false
	}
	found := false
	for line := range strings.Lines(string(maps)) {
		// address perms offset dev inode path; only the path holds a slash.
		i := strings.IndexByte(line, '/')
		if i < 0 {
			continue
		}
		path := strings.TrimSuffix(strings.TrimSuffix(line[i:], "\n"), " (deleted)")
		if !strings.EqualFold(filepath.Ext(path), ".exe") {
			continue
		}
		if !strings.HasPrefix(path, dir+"/") {
			return false
		}
		found = true
	}
	return found
}

// gameRunning reports whether the game's own process runs in this prefix.
func gameRunning(prefix, exe string) bool {
	if exe == "" {
		return false
	}
	return procInPrefix(scanProcesses(), prefix, map[string]bool{strings.ToLower(exe): true})
}
