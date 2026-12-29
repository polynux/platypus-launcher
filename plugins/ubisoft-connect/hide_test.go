// The helper that keeps the hidden client's windows unmapped (issue #236):
// installed next to upc.exe, and the way every hidden run starts. A file
// stands in for it: nothing here runs Wine.
package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"platypus/internal/plugtest"
)

// shippedHelper is the helper in the installed plugin's bin/.
func shippedHelper(sess *plugtest.Session) string {
	return filepath.Join(filepath.Dir(filepath.Dir(sess.Log)), "plugins", id, "bin", "platypus-hide.exe")
}

// installedHelper is the helper in the client's folder.
func installedHelper(prefix string) string {
	return filepath.Join(prefix, "drive_c", "Program Files (x86)", "Ubisoft", "Ubisoft Game Launcher", "platypus-hide.exe")
}

// plantHelper ships a stand-in for the helper, as plugins/install.sh ships the
// real one.
func plantHelper(t *testing.T, sess *plugtest.Session, body string) {
	t.Helper()
	if err := os.WriteFile(shippedHelper(sess), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

type runSpec struct {
	Exe       string          `json:"exe"`
	Args      []string        `json:"args"`
	Isolation json.RawMessage `json:"isolation"`
}

// A hidden start copies the helper next to upc.exe, and again only when it
// isn't the one the plugin ships. The hidden commands go through it, the
// visible client's never do.
func TestHiddenRunsGoThroughTheHelper(t *testing.T) {
	sess, _, prefix := stage1Start(t, nil)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	launch := func() os.FileInfo {
		t.Helper()
		var spec runSpec
		call(t, sess, "game.launchSpec", map[string]any{"id": "635"}, &spec)
		if spec.Exe != hideExe || !slices.Equal(spec.Args, hiddenArgs) || spec.Isolation == nil {
			t.Fatalf("launch spec = %+v, want %s with %v", spec, hideExe, hiddenArgs)
		}
		fi, err := os.Stat(installedHelper(prefix))
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	first := launch()
	if got, _ := os.ReadFile(installedHelper(prefix)); string(got) != "the helper" {
		t.Fatalf("installed helper = %q, want the plugin's", got)
	}
	if !os.SameFile(first, launch()) {
		t.Error("the same helper was installed again")
	}
	plantHelper(t, sess, "a newer helper")
	launch()
	if got, _ := os.ReadFile(installedHelper(prefix)); string(got) != "a newer helper" {
		t.Errorf("installed helper = %q, want the newer one", got)
	}
	noHelperLeftovers(t, prefix)

	var preview, open runSpec
	call(t, sess, "game.launchSpec", map[string]any{"id": "635", "preview": true}, &preview)
	if preview.Exe != upcExe || !slices.Equal(preview.Args, stage1Args[:1]) {
		t.Errorf("preview = %+v, want upc.exe itself", preview)
	}
	call(t, sess, "client.openSpec", map[string]any{"prefix": prefix}, &open)
	if open.Exe != upcExe || len(open.Args) != 0 {
		t.Errorf("open spec = %+v, want upc.exe itself", open)
	}
}

// noHelperLeftovers checks an install left nothing beside the helper.
func noHelperLeftovers(t *testing.T, prefix string) {
	t.Helper()
	if left, _ := filepath.Glob(installedHelper(prefix) + ".*"); len(left) != 0 {
		t.Errorf("the helper's install left %v", left)
	}
}

// Without the helper the client's windows would show: stage 1 is off, with the
// reason in the log, and a refresh, which has no visible way, is refused.
func TestStage1OffWithoutTheHelper(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, sess *plugtest.Session, prefix string){
		"not shipped": func(t *testing.T, sess *plugtest.Session, _ string) {
			if err := os.Remove(shippedHelper(sess)); err != nil {
				t.Fatal(err)
			}
		},
		"can't be written": func(t *testing.T, _ *plugtest.Session, prefix string) {
			if err := os.MkdirAll(installedHelper(prefix), 0o755); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			sess, fc, prefix := stage1Start(t, nil)
			spoil(t, sess, prefix)
			refreshRefused(t, sess, prefix, -32000, "platypus-hide.exe")
			var ans struct {
				ClientRun runSpec `json:"clientRun"`
			}
			call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "no-helper"}, &ans)
			if run := ans.ClientRun; !slices.Equal(run.Args, []string{"uplay://install/635"}) || run.Isolation != nil {
				t.Fatalf("game.install = %+v, want the visible uplay:// command", run)
			}
			call(t, sess, "job.cancel", map[string]any{"jobId": "no-helper"}, nil)
			waitFor(t, "the reason in the log", 5*time.Second, func() bool {
				return slices.ContainsFunc(fc.logs(), func(l string) bool {
					return strings.Contains(l, "stage 1 off") && strings.Contains(l, "platypus-hide.exe")
				})
			})
			noHelperLeftovers(t, prefix)
		})
	}
}

const (
	trayKey  = "\n[Software\\\\Microsoft\\\\Windows\\\\CurrentVersion\\\\Policies\\\\Explorer] 1734000000\n"
	trayLeft = stage1UserReg + trayKey + "\"NoTrayItemsDisplay\"=dword:00000001\n\"Other\"=dword:00000001\n"
)

func writeUserReg(t *testing.T, prefix, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(prefix, "user.reg"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readUserReg(t *testing.T, prefix string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(prefix, "user.reg"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A helper that crashed as it started leaves the policy that hides tray icons
// in the prefix: whatever starts the client next, visible or hidden, removes
// it first, and nothing else.
func TestTrayPolicyCleared(t *testing.T) {
	noNamespaces := t.TempDir()
	os.MkdirAll(filepath.Join(noNamespaces, "user"), 0o755)
	os.WriteFile(filepath.Join(noNamespaces, "user", "max_user_namespaces"), []byte("0\n"), 0o644)
	visible := map[string]string{"PLATYPUS_UBISOFT_PROC_SYS": noNamespaces}
	for _, tc := range []struct {
		name, method string
		params       map[string]any
		env          map[string]string
	}{
		{"open", "client.openSpec", nil, nil},
		{"hidden launch", "game.launchSpec", map[string]any{"id": "635"}, nil},
		{"visible launch", "game.launchSpec", map[string]any{"id": "635"}, visible},
		{"visible install", "game.install", map[string]any{"id": "635", "jobId": "tray"}, visible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, _, prefix := stage1Start(t, tc.env)
			plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
			writeUserReg(t, prefix, trayLeft)
			call(t, sess, tc.method, tc.params, nil)
			got := readUserReg(t, prefix)
			if want := stage1UserReg + trayKey + "\"Other\"=dword:00000001\n"; !strings.HasPrefix(got, want) {
				t.Errorf("user.reg:\n%s\nwant it to start with:\n%s", got, want)
			}
		})
	}
}

// What only asks leaves the prefix as it is: a preview, and the client's
// opening (the plugin card asks for it each time it is drawn) while a hidden
// start waits for its run.
func TestTrayPolicyLeftAlone(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	open := func() { t.Helper(); call(t, sess, "client.openSpec", map[string]any{"prefix": prefix}, nil) }
	unchanged := func(when string) {
		t.Helper()
		if got := readUserReg(t, prefix); got != trayLeft {
			t.Errorf("%s changed user.reg:\n%s", when, got)
		}
	}
	writeUserReg(t, prefix, trayLeft)
	call(t, sess, "game.launchSpec", map[string]any{"id": "635", "preview": true}, nil)
	unchanged("the preview")

	call(t, sess, "game.launchSpec", map[string]any{"id": "635"}, nil)
	writeUserReg(t, prefix, trayLeft)
	open()
	unchanged("an opening beside a launch about to run")
	endRun(t, sess, fc, prefix, "r1", "")

	call(t, sess, "game.uninstall", map[string]any{"id": "635", "jobId": "pending"}, nil)
	writeUserReg(t, prefix, trayLeft)
	open()
	unchanged("an opening beside a job about to run")
	call(t, sess, "job.cancel", map[string]any{"jobId": "pending"}, nil)
	open()
	if strings.Contains(readUserReg(t, prefix), "NoTrayItemsDisplay") {
		t.Error("the opening left the policy, with nothing pending")
	}
}

// endRun plays a hidden run whose client exits at once, until the client can
// be opened again.
func endRun(t *testing.T, sess *plugtest.Session, fc *fakeCore, prefix, run, jobID string) {
	t.Helper()
	fc.state(run, "started", jobID)
	fc.state(run, "closed", jobID)
	waitFor(t, "the run to end", 5*time.Second, func() bool {
		return sess.Call("client.openSpec", map[string]any{"prefix": prefix}, nil) == nil
	})
}

// The plugin card can ask for the client's opening while a hidden start
// readies the prefix: neither edit of user.reg undoes the other. The file is as
// big as a real prefix's, so that the edits overlap.
func TestTrayPolicyBesideAHiddenStart(t *testing.T) {
	var big strings.Builder
	big.WriteString(trayLeft)
	for i := range 20000 {
		fmt.Fprintf(&big, "\n[Software\\\\Filler\\\\%d] 1734000000\n\"Value\"=\"some text\"\n", i)
	}
	sess, fc, prefix := stage1Start(t, nil)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	for i := range 8 {
		method, run, jobID := "game.launchSpec", fmt.Sprintf("r%d", i), ""
		if i%2 == 1 {
			method, jobID = "game.install", fmt.Sprintf("job-%d", i)
		}
		writeUserReg(t, prefix, big.String())
		var wg sync.WaitGroup
		for n := range 6 {
			wg.Go(func() {
				time.Sleep(time.Duration(n) * 5 * time.Millisecond)
				if err := sess.Call("client.openSpec", map[string]any{"prefix": prefix}, nil); err != nil {
					t.Errorf("client.openSpec: %v", err)
				}
			})
		}
		call(t, sess, method, map[string]any{"id": "635", "jobId": jobID}, nil)
		wg.Wait()
		got := readUserReg(t, prefix)
		if strings.Contains(got, "NoTrayItemsDisplay") {
			t.Fatalf("%s %d: the policy stayed", method, i)
		}
		for _, want := range []string{`[Software\\Wine\\DllOverrides]`, `[Software\\Wine\\AppDefaults\\upc.exe\\Direct3D]`} {
			if !strings.Contains(got, want) {
				t.Fatalf("%s %d: the hidden client's settings %s are lost", method, i, want)
			}
		}
		endRun(t, sess, fc, prefix, run, jobID)
	}
}

// A user.reg the plugin can't edit is said once, not each time the card asks
// for the client's opening.
func TestTrayPolicyWarnsOnce(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	writeUserReg(t, prefix, "not a registry\n")
	for range 3 {
		call(t, sess, "client.openSpec", map[string]any{"prefix": prefix}, nil)
	}
	warned := func() int { return strings.Count(strings.Join(fc.logs(), "\n"), "leftover tray policy") }
	waitFor(t, "the warning", 5*time.Second, func() bool { return warned() > 0 })
	if n := warned(); n != 1 {
		t.Errorf("warned %d times, want once", n)
	}
}
