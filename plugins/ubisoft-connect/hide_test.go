// The helper that keeps the hidden client's window unmapped (issue #236):
// installed next to upc.exe, and the way every hidden run starts. A file
// stands in for it: nothing here runs Wine.
package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	if _, err := os.Stat(installedHelper(prefix) + ".new"); err == nil {
		t.Error("the install left its .new file")
	}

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

// Without the helper the client's window would show: stage 1 is off, with the
// reason in the log, and a refresh, which has no visible way, is refused.
func TestStage1OffWithoutTheHelper(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, sess *plugtest.Session, prefix string){
		"not shipped": func(t *testing.T, sess *plugtest.Session, _ string) {
			if err := os.Remove(shippedHelper(sess)); err != nil {
				t.Fatal(err)
			}
		},
		"can't be written": func(t *testing.T, _ *plugtest.Session, prefix string) {
			if err := os.MkdirAll(filepath.Join(installedHelper(prefix)+".new", "in the way"), 0o755); err != nil {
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
		})
	}
}

// A helper that crashed as it started leaves the policy that hides tray icons
// in the prefix: whatever starts the client next, visible or hidden, removes
// it first, and nothing else.
func TestTrayPolicyCleared(t *testing.T) {
	const key = "\n[Software\\\\Microsoft\\\\Windows\\\\CurrentVersion\\\\Policies\\\\Explorer] 1734000000\n"
	const left = stage1UserReg + key + "\"NoTrayItemsDisplay\"=dword:00000001\n\"Other\"=dword:00000001\n"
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
		{"preview", "game.launchSpec", map[string]any{"id": "635", "preview": true}, nil},
		{"hidden launch", "game.launchSpec", map[string]any{"id": "635"}, nil},
		{"visible launch", "game.launchSpec", map[string]any{"id": "635"}, visible},
		{"visible install", "game.install", map[string]any{"id": "635", "jobId": "tray"}, visible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, _, prefix := stage1Start(t, tc.env)
			plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
			reg := filepath.Join(prefix, "user.reg")
			if err := os.WriteFile(reg, []byte(left), 0o644); err != nil {
				t.Fatal(err)
			}
			call(t, sess, tc.method, tc.params, nil)
			got, _ := os.ReadFile(reg)
			if want := stage1UserReg + key + "\"Other\"=dword:00000001\n"; !strings.HasPrefix(string(got), want) {
				t.Errorf("user.reg:\n%s\nwant it to start with:\n%s", got, want)
			}
		})
	}
}
