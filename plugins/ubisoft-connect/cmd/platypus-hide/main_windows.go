// platypus-hide starts Ubisoft Connect's upc.exe in a hidden run and keeps its
// main window from ever being mapped:
//
//	platypus-hide.exe <C:\path\upc.exe> [client args...]
//
// The client opens that window for a few seconds while it signs in, and again
// for a moment after a game ends, whatever -uplay_silent says. The helper asks
// Wine for every window creation in the prefix (an out-of-context WinEvent
// hook: nothing is loaded into the client or a game). When upc.exe creates its
// main window, still hidden, it adds WS_EX_LAYERED and never sets the layered
// attributes. Wine's X11 and Wayland drivers don't map such a window (Windows
// doesn't draw one either), however often the client shows it, while the
// client goes on as if it were on screen. No other window is touched.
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
	getAncestor                = user32.NewProc("GetAncestor")
	getDesktopWindow           = user32.NewProc("GetDesktopWindow")
	getWindow                  = user32.NewProc("GetWindow")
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
	gwlExStyle        = ^uintptr(19) // -20
	gaParent          = 1
	gwOwner           = 4
	swHide            = 0
	swShowNA          = 8
	qsAllInput        = 0x04FF
	pmRemove          = 1

	processQueryLimitedInformation = 0x1000

	// mainWindowClass, in upc.exe, names the one window: the client's own
	// CEF Views window, the only unowned top-level one of that class there.
	// Its title is still empty when it is created. The client's dialogs have
	// classes of their own (ModalViewClassName, uplay_start,
	// NotificationsViewClassName) and are left alone.
	mainWindowClass = "Chrome_WidgetWin_1"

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

// isMainWindow says whether hwnd is the client's main window.
func isMainWindow(hwnd uintptr) bool {
	var buf [64]uint16
	n, _, _ := getClassName.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if syscall.UTF16ToString(buf[:n]) != mainWindowClass {
		return false
	}
	desktop, _, _ := getDesktopWindow.Call()
	if parent, _, _ := getAncestor.Call(hwnd, gaParent); parent != desktop {
		return false
	}
	if owner, _, _ := getWindow.Call(hwnd, gwOwner); owner != 0 {
		return false
	}
	var pid uint32
	getWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return isClient(imagePath(pid))
}

// handling is the window keepUnmapped works on: Wine delivers other events
// while this thread waits for the client's to answer.
var handling uintptr

// keepUnmapped makes the window layered without attributes. The style is set
// by the window's own thread (Wine sends it there), so it is in place when
// this returns. A window that is already shown, or that got attributes, is
// hidden and shown again, which is when the driver looks at the style.
func keepUnmapped(hwnd uintptr) {
	if hwnd == handling {
		return
	}
	defer func(was uintptr) { handling = was }(handling)
	handling = hwnd
	ex, _, _ := getWindowLong.Call(hwnd, gwlExStyle)
	if ex&wsExLayered != 0 {
		var key, alpha, flags uint32
		if set, _, _ := getLayeredWindowAttributes.Call(hwnd, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&alpha)), uintptr(unsafe.Pointer(&flags))); set == 0 {
			return // already done
		}
		setWindowLong.Call(hwnd, gwlExStyle, ex&^wsExLayered) // drops the attributes
	}
	setWindowLong.Call(hwnd, gwlExStyle, ex|wsExLayered)
	late := ""
	if visible, _, _ := isWindowVisible.Call(hwnd); visible != 0 {
		showWindow.Call(hwnd, swHide)
		showWindow.Call(hwnd, swShowNA)
		late = " (it was already shown)"
	}
	logf("the client's main window %x stays unmapped%s", hwnd, late)
}

// onWinEvent runs on this thread's message loop.
func onWinEvent(_, event, hwnd, object, _, _, _ uintptr) uintptr {
	if hwnd != 0 && int32(object) == 0 && (event == eventObjectCreate || event == eventObjectShow) && isMainWindow(hwnd) {
		keepUnmapped(hwnd)
	}
	return 0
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
		logf("no window hook, the client's window will show: %v", err)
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
				logf("the client exited (%d) and left a program running, whose window may show: %v", code, err)
			} else {
				logf("the client exited (%d) and left a program running; watching it", code)
			}
		}
	}
	os.Exit(int(code))
}
