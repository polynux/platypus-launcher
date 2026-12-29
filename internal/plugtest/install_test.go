package plugtest_test

// plugins/install.sh against a throwaway plugin tree (PLUG-5): reinstalls
// must not leave files upstream deleted, a data plugin must install, the
// manifest is parsed as JSON, and a helper built from cmd/ (a Windows one too)
// survives a reinstall.

import (
	"debug/pe"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type installEnv struct {
	t     *testing.T
	tree  string // stands in for the repo: tree/go.mod, tree/plugins/...
	dest  string // PLATYPUS_PLUGINS
	build string // tree/plugins
}

func newInstallEnv(t *testing.T) *installEnv {
	t.Helper()
	for _, bin := range []string{"python3", "go"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	script, err := os.ReadFile("../../plugins/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	tree := t.TempDir()
	e := &installEnv{t: t, tree: tree, dest: filepath.Join(t.TempDir(), "installed"), build: filepath.Join(tree, "plugins")}
	e.write("go.mod", "module fixture\n\ngo 1.21\n")
	if err := os.WriteFile(e.path("plugins/install.sh"), script, 0o755); err != nil {
		os.MkdirAll(e.path("plugins"), 0o755)
		if err := os.WriteFile(e.path("plugins/install.sh"), script, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *installEnv) path(rel string) string { return filepath.Join(e.tree, filepath.FromSlash(rel)) }

func (e *installEnv) write(rel, body string) {
	e.t.Helper()
	p := e.path(rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *installEnv) install(name string) (string, error) {
	e.t.Helper()
	cmd := exec.Command("sh", e.path("plugins/install.sh"), name)
	cmd.Env = append(os.Environ(), "PLATYPUS_PLUGINS="+e.dest)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// installed reports whether the plugin's installed folder holds the file.
func (e *installEnv) installed(name, rel string) bool {
	_, err := os.Stat(filepath.Join(e.dest, name, filepath.FromSlash(rel)))
	return err == nil
}

func TestInstallScriptRemovesFilesDeletedUpstream(t *testing.T) {
	e := newInstallEnv(t)
	e.write("plugins/p/plugin.json", `{"id": "p", "exec": "bin/platypus-p"}`)
	e.write("plugins/p/bin/platypus-p", "#!/bin/sh\n")
	e.write("plugins/p/bin/old_helper.py", "x = 1\n")
	if out, err := e.install("p"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if !e.installed("p", "bin/old_helper.py") {
		t.Fatal("helper wasn't copied")
	}
	os.Remove(e.path("plugins/p/bin/old_helper.py"))
	if out, err := e.install("p"); err != nil {
		t.Fatalf("reinstall: %v\n%s", err, out)
	}
	if e.installed("p", "bin/old_helper.py") {
		t.Fatal("a file deleted upstream stayed in the installed plugin")
	}
	if !e.installed("p", "bin/platypus-p") {
		t.Fatal("the exec was removed")
	}
}

func TestInstallScriptParsesManifestAsJSON(t *testing.T) {
	e := newInstallEnv(t)
	e.write("plugins/p/plugin.json", `{"id": "p", "description": "see \"exec\": \"bin/evil\" in the docs", "exec": "bin/platypus-p"}`)
	e.write("plugins/p/bin/platypus-p", "#!/bin/sh\n")
	e.write("plugins/p/bin/evil", "#!/bin/sh\n")
	if out, err := e.install("p"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if !e.installed("p", "bin/platypus-p") {
		t.Fatal("the real exec wasn't installed")
	}
}

func TestInstallScriptInstallsDataPlugins(t *testing.T) {
	e := newInstallEnv(t)
	e.write("plugins/pack/plugin.json", `{"id": "pack", "kind": "data", "data": ["fixes.json"]}`)
	e.write("plugins/pack/fixes.json", `[]`)
	if out, err := e.install("pack"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if !e.installed("pack", "plugin.json") || !e.installed("pack", "fixes.json") {
		t.Fatal("data plugin files missing")
	}
}

// A helper built from cmd/ lives in bin/ but not in the source bin/; the
// cleanup of upstream-deleted files must leave it alone.
func TestInstallScriptKeepsBuiltHelpersOnReinstall(t *testing.T) {
	e := newInstallEnv(t)
	e.write("plugins/p/plugin.json", `{"id": "p", "exec": "bin/platypus-p"}`)
	e.write("plugins/p/bin/platypus-p", "#!/bin/sh\n")
	e.write("plugins/p/cmd/helper/main.go", "package main\n\nfunc main() {}\n")
	for i := 0; i < 2; i++ {
		if out, err := e.install("p"); err != nil {
			t.Fatalf("install %d: %v\n%s", i, err, out)
		}
		if !e.installed("p", "bin/helper") {
			t.Fatalf("install %d: the helper built from cmd/ is missing", i)
		}
	}
}

// A helper with a main_windows.go runs in the store client's Wine prefix: it
// is built as a 32-bit Windows program, whatever the target of the plugin
// itself (package.mjs sets one), and a reinstall keeps it too.
func TestInstallScriptBuildsWindowsHelpers(t *testing.T) {
	e := newInstallEnv(t)
	t.Setenv("GOOS", "linux")
	t.Setenv("GOARCH", "amd64")
	e.write("plugins/p/plugin.json", `{"id": "p", "exec": "bin/platypus-p"}`)
	e.write("plugins/p/bin/platypus-p", "#!/bin/sh\n")
	e.write("plugins/p/cmd/helper/main_windows.go", "package main\n\nfunc main() {}\n")
	e.write("plugins/p/cmd/helper/main_other.go", "//go:build !windows\n\npackage main\n\nfunc main() {}\n")
	for i := 0; i < 2; i++ {
		if out, err := e.install("p"); err != nil {
			t.Fatalf("install %d: %v\n%s", i, err, out)
		}
		f, err := pe.Open(filepath.Join(e.dest, "p", "bin", "helper.exe"))
		if err != nil {
			t.Fatalf("install %d: the Windows helper: %v", i, err)
		}
		f.Close()
		if h, ok := f.OptionalHeader.(*pe.OptionalHeader32); !ok || h.Subsystem != pe.IMAGE_SUBSYSTEM_WINDOWS_GUI {
			t.Fatalf("install %d: the helper isn't a 32-bit windowed program", i)
		}
		if e.installed("p", "bin/helper") {
			t.Fatalf("install %d: the helper was built for Linux too", i)
		}
	}
}

func TestInstallScriptRejectsEscapingExec(t *testing.T) {
	e := newInstallEnv(t)
	e.write("plugins/p/plugin.json", `{"id": "p", "exec": "../x"}`)
	out, err := e.install("p")
	if err == nil || !strings.Contains(out, "escapes") {
		t.Fatalf("expected a refusal, got %v: %s", err, out)
	}
}

// A theme may live in a subfolder: install.sh copies the theme file's own
// layouts/, assets/ and fonts/, recursively, so nested asset folders ship
// (issue #155).
func TestInstallScriptCopiesASubfolderThemeRecursively(t *testing.T) {
	e := newInstallEnv(t)
	e.write("plugins/t/plugin.json", `{"id": "t", "kind": "data", "theme": "theme/theme.toml"}`)
	e.write("plugins/t/theme/theme.toml", "[theme]\nid = \"t\"\n")
	e.write("plugins/t/theme/layouts/dashboard.xml", "<layout/>")
	e.write("plugins/t/theme/assets/nested/bg.png", "png")
	e.write("plugins/t/theme/fonts/x.woff2", "woff2")
	if out, err := e.install("t"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	for _, rel := range []string{
		"theme/theme.toml",
		"theme/layouts/dashboard.xml",
		"theme/assets/nested/bg.png",
		"theme/fonts/x.woff2",
	} {
		if !e.installed("t", rel) {
			t.Errorf("%s wasn't installed", rel)
		}
	}
}

// A file that can't be copied fails the install: it must not say "installed".
func TestInstallScriptFailsWhenACopyFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	e := newInstallEnv(t)
	e.write("plugins/facts/plugin.json", `{"id":"facts","name":"Facts","version":"1.0.0","manifestVersion":1,"kind":"data","data":["facts.json"],"icon":"icon.svg"}`)
	e.write("plugins/facts/facts.json", "{}")
	e.write("plugins/facts/icon.svg", "<svg/>")
	if out, err := e.install("facts"); err != nil {
		t.Fatalf("a good install failed: %v\n%s", err, out)
	}
	if err := os.Chmod(e.path("plugins/facts/facts.json"), 0); err != nil {
		t.Fatal(err)
	}
	if out, err := e.install("facts"); err == nil || strings.Contains(out, "installed facts") {
		t.Fatalf("a failed copy passed as installed: %v\n%s", err, out)
	}
}
