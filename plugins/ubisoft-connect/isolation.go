package main

import (
	_ "embed"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Stage 1 (protocol 1.26, issue #217, docs/research/ubisoft-light-client.md
// §5-§6): the official client runs hidden (-uplay_silent), in a private
// network namespace the core sets up, with its DevTools on that
// namespace's own loopback (-upc_enable_dev_ui_tools); the plugin drives it
// over the core's page bridge. The DevTools flag is only ever sent inside
// an isolation request: stage1Args and isolation travel together in
// stage1Spec, and the legacy specs never carry either.

// Hidden client, DevTools on the namespace's 127.0.0.1:9222.
var stage1Args = []string{"-uplay_silent", "-upc_enable_dev_ui_tools"}

// upcExeWindows is the real client: UbisoftConnect.exe is a stub that
// starts it and exits, which would end an isolated run at once.
var upcExeWindows = clientDirWindows + `\upc.exe`

const (
	bridgePort   = 9222
	bridgeTarget = "https://connect.cdn.ubisoft.com/overlay/"
	bridgePage   = "https://connect.cdn.ubisoft.com/overlay/platypus/min.html"
)

//go:embed bridge/observer.js
var bridgeObserver string

//go:embed bridge/page.html
var bridgePageHTML string

type isolationSpec struct {
	Network string     `json:"network"`
	Bridge  bridgeSpec `json:"bridge"`
}

type bridgeSpec struct {
	Port     int            `json:"port"`
	Target   string         `json:"target"`
	Observer string         `json:"observer"`
	Page     bridgePageSpec `json:"page"`
}

type bridgePageSpec struct {
	URL  string `json:"url"`
	HTML string `json:"html"`
}

func stage1Isolation() *isolationSpec {
	return &isolationSpec{Network: "private", Bridge: bridgeSpec{
		Port: bridgePort, Target: bridgeTarget, Observer: bridgeObserver,
		Page: bridgePageSpec{URL: bridgePage, HTML: bridgePageHTML},
	}}
}

// Test hooks: the /proc/sys root the user-namespace check reads.
const hookProcSys = "PLATYPUS_UBISOFT_PROC_SYS"

// isolationBlocked says why the core would refuse an isolated run here, or
// "" when it can run: the same conditions as the core's
// client.isolationTool (unshare or pasta missing from PATH) and
// client.isolationBlocked (unprivileged user namespaces off). The core's
// own check stays authoritative; this one only picks the plugin's answer
// before the core sees it (a plugin can't ask the core, see the README).
// No process is started: tools come from PATH, the rest from sysctls.
func isolationBlocked() string {
	for _, tool := range []string{"unshare", "pasta"} {
		if _, err := exec.LookPath(tool); err != nil {
			return tool + " isn't installed"
		}
	}
	root := os.Getenv(hookProcSys)
	if root == "" {
		root = "/proc/sys"
	}
	read := func(name string) string {
		data, err := os.ReadFile(pyJoin(root, name))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(data))
	}
	switch {
	case read("user/max_user_namespaces") == "0":
		return "user namespaces are off (user.max_user_namespaces = 0)"
	case read("kernel/unprivileged_userns_clone") == "0":
		return "unprivileged user namespaces are off (kernel.unprivileged_userns_clone = 0)"
	case read("kernel/apparmor_restrict_unprivileged_userns") == "1":
		return "AppArmor restricts unprivileged user namespaces"
	}
	return ""
}

// upcPath is the real client's Linux path in the prefix, or "".
func upcPath(prefix string) string {
	for _, drive := range drives(prefix) {
		exe := pyJoin(drive, "Program Files (x86)", "Ubisoft", "Ubisoft Game Launcher", "upc.exe")
		if isFile(exe) {
			return exe
		}
	}
	return ""
}

// winePrefixDir is the Wine prefix itself (the folder with user.reg): the
// client prefix, or its pfx/ under Proton's layout.
func winePrefixDir(prefix string) string {
	for _, dir := range []string{prefix, pyJoin(prefix, "pfx")} {
		if isFile(pyJoin(dir, "user.reg")) {
			return dir
		}
	}
	return ""
}

// stage1Why says why this start can't run stage 1 ("" when it can), short
// of the per-start checks (client running, prefix preparation).
func stage1Why(prefix string) string {
	if !negotiated126() {
		return "the core speaks an older protocol than 1.26"
	}
	if why := isolationBlocked(); why != "" {
		return "isolation is unavailable: " + why
	}
	if upcPath(prefix) == "" {
		return "upc.exe isn't in the client folder"
	}
	if winePrefixDir(prefix) == "" {
		return "the client prefix has no user.reg yet"
	}
	return ""
}

// stage1Start says whether this start runs stage 1, readying the prefix
// for it. When it can't, the start keeps today's visible uplay:// command
// with no DevTools flag, and one log line says why.
func stage1Start(prefix, what string) bool {
	why := stage1Why(prefix)
	if why == "" {
		why = prepareStage1(prefix)
	}
	if why != "" {
		logf("info", "stage 1 off for the "+what+" ("+why+"): using Ubisoft Connect's visible client")
		return false
	}
	return true
}

// The per-exe Wine settings (§5 steps 2 and 2b, "Environment split"): the
// CEF subprocess without D3D, upc.exe on the GDI renderer, and each game
// on DXVK. native,builtin rather than native alone: a prefix without DXVK
// falls back to Wine's own d3d instead of failing to load it.
func stage1Settings(prefix string) []regSetting {
	const webCore = `Software\Wine\AppDefaults\UplayWebCore.exe\DllOverrides`
	out := []regSetting{}
	for _, dll := range []string{"d3d11", "dxgi", "d3d9", "d3d10core", "d3d12"} {
		out = append(out, regSetting{webCore, dll, ""})
	}
	out = append(out, regSetting{`Software\Wine\AppDefaults\upc.exe\Direct3D`, "renderer", "gdi"})
	lib := readLibrary(prefix)
	seen := map[string]bool{}
	for _, g := range lib.games {
		exe := lib.exes[g.ID]
		if !g.Installed || exe == "" || seen[strings.ToLower(exe)] || strings.ContainsAny(exe, `\/`) {
			continue
		}
		seen[strings.ToLower(exe)] = true
		for _, dll := range []string{"d3d9", "dxgi", "d3d10core", "d3d11"} {
			out = append(out, regSetting{`Software\Wine\AppDefaults\` + exe + `\DllOverrides`, dll, "native,builtin"})
		}
	}
	return out
}

// wineserverGrace is how long a start waits for a lingering wineserver
// (one that outlives its last client by a few seconds) before it gives up
// on stage 1.
const hookWineserverGrace = "PLATYPUS_UBISOFT_WINESERVER_GRACE"

// prepareStage1 readies the prefix for one stage-1 start, while the client
// isn't running: the per-exe registry settings (required) and the
// realigned libcef (best effort: without it the client only uses more
// memory). It returns why stage 1 can't run this time, or "".
func prepareStage1(prefix string) string {
	if clientRunning(prefix) {
		return "Ubisoft Connect is already running in the prefix"
	}
	wine := winePrefixDir(prefix)
	deadline := time.Now().Add(seconds(envSeconds(hookWineserverGrace, 5)))
	for {
		running, err := wineserverRunning(wine)
		if err != nil {
			return "can't tell whether a wineserver runs: " + err.Error()
		}
		if !running {
			break
		}
		if time.Now().After(deadline) {
			return "a wineserver still runs for the prefix"
		}
		time.Sleep(100 * time.Millisecond)
	}
	if changed, err := applyRegSettings(wine, stage1Settings(prefix)); err != nil {
		return "can't set the client's Wine settings: " + err.Error()
	} else if changed {
		logf("info", "stage 1: client Wine settings written to user.reg")
	}
	// Check again right before touching the DLL: the user may have opened
	// the client since the checks above.
	if running, err := wineserverRunning(wine); err != nil {
		logf("warning", "stage 1: libcef left as is, can't tell whether a wineserver runs: "+err.Error())
		return ""
	} else if running || clientRunning(prefix) {
		logf("warning", "stage 1: libcef left as is, the client's prefix is in use")
		return ""
	}
	dir := pyDir(upcPath(prefix))
	if what, err := prepareLibcef(dir); err != nil {
		logf("warning", "stage 1: libcef not realigned (the client runs with the stock DLL): "+err.Error())
	} else {
		logf("info", "stage 1: "+what)
	}
	return ""
}
