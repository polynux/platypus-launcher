package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A user.reg as Wine writes it (synthetic: no real prefix's keys): the
// header, the relative-root comment, an option, keys with stamps and #time,
// strings with escapes, a dword, a multi-line hex value, str(2), and a key
// whose name holds escaped backslashes.
const sampleUserReg = `WINE REGISTRY Version 2
;; All keys relative to \\User\\S-1-5-21-0-0-0-1000

#arch=win64

[Control Panel\\Desktop] 1734000000
#time=1db4d0000000000
"FontSmoothing"="2"
"Wallpaper"="C:\\users\\steamuser\\a \"b\".bmp"
"WheelScrollLines"=dword:00000003

[Software\\Wine\\AppDefaults\\UplayWebCore.exe\\DllOverrides] 1734000000
#time=1db4d0000000000
"d3d11"="native"
"Blob"=hex:01,02,03,04,05,06,07,08,09,0a,0b,0c,0d,0e,0f,10,11,12,13,14,15,\
  16,17,18
"dxgi"=""

[Software\\Wine\\Drivers] 1734000000
#time=1db4d0000000000
@="default"
"Path"=str(2):"%SystemRoot%\\system32"
`

func TestRegRoundTrip(t *testing.T) {
	f, err := parseReg(sampleUserReg)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := f.String(); got != sampleUserReg {
		t.Fatalf("round trip changed the file:\n%s", got)
	}
	if len(f.keys) != 3 || f.keys[0].name != `Control Panel\Desktop` {
		t.Fatalf("keys = %+v", f.keys)
	}
	if v := f.get(`control panel\desktop`, "wallpaper"); !strings.Contains(v, `a \"b\".bmp`) {
		t.Errorf("case-insensitive lookup = %q", v)
	}
}

// The stage-1 settings land in the file as Wine writes them: an existing
// value replaced (a multi-line one too), a missing value added to its key,
// a missing key appended; nothing else moves, and a second pass is a no-op.
func TestRegSetOverrides(t *testing.T) {
	f, err := parseReg(sampleUserReg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1734100000, 0)
	settings := []regSetting{
		{`Software\Wine\AppDefaults\UplayWebCore.exe\DllOverrides`, "d3d11", ""},
		{`Software\Wine\AppDefaults\UplayWebCore.exe\DllOverrides`, "blob", ""},
		{`software\wine\appdefaults\uplaywebcore.exe\dlloverrides`, "d3d12", ""},
		{`Software\Wine\AppDefaults\upc.exe\Direct3D`, "renderer", "gdi"},
	}
	for _, s := range settings {
		if !f.set(s, now) {
			t.Errorf("set %+v changed nothing", s)
		}
	}
	want := strings.Replace(sampleUserReg, `"d3d11"="native"
"Blob"=hex:01,02,03,04,05,06,07,08,09,0a,0b,0c,0d,0e,0f,10,11,12,13,14,15,\
  16,17,18
"dxgi"=""
`, `"d3d11"=""
"Blob"=""
"dxgi"=""
"d3d12"=""
`, 1) + `
[Software\\Wine\\AppDefaults\\upc.exe\\Direct3D] 1734100000
#time=1db4d6b064b5000
"renderer"="gdi"
`
	got := f.String()
	if got != want {
		t.Fatalf("edited file:\n%s\nwant:\n%s", got, want)
	}
	if _, err := parseReg(got); err != nil {
		t.Fatalf("the edit doesn't parse back: %v", err)
	}
	for _, s := range settings {
		if f.set(s, now) {
			t.Errorf("second set %+v changed the file", s)
		}
	}
}

// A dropped value leaves the file with all its lines (a multi-line value's
// too), whatever the case of its name; the values after it stay editable, and
// a value or key that isn't there changes nothing.
func TestRegUnset(t *testing.T) {
	f, err := parseReg(sampleUserReg)
	if err != nil {
		t.Fatal(err)
	}
	const key = `Software\Wine\AppDefaults\UplayWebCore.exe\DllOverrides`
	if !f.unset(regName{strings.ToUpper(key), "blob"}) {
		t.Fatal("unset changed nothing")
	}
	f.set(regSetting{key, "dxgi", "builtin"}, time.Unix(1734100000, 0))
	want := strings.Replace(sampleUserReg, `"Blob"=hex:01,02,03,04,05,06,07,08,09,0a,0b,0c,0d,0e,0f,10,11,12,13,14,15,\
  16,17,18
"dxgi"=""
`, `"dxgi"="builtin"
`, 1)
	if got := f.String(); got != want {
		t.Fatalf("edited file:\n%s\nwant:\n%s", got, want)
	}
	for _, n := range []regName{{key, "Blob"}, {`Software\Nothing`, "dxgi"}} {
		if f.unset(n) {
			t.Errorf("unset %+v changed the file", n)
		}
	}
}

// The stage-1 settings, prefix-wide (no game names them): every process
// on DXVK, the CEF subprocess without D3D but with Wine's own dxgi (it was
// disabled before, and an older prefix gets it back), upc.exe on Wine's own
// d3d9/dxgi, both on the GDI renderer. Golden: the file as Wine would read it back, and a
// second pass changes nothing.
func TestStage1SettingsRoundTrip(t *testing.T) {
	f, err := parseReg(sampleUserReg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1734100000, 0)
	for _, s := range stage1Settings() {
		f.set(s, now)
	}
	want := strings.Replace(sampleUserReg, `"d3d11"="native"
"Blob"=hex:01,02,03,04,05,06,07,08,09,0a,0b,0c,0d,0e,0f,10,11,12,13,14,15,\
  16,17,18
"dxgi"=""
`, `"d3d11"=""
"Blob"=hex:01,02,03,04,05,06,07,08,09,0a,0b,0c,0d,0e,0f,10,11,12,13,14,15,\
  16,17,18
"dxgi"="builtin"
"d3d9"=""
"d3d10core"=""
"d3d12"=""
`, 1) + `
[Software\\Wine\\DllOverrides] 1734100000
#time=1db4d6b064b5000
"d3d9"="native,builtin"
"d3d10core"="native,builtin"
"d3d11"="native,builtin"
"dxgi"="native,builtin"

[Software\\Wine\\AppDefaults\\UplayWebCore.exe\\Direct3D] 1734100000
#time=1db4d6b064b5000
"renderer"="gdi"

[Software\\Wine\\AppDefaults\\upc.exe\\DllOverrides] 1734100000
#time=1db4d6b064b5000
"d3d9"="builtin"
"dxgi"="builtin"

[Software\\Wine\\AppDefaults\\upc.exe\\Direct3D] 1734100000
#time=1db4d6b064b5000
"renderer"="gdi"
`
	got := f.String()
	if got != want {
		t.Fatalf("user.reg with the stage-1 settings:\n%s\nwant:\n%s", got, want)
	}
	back, err := parseReg(got)
	if err != nil {
		t.Fatalf("the edit doesn't parse back: %v", err)
	}
	for _, s := range stage1Settings() {
		if back.set(s, now) {
			t.Errorf("second pass changed %+v", s)
		}
	}
}

// Chromium delay-loads dxgi.dll and crashes on purpose when it can't: the
// CEF subprocess must never have it disabled (#217, the hidden client that
// never signed in).
func TestStage1NeverDisablesTheClientsDXGI(t *testing.T) {
	found := false
	for _, s := range stage1Settings() {
		if s.name != "dxgi" || !strings.HasSuffix(s.key, `UplayWebCore.exe\DllOverrides`) {
			continue
		}
		found = true
		if s.value != "builtin" {
			t.Errorf("UplayWebCore.exe dxgi = %q, want Wine's builtin", s.value)
		}
	}
	if !found {
		t.Error("UplayWebCore.exe has no dxgi setting: the prefix-wide DXVK one applies")
	}
}

// DXVK counts as there when system32 and syswow64 hold native d3d DLLs;
// Wine's own builtins or placeholders don't count.
func TestDXVKMissing(t *testing.T) {
	wine := t.TempDir()
	pe := func(stub string) []byte {
		b := make([]byte, 0x80)
		copy(b, "MZ")
		copy(b[0x40:], stub)
		return b
	}
	for _, dir := range []string{"system32", "syswow64"} {
		os.MkdirAll(filepath.Join(wine, "drive_c", "windows", dir), 0o755)
		for _, dll := range dxvkDLLs {
			os.WriteFile(filepath.Join(wine, "drive_c", "windows", dir, dll+".dll"), pe("DXVK"), 0o644)
		}
	}
	if m := dxvkMissing(wine); len(m) != 0 {
		t.Fatalf("missing = %v, want none", m)
	}
	os.WriteFile(filepath.Join(wine, "drive_c", "windows", "system32", "d3d11.dll"), pe("Wine builtin DLL"), 0o644)
	os.WriteFile(filepath.Join(wine, "drive_c", "windows", "syswow64", "dxgi.dll"), pe("Wine placeholder DLL"), 0o644)
	os.Remove(filepath.Join(wine, "drive_c", "windows", "syswow64", "d3d9.dll"))
	if m := dxvkMissing(wine); !slices.Equal(m, []string{"system32/d3d11.dll", "syswow64/d3d9.dll", "syswow64/dxgi.dll"}) {
		t.Fatalf("missing = %v", m)
	}
}

func TestRegRefusesWhatItDoesntKnow(t *testing.T) {
	cases := map[string]string{
		"no header":            "REGEDIT4\n",
		"old header":           "WINE REGISTRY Version 1\n",
		"garbage line":         "WINE REGISTRY Version 2\n[A] 1\nnonsense\n",
		"value outside a key":  "WINE REGISTRY Version 2\n\"a\"=\"b\"\n",
		"unterminated string":  "WINE REGISTRY Version 2\n[A] 1\n\"a\"=\"b\n",
		"text after string":    "WINE REGISTRY Version 2\n[A] 1\n\"a\"=\"b\" x\n",
		"bad dword":            "WINE REGISTRY Version 2\n[A] 1\n\"a\"=dword:12\n",
		"bad hex":              "WINE REGISTRY Version 2\n[A] 1\n\"a\"=hex:zz\n",
		"cut continuation":     "WINE REGISTRY Version 2\n[A] 1\n\"a\"=hex:01,\\\n",
		"bad continuation":     "WINE REGISTRY Version 2\n[A] 1\n\"a\"=hex:01,\\\n  \"b\"=\"c\"\n",
		"carriage returns":     "WINE REGISTRY Version 2\r\n[A] 1\r\n",
		"bad key stamp":        "WINE REGISTRY Version 2\n[A] x\n",
		"unterminated key":     "WINE REGISTRY Version 2\n[A\\] 1\n",
		"unknown value type":   "WINE REGISTRY Version 2\n[A] 1\n\"a\"=qword:1\n",
		"value without equals": "WINE REGISTRY Version 2\n[A] 1\n\"a\" \"b\"\n",
	}
	for name, text := range cases {
		if _, err := parseReg(text); err == nil {
			t.Errorf("%s: parsed, want a refusal", name)
		}
	}
}

// testWinePrefix is a temp Wine prefix with the sample user.reg, and Wine's
// server folder pointed at a temp dir.
func testWinePrefix(t *testing.T) (prefix, serverDir string) {
	t.Helper()
	prefix = t.TempDir()
	if err := os.WriteFile(filepath.Join(prefix, "user.reg"), []byte(sampleUserReg), 0o640); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Setenv(hookWineTmp, tmp)
	var st syscall.Stat_t
	if err := syscall.Stat(prefix, &st); err != nil {
		t.Fatal(err)
	}
	serverDir = fmt.Sprintf("%s/.wine-%d/server-%x-%x", tmp, os.Getuid(), uint64(st.Dev), uint64(st.Ino))
	return prefix, serverDir
}

func TestApplyRegSettings(t *testing.T) {
	prefix, _ := testWinePrefix(t)
	settings := []regSetting{{`Software\Wine\AppDefaults\upc.exe\Direct3D`, "renderer", "gdi"}}
	changed, err := applyRegSettings(prefix, settings)
	if err != nil || !changed {
		t.Fatalf("apply = %v, %v", changed, err)
	}
	path := filepath.Join(prefix, "user.reg")
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "[Software\\\\Wine\\\\AppDefaults\\\\upc.exe\\\\Direct3D] ") || !strings.HasSuffix(string(data), "\"renderer\"=\"gdi\"\n") {
		t.Fatalf("user.reg:\n%s", data)
	}
	if bak, _ := os.ReadFile(path + ".platypus-bak"); string(bak) != sampleUserReg {
		t.Fatal("the backup isn't the file as it was")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want 0640 kept", fi.Mode().Perm())
	}
	if changed, err := applyRegSettings(prefix, settings); err != nil || changed {
		t.Fatalf("second apply = %v, %v, want no change", changed, err)
	}

	// A later edit keeps the first backup: the file as the user had it.
	if changed, err := applyRegSettings(prefix, []regSetting{{`Software\Wine\AppDefaults\upc.exe\Direct3D`, "renderer", "gl"}}); err != nil || !changed {
		t.Fatalf("a later apply = %v, %v, want a change", changed, err)
	}
	if bak, _ := os.ReadFile(path + ".platypus-bak"); string(bak) != sampleUserReg {
		t.Error("a later edit replaced the first backup")
	}

	// A value to drop goes, and only a file that has it is written.
	drop := regName{`Software\Wine\AppDefaults\upc.exe\Direct3D`, "renderer"}
	if changed, err := applyRegSettings(prefix, nil, drop); err != nil || !changed {
		t.Fatalf("dropping a value = %v, %v, want a change", changed, err)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "renderer") {
		t.Fatalf("the dropped value stayed:\n%s", data)
	}
	if changed, err := applyRegSettings(prefix, nil, drop); err != nil || changed {
		t.Fatalf("dropping it again = %v, %v, want no change", changed, err)
	}

	// A file the parser refuses is left alone.
	os.WriteFile(path, []byte("WINE REGISTRY Version 2\nnonsense\n"), 0o640)
	if _, err := applyRegSettings(prefix, settings); err == nil {
		t.Fatal("a malformed user.reg was edited")
	}
	if data, _ := os.ReadFile(path); string(data) != "WINE REGISTRY Version 2\nnonsense\n" {
		t.Fatal("a malformed user.reg changed")
	}
}

// holdWineLock holds the lock file as a running wineserver does, until the
// test ends. The holder is this test binary run as a child: POSIX locks of the
// same process never conflict with its own F_GETLK.
func holdWineLock(t *testing.T, lock string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldWineLock$")
	cmd.Env = append(os.Environ(), "PLATYPUS_TEST_HOLD_LOCK="+lock)
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stdin.Close()
		cmd.Wait()
	})
	if line, _ := bufio.NewReader(stdout).ReadString('\n'); !strings.HasPrefix(line, "locked") {
		t.Fatalf("lock holder said %q", line)
	}
}

// While a wineserver holds its lock for the prefix, nothing is written; a
// stale server folder (no lock held) doesn't block.
func TestApplyRegSettingsWaitsForWineserver(t *testing.T) {
	prefix, serverDir := testWinePrefix(t)
	if err := os.MkdirAll(serverDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(serverDir, "lock")
	os.WriteFile(lock, nil, 0o600)
	settings := []regSetting{{`Software\Wine\AppDefaults\upc.exe\Direct3D`, "renderer", "gdi"}}
	if running, err := wineserverRunning(prefix); err != nil || running {
		t.Fatalf("stale folder = %v, %v, want not running", running, err)
	}

	holdWineLock(t, lock)
	if running, err := wineserverRunning(prefix); err != nil || !running {
		t.Fatalf("held lock = %v, %v, want running", running, err)
	}
	if _, err := applyRegSettings(prefix, settings); err == nil {
		t.Fatal("user.reg was edited while a wineserver ran")
	}
	if data, _ := os.ReadFile(filepath.Join(prefix, "user.reg")); string(data) != sampleUserReg {
		t.Fatal("user.reg changed while a wineserver ran")
	}
}

// Opening the visible client leaves the tray policy alone while a wineserver
// runs for the prefix, which would write its own copy of the registry over the
// edit.
func TestTrayPolicyWaitsForWineserver(t *testing.T) {
	prefix, serverDir := testWinePrefix(t)
	path := filepath.Join(prefix, "user.reg")
	left := sampleUserReg + "\n[" + regEscape(trayPolicy.key) + "] 1734000000\n\"" + trayPolicy.name + "\"=dword:00000001\n"
	if err := os.WriteFile(path, []byte(left), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(serverDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(serverDir, "lock")
	os.WriteFile(lock, nil, 0o600)
	holdWineLock(t, lock)
	if _, err := openSpec(params{"prefix": []byte(strconv.Quote(prefix))}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != left {
		t.Fatalf("user.reg changed while a wineserver ran:\n%s", data)
	}
}

// The helper the plugin looks for is the one plugins/install.sh builds: named
// after its cmd/ folder, for Windows because of its main_windows.go.
func TestHideExeNameIsTheBuiltHelper(t *testing.T) {
	folder, ok := strings.CutSuffix(hideExeName, ".exe")
	if _, err := os.Stat(filepath.Join("cmd", folder, "main_windows.go")); !ok || err != nil {
		t.Fatalf("install.sh builds no %s: %v", hideExeName, err)
	}
}

// TestHelperHoldWineLock is the lock holder above: it takes the write lock
// on byte 0 the way wineserver does and keeps it until stdin closes.
func TestHelperHoldWineLock(t *testing.T) {
	path := os.Getenv("PLATYPUS_TEST_HOLD_LOCK")
	if path == "" {
		t.Skip("helper process only")
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fl := syscall.Flock_t{Type: syscall.F_WRLCK, Start: 0, Len: 1}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &fl); err != nil {
		t.Fatal(err)
	}
	fmt.Println("locked")
	bufio.NewReader(os.Stdin).ReadString('\n')
}
