package main

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Stage 1 (protocol 1.26, issue #217, docs/research/ubisoft-light-client.md
// §5-§6): the official client runs hidden (-uplay_silent), in a private
// network namespace the core sets up, with its DevTools on that
// namespace's own loopback (-upc_enable_dev_ui_tools); the plugin drives it
// over the core's page bridge. The DevTools flag is only ever sent inside
// an isolation request: stage1Command and stage1Isolation travel together,
// and the legacy specs never carry either.

// Hidden client, DevTools on the namespace's 127.0.0.1:9222.
var stage1Args = []string{"-uplay_silent", "-upc_enable_dev_ui_tools"}

// upcExeWindows is the real client: UbisoftConnect.exe is a stub that
// starts it and exits, which would end an isolated run at once.
var upcExeWindows = clientDirWindows + `\upc.exe`

// hideExeName is the helper every hidden run starts the client through
// (cmd/platypus-hide, issue #236): it keeps the client's windows from
// showing. The plugin ships it next to its own binary.
const hideExeName = "platypus-hide.exe"

// stage1Command is the command of every hidden run.
func stage1Command() (exe string, args []string) {
	return clientDirWindows + `\` + hideExeName, append([]string{upcExeWindows}, stage1Args...)
}

// installHide copies the helper into the client's folder, unless it is there
// already. Nowhere else: the core takes the folder of the program it starts
// for the client's.
func installHide(prefix string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	hide, err := os.ReadFile(filepath.Join(filepath.Dir(self), hideExeName))
	if err != nil {
		return err
	}
	path := pyJoin(pyDir(upcPath(prefix)), hideExeName)
	if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, hide) {
		return nil
	}
	return writeAtomic(path, hide, 0o755)
}

// trayPolicy hides every tray icon of the prefix. The helper sets it while
// Wine's tray starts, then removes it: left by a helper that crashed in
// between, it would hide the visible client's icon.
var trayPolicy = regName{`Software\Microsoft\Windows\CurrentVersion\Policies\Explorer`, "NoTrayItemsDisplay"}

var trayWarned sync.Once

// clearTrayPolicy removes that policy before the visible client starts. A
// client that already runs keeps the prefix's registry to itself: nothing to
// do then. A failure is logged once: the core asks for the client's opening
// each time the plugin card reads its state.
func clearTrayPolicy(prefix string) {
	wine := winePrefixDir(prefix)
	if wine == "" {
		return
	}
	if _, err := applyRegSettings(wine, nil, trayPolicy); err != nil && !errors.Is(err, errWineserver) {
		trayWarned.Do(func() {
			logf("warning", "can't check the prefix for a leftover tray policy, which would hide the client's tray icon: "+err.Error())
		})
	}
}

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
	Wine    string     `json:"wine"`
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

// stage1Isolation is the isolation of every stage-1 run: the private
// network, the page bridge, and plain Wine (no umu or Proton script, whose
// WINEDLLOVERRIDES would beat the prefix's settings below).
func stage1Isolation() *isolationSpec {
	return &isolationSpec{Network: "private", Wine: "plain", Bridge: bridgeSpec{
		Port: bridgePort, Target: bridgeTarget, Observer: bridgeObserver,
		Page: bridgePageSpec{URL: bridgePage, HTML: bridgePageHTML},
	}}
}

// Test hooks: the /proc/sys root the user-namespace check reads.
const hookProcSys = "PLATYPUS_UBISOFT_PROC_SYS"

// isolationBlocked tells the user why the core would refuse an isolated run
// here, or "" when it can run: the same conditions as the core's
// client.isolationTool (unshare or pasta missing from PATH) and
// client.isolationBlocked (unprivileged user namespaces off). The core's
// own check stays authoritative; this one only picks the plugin's answer
// before the core sees it (a plugin can't ask the core, see the README).
// No process is started: tools come from PATH, the rest from sysctls.
func isolationBlocked() string {
	for _, tool := range []string{"unshare", "pasta"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Sprintf(tr("no_tool"), tool)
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
	by := ""
	switch {
	case read("user/max_user_namespaces") == "0":
		by = "user.max_user_namespaces = 0"
	case read("kernel/unprivileged_userns_clone") == "0":
		by = "kernel.unprivileged_userns_clone = 0"
	case read("kernel/apparmor_restrict_unprivileged_userns") == "1":
		by = "AppArmor: kernel.apparmor_restrict_unprivileged_userns = 1"
	default:
		return ""
	}
	return fmt.Sprintf(tr("no_namespaces"), by)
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
	if !negotiatedSince("1.26") {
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
// with no DevTools flag, and one log line says why. A client that still
// runs refuses the start instead (busy): the user has to quit it, or wait.
func stage1Start(prefix, what string) (bool, error) {
	if err := s1Refuse(-32000, what); err != nil {
		return false, err
	}
	why := stage1Why(prefix)
	if why == "" {
		var busy error
		if why, busy = prepareStage1(prefix); busy != nil {
			logf("info", "stage 1: the "+what+" waits for the client to quit ("+why+")")
			return false, busy
		}
	}
	if why != "" {
		logf("info", "stage 1 off for the "+what+" ("+why+"): using Ubisoft Connect's visible client")
		clearTrayPolicy(prefix)
		return false, nil
	}
	return true, nil
}

// hiddenStart is stage1Start for what only the hidden client does: what keeps
// it from running is the user's answer, never the visible client. The caller
// already made sure no hidden run is up (s1Refuse).
func hiddenStart(prefix string) (bool, error) {
	why := ""
	switch {
	case !negotiatedSince("1.26"):
		why = tr("old_core")
	case upcPath(prefix) == "" || winePrefixDir(prefix) == "":
		return false, errorf(-32000, tr("status_not_set_up"))
	default:
		why = isolationBlocked()
	}
	if why == "" {
		var busy error
		if why, busy = prepareStage1(prefix); busy != nil {
			return false, busy
		}
	}
	if why != "" {
		return false, errorf(-32000, fmt.Sprintf(tr("no_hidden_run"), why))
	}
	return true, nil
}

// dxvkDLLs are the d3d DLLs DXVK replaces.
var dxvkDLLs = []string{"d3d9", "d3d10core", "d3d11", "dxgi"}

// The Wine settings (§5 steps 2 and 2b, "Environment split"), prefix-wide
// since the client's backend names no game executables: every process on
// the DXVK DLLs Proton copied into the prefix, except the client itself:
// the CEF subprocess without D3D, and upc.exe on Wine's own d3d9/dxgi, both
// with the GDI renderer. native,builtin rather than native alone: a prefix
// without DXVK falls back to Wine's own d3d instead of failing to load it.
//
// The CEF subprocess keeps Wine's own dxgi: Chromium delay-loads it and
// crashes on purpose when it's missing (HandleDelayLoadFailureCommon), so
// disabling it killed each GPU process, six times over ~20 s, until
// Chromium's last software fallback. A renderer that asked for its GPU
// channel meanwhile retries without a pause, which starves its other tasks:
// the page froze at 100% CPU and the sign-in never came (#217).
func stage1Settings() []regSetting {
	const app = `Software\Wine\AppDefaults\`
	out := []regSetting{}
	for _, dll := range dxvkDLLs {
		out = append(out, regSetting{`Software\Wine\DllOverrides`, dll, "native,builtin"})
	}
	for _, dll := range []string{"d3d11", "d3d9", "d3d10core", "d3d12"} {
		out = append(out, regSetting{app + `UplayWebCore.exe\DllOverrides`, dll, ""})
	}
	out = append(out,
		regSetting{app + `UplayWebCore.exe\DllOverrides`, "dxgi", "builtin"},
		regSetting{app + `UplayWebCore.exe\Direct3D`, "renderer", "gdi"})
	for _, dll := range []string{"d3d9", "dxgi"} {
		out = append(out, regSetting{app + `upc.exe\DllOverrides`, dll, "builtin"})
	}
	return append(out, regSetting{app + `upc.exe\Direct3D`, "renderer", "gdi"})
}

// dxvkMissing lists the DXVK DLLs the Wine prefix lacks, as
// "system32/d3d11.dll": Proton copies them into system32 (64-bit) and
// syswow64 (32-bit) when it sets the prefix up. Wine's own builtin or
// placeholder in their place counts as missing.
func dxvkMissing(wine string) []string {
	var missing []string
	for _, dir := range []string{"system32", "syswow64"} {
		for _, dll := range dxvkDLLs {
			if !nativeDLL(pyJoin(wine, "drive_c", "windows", dir, dll+".dll")) {
				missing = append(missing, dir+"/"+dll+".dll")
			}
		}
	}
	return missing
}

// nativeDLL says whether path is a PE file that isn't one of Wine's own:
// those carry "Wine builtin DLL" or "Wine placeholder DLL" in their DOS
// stub.
func nativeDLL(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 0x80)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	return bytes.HasPrefix(head, []byte("MZ")) && !bytes.Contains(head, []byte("Wine builtin DLL")) &&
		!bytes.Contains(head, []byte("Wine placeholder DLL"))
}

// wineserverGrace is how long a start waits for a lingering wineserver
// (one that outlives its last client by a few seconds) before it gives up
// on stage 1.
const hookWineserverGrace = "PLATYPUS_UBISOFT_WINESERVER_GRACE"

// prepareStage1 readies the prefix for one stage-1 start, while the client
// isn't running: the per-exe registry settings and the helper that hides the
// client's windows (both required), and the realigned libcef (best effort:
// without it the client only uses more memory). It returns why stage 1 can't
// run this time, or "", and the user's message when that is a client still
// running, or its wineserver, whose end takes a moment.
func prepareStage1(prefix string) (why string, busy error) {
	forgetProcesses()
	if clientRunning(prefix) {
		return "Ubisoft Connect is already running in the prefix", errorf(-32000, tr("client_open"))
	}
	wine := winePrefixDir(prefix)
	deadline := time.Now().Add(seconds(envSeconds(hookWineserverGrace, 5)))
	for {
		running, err := wineserverRunning(wine)
		if err != nil {
			return "can't tell whether a wineserver runs: " + err.Error(), nil
		}
		if !running {
			break
		}
		if time.Now().After(deadline) {
			return "a wineserver still runs for the prefix", errorf(-32000, tr("client_finishing"))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if changed, err := applyRegSettings(wine, stage1Settings(), trayPolicy); err != nil {
		return "can't set the client's Wine settings: " + err.Error(), nil
	} else if changed {
		logf("info", "stage 1: client Wine settings written to user.reg")
	}
	if err := installHide(prefix); err != nil {
		return "can't install the helper that hides the client's windows: " + err.Error(), nil
	}
	if missing := dxvkMissing(wine); len(missing) > 0 {
		logf("warning", "stage 1: DXVK isn't in the prefix ("+strings.Join(missing, ", ")+"): games run on Wine's own d3d")
	}
	// Check again right before touching the DLL: the user may have opened
	// the client since the checks above.
	if running, err := wineserverRunning(wine); err != nil {
		logf("warning", "stage 1: libcef left as is, can't tell whether a wineserver runs: "+err.Error())
		return "", nil
	} else if running || clientRunning(prefix) {
		logf("warning", "stage 1: libcef left as is, the client's prefix is in use")
		return "", nil
	}
	dir := pyDir(upcPath(prefix))
	if what, err := prepareLibcef(dir); err != nil {
		logf("warning", "stage 1: libcef not realigned (the client runs with the stock DLL): "+err.Error())
	} else {
		logf("info", "stage 1: "+what)
	}
	return "", nil
}
