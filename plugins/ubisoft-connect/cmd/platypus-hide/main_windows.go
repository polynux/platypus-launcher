// platypus-hide starts Ubisoft Connect's upc.exe in a hidden run and keeps its
// windows from being mapped:
//
//	platypus-hide.exe <C:\path\upc.exe> [client args...]
//
// The client opens its main window for a few seconds while it signs in, and
// again for a moment after a game ends, whatever -uplay_silent says, and a
// window of its own while it installs a game. Nobody needs any of them: the
// plugin drives a hidden client over its page bridge. The helper asks Wine for
// every window creation in the prefix (an out-of-context WinEvent hook: nothing
// is loaded into the client or a game). When upc.exe creates a top-level
// window, still hidden, it adds WS_EX_LAYERED and never sets the layered
// attributes. Wine's X11 and Wayland drivers don't map such a window (Windows
// doesn't draw one either), however often the client shows it, while the
// client goes on as if it were on screen. The windows the client makes layered
// itself need more (seal). Other programs' windows, games' among them, are not
// touched.
//
// It exits with the client's code, as if the client had been started directly.
package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")

	setWinEventHook            = user32.NewProc("SetWinEventHook")
	getWindowThreadProcessID   = user32.NewProc("GetWindowThreadProcessId")
	getClassName               = user32.NewProc("GetClassNameW")
	getWindowLong              = user32.NewProc("GetWindowLongW")
	setWindowLong              = user32.NewProc("SetWindowLongW")
	getLayeredWindowAttributes = user32.NewProc("GetLayeredWindowAttributes")
	setLayeredWindowAttributes = user32.NewProc("SetLayeredWindowAttributes")
	getAncestor                = user32.NewProc("GetAncestor")
	getDesktopWindow           = user32.NewProc("GetDesktopWindow")
	isWindowVisible            = user32.NewProc("IsWindowVisible")
	showWindow                 = user32.NewProc("ShowWindow")
	findWindow                 = user32.NewProc("FindWindowW")
	msgWait                    = user32.NewProc("MsgWaitForMultipleObjects")
	peekMessage                = user32.NewProc("PeekMessageW")
	dispatchMessage            = user32.NewProc("DispatchMessageW")
	queryFullProcessImageName  = kernel32.NewProc("QueryFullProcessImageNameW")
	createJobObject            = kernel32.NewProc("CreateJobObjectW")
	setInformationJobObject    = kernel32.NewProc("SetInformationJobObject")
	assignProcessToJobObject   = kernel32.NewProc("AssignProcessToJobObject")
	regCreateKeyEx             = advapi32.NewProc("RegCreateKeyExW")
	regSetValueEx              = advapi32.NewProc("RegSetValueExW")
	regDeleteValue             = advapi32.NewProc("RegDeleteValueW")
)

const (
	eventObjectCreate = 0x8000
	eventObjectShow   = 0x8002
	wsExLayered       = 0x00080000
	lwaAlpha          = 2
	gwlExStyle        = ^uintptr(19) // -20
	gaParent          = 1
	swHide            = 0
	swShowNA          = 8
	qsAllInput        = 0x04FF
	pmRemove          = 1

	processQueryLimitedInformation = 0x1000

	// watchArg runs the hook alone, for a client that exited and left a
	// program of its own (its updater, itself again).
	watchArg = "-watch"
)

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "platypus-hide: "+format+"\n", args...)
}

func utf16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

// imagePath is the Windows path of a process's program, or "".
func imagePath(pid uint32) string {
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, pid)
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(h)
	var buf [1024]uint16
	n := uint32(len(buf))
	if ok, _, _ := queryFullProcessImageName.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

// className tells the client's windows apart in the log: their titles are still
// empty when they are created.
func className(hwnd uintptr) string {
	var buf [64]uint16
	n, _, _ := getClassName.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return syscall.UTF16ToString(buf[:n])
}

// isClientWindow says whether hwnd is a top-level window of the client's, owned
// or not: its main window, its dialogs, its notifications.
func isClientWindow(hwnd uintptr) bool {
	desktop, _, _ := getDesktopWindow.Call()
	if parent, _, _ := getAncestor.Call(hwnd, gaParent); parent != desktop {
		return false
	}
	var pid uint32
	getWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return isClient(imagePath(pid))
}

// handling is the window keepUnmapped works on: Wine delivers other events
// while this thread waits for the client's to answer.
var handling uintptr

// sealKey is the colour key of the attributes the helper gives a window (it is
// not used as one: only LWA_ALPHA is set), to tell them from the client's own.
const sealKey = 0x00504C54

// styled holds the windows this process made layered itself.
var styled = map[uintptr]bool{}

// seal keeps a window the client made layered itself (its install and launch
// windows) from being mapped by its first UpdateLayeredWindow: that call fails
// for a window that has layered attributes, so the helper sets them, fully
// transparent. Wine's drivers only note attributes set by the window's own
// process, and go on waiting for them. Taking the style off and on first drops
// what the client drew before. False means the window is gone.
func seal(hwnd, ex uintptr) bool {
	setWindowLong.Call(hwnd, gwlExStyle, ex&^wsExLayered)
	setWindowLong.Call(hwnd, gwlExStyle, ex|wsExLayered)
	ok, _, _ := setLayeredWindowAttributes.Call(hwnd, sealKey, 0, lwaAlpha)
	return ok != 0
}

// keepUnmapped keeps a window of the client's from being mapped, once: when it
// is created, or when it is shown if its creation was missed or the client
// changed its attributes since. A plain window becomes layered without
// attributes, one the client made layered is sealed. The style is set by the
// window's own thread (Wine sends it there), so it is in place when this
// returns. A window that is already shown is hidden and shown again, which is
// when the driver looks at the style.
func keepUnmapped(hwnd uintptr, created bool) {
	if hwnd == handling {
		return
	}
	defer func(was uintptr) { handling = was }(handling)
	handling = hwnd
	if created {
		delete(styled, hwnd) // an earlier window had the same handle
	}
	ex, _, _ := getWindowLong.Call(hwnd, gwlExStyle)
	own, how := ex&wsExLayered != 0, ""
	if own {
		var key, alpha, flags uint32
		set, _, _ := getLayeredWindowAttributes.Call(hwnd, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&alpha)), uintptr(unsafe.Pointer(&flags)))
		if set == 0 && styled[hwnd] || set != 0 && key == sealKey {
			return // already done
		}
		if !seal(hwnd, ex) {
			return // closed before its thread answered
		}
		how = ", its own layered style sealed"
	} else {
		setWindowLong.Call(hwnd, gwlExStyle, ex|wsExLayered)
		if ex, _, _ := getWindowLong.Call(hwnd, gwlExStyle); ex&wsExLayered == 0 {
			return // closed too
		}
		styled[hwnd] = true
	}
	if visible, _, _ := isWindowVisible.Call(hwnd); visible != 0 {
		showWindow.Call(hwnd, swHide)
		if own {
			seal(hwnd, ex) // the first one doesn't take on a mapped window
		}
		showWindow.Call(hwnd, swShowNA)
		how += " (it was already shown)"
	}
	logf("the client's window %x (%s) stays unmapped%s", hwnd, className(hwnd), how)
}

// onWinEvent runs on this thread's message loop.
func onWinEvent(_, event, hwnd, object, _, _, _ uintptr) uintptr {
	if hwnd != 0 && int32(object) == 0 && (event == eventObjectCreate || event == eventObjectShow) && isClientWindow(hwnd) {
		keepUnmapped(hwnd, event == eventObjectCreate)
		noteShown(hwnd, event == eventObjectShow)
	}
	return 0
}

// asked holds the windows the client asked to show, logged once each: a
// question it asks in one (uplay_start, a dialog) goes unseen, and the log is
// then the only trace that it was shown at all.
var asked = map[uintptr]bool{}

func noteShown(hwnd uintptr, shown bool) {
	if !shown {
		delete(asked, hwnd) // a new window with an old handle
		return
	}
	if !asked[hwnd] {
		asked[hwnd] = true
		logf("the client asked to show its window %x (%s)", hwnd, className(hwnd))
	}
}

// trayPolicy keeps the client's tray icon away: Wine's explorer reads the
// policy once, when it starts with the prefix's desktop. The value is there
// only until then, so the visible client keeps its icon.
type trayPolicy struct{ key syscall.Handle }

const trayValue = "NoTrayItemsDisplay"

func trayWindow() uintptr {
	h, _, _ := findWindow.Call(uintptr(unsafe.Pointer(utf16("Shell_TrayWnd"))), 0)
	return h
}

func (t *trayPolicy) set() {
	var key syscall.Handle
	if r, _, _ := regCreateKeyEx.Call(uintptr(syscall.HKEY_CURRENT_USER), uintptr(unsafe.Pointer(utf16(`Software\Microsoft\Windows\CurrentVersion\Policies\Explorer`))),
		0, 0, 0, uintptr(syscall.KEY_READ|syscall.KEY_WRITE), 0, uintptr(unsafe.Pointer(&key)), 0); r != 0 {
		logf("no tray policy, the client's tray icon may show: %v", syscall.Errno(r))
		return
	}
	one := uint32(1)
	regSetValueEx.Call(uintptr(key), uintptr(unsafe.Pointer(utf16(trayValue))), 0, syscall.REG_DWORD, uintptr(unsafe.Pointer(&one)), 4)
	t.key = key
}

func (t *trayPolicy) clear() {
	if t.key != 0 {
		regDeleteValue.Call(uintptr(t.key), uintptr(unsafe.Pointer(utf16(trayValue))))
		syscall.RegCloseKey(t.key)
		t.key = 0
	}
}

// pump runs the hook until the process handle is signaled (or, with none,
// until every returns true, asked twice a second).
func pump(process syscall.Handle, every func() bool) {
	var msg [16]uintptr
	for {
		n := uintptr(0)
		if process != 0 {
			n = 1
		}
		timeout := uintptr(syscall.INFINITE)
		if every != nil {
			timeout = 500
		}
		r, _, _ := msgWait.Call(n, uintptr(unsafe.Pointer(&process)), 0, timeout, qsAllInput)
		if n == 1 && uint32(r) == syscall.WAIT_OBJECT_0 {
			return
		}
		for {
			if got, _, _ := peekMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, pmRemove); got == 0 {
				break
			}
			dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		}
		if every != nil && every() {
			if process == 0 {
				return
			}
			every = nil
		}
	}
}

// jobLimits is JOBOBJECT_EXTENDED_LIMIT_INFORMATION. pad is the 4 bytes C
// adds on 32-bit, where Go aligns 64-bit fields to 4.
type jobLimits struct {
	processTime, jobTime int64
	flags                uint32
	minSet, maxSet       uintptr
	activeProcesses      uint32
	affinity             uintptr
	priority, scheduling uint32
	pad                  [unsafe.Sizeof(uintptr(0)) % 8]byte
	io                   [6]uint64
	memory               [4]uintptr
}

// endWithUs makes the client end when this process does. The core stops a run
// with a signal to the process it started, which is this one: Wine gives the
// client a session of its own. What the client starts (its web processes, its
// updater, games) stays out of the job.
func endWithUs(process syscall.Handle) error {
	const (
		extendedLimitInformation = 9
		silentBreakawayOK        = 0x1000
		killOnJobClose           = 0x2000
	)
	job, _, err := createJobObject.Call(0, 0) // closed by our exit
	if job == 0 {
		return err
	}
	limits := jobLimits{flags: silentBreakawayOK | killOnJobClose}
	if ok, _, err := setInformationJobObject.Call(job, extendedLimitInformation, uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits)); ok == 0 {
		return err
	}
	if ok, _, err := assignProcessToJobObject.Call(job, uintptr(process)); ok == 0 {
		return err
	}
	return nil
}

// clientLeft says whether a program of the client's still runs.
func clientLeft() bool {
	self := imagePath(uint32(os.Getpid()))
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(snap)
	var e syscall.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = syscall.Process32First(snap, &e); err == nil; err = syscall.Process32Next(snap, &e) {
		if isClientLeftover(imagePath(e.ProcessID), self) {
			return true
		}
	}
	return false
}

func main() {
	if len(os.Args) < 2 {
		logf("usage: platypus-hide.exe <client.exe> [args...]")
		os.Exit(2)
	}
	runtime.LockOSThread() // the hook's events come to the thread that set it
	watch := os.Args[1] == watchArg
	var tray trayPolicy
	if !watch {
		tray.set() // before any window call: the first one starts explorer
	}
	if hook, _, err := setWinEventHook.Call(eventObjectCreate, eventObjectShow, 0, syscall.NewCallback(onWinEvent), 0, 0, 0); hook == 0 {
		logf("no window hook, the client's windows will show: %v", err)
	}
	if watch {
		pump(0, func() bool { return !clientLeft() })
		return
	}

	exe := os.Args[1]
	files := []uintptr{os.Stdin.Fd(), os.Stdout.Fd(), os.Stderr.Fd()}
	_, handle, err := syscall.StartProcess(exe, os.Args[1:], &syscall.ProcAttr{Dir: exe[:strings.LastIndexAny(exe, "\\/")+1], Env: os.Environ(), Files: files})
	if err != nil {
		tray.clear()
		logf("%s: %v", exe, err)
		os.Exit(1)
	}
	process := syscall.Handle(handle)
	if err := endWithUs(process); err != nil {
		logf("a stop won't end the client at once: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	pump(process, func() bool {
		if trayWindow() == 0 && time.Now().Before(deadline) {
			return false
		}
		tray.clear()
		return true
	})
	tray.clear()
	var code uint32
	if err := syscall.GetExitCodeProcess(process, &code); err != nil {
		code = 1
	}
	if clientLeft() {
		if self, err := os.Executable(); err == nil {
			if _, _, err = syscall.StartProcess(self, []string{self, watchArg}, &syscall.ProcAttr{Env: os.Environ(), Files: files}); err != nil {
				logf("the client exited (%d) and left a program running, whose windows may show: %v", code, err)
			} else {
				logf("the client exited (%d) and left a program running; watching it", code)
			}
		}
	}
	os.Exit(int(code))
}
