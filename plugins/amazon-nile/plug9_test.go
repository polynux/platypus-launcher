package amazon_test

// Unit-level checks of platypus-amazon helpers (PLUG-7, PLUG-9), run by loading
// the script as a module so no network or nile is involved.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const pyLoad = `
import importlib.machinery, importlib.util, sys
loader = importlib.machinery.SourceFileLoader("ha", "bin/platypus-amazon")
spec = importlib.util.spec_from_loader("ha", loader)
ha = importlib.util.module_from_spec(spec)
loader.exec_module(ha)
`

func pyRun(t *testing.T, script string, args ...string) string {
	t.Helper()
	out, err := exec.Command("python3", append([]string{"-c", pyLoad + script}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("python: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// The queue shows a speed only when job.progress carries one.
func TestAmazonProgressCarriesSpeed(t *testing.T) {
	got := pyRun(t, `
import io
sent = []
ha.notify = lambda m, p: sent.append((m, p))
class P:
    stdout = io.StringIO("INFO [PROGRESS]:\t  + Download\t- 25.00 MiB/s\n"
        "INFO [PROGRESS]:\t = Progress: 22.36 16802208/75133843, Running for: 00:00:01, ETA: 00:00:04\n")
    def wait(self): return 0
ha.subprocess.Popen = lambda *a, **k: P()
ha.installed_games = lambda: {"g": {"path": sys.argv[1], "size": 0}}
ha.incomplete_path = lambda: sys.argv[1] + "/incomplete.json"
ha.jobs["j"] = {"proc": None, "canceled": False}
ha.follow_install("j", "g", [["install", "g"]])
p = [p for m, p in sent if m == "job.progress"][0]
print(p["percent"], p["bytes"], p["total"], p["speed"])
`, t.TempDir())
	if got != "22.36 16802208 75133843 26214400.0" {
		t.Fatalf("progress = %q, want the percent, bytes and speed nile logs", got)
	}
}

func TestAmazonFindExeSkipsRedistributables(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "vcredist_x64.exe"), make([]byte, 5000), 0o755)
	os.WriteFile(filepath.Join(dir, "dotnetfx35.exe"), make([]byte, 6000), 0o755)
	os.WriteFile(filepath.Join(dir, "Game.exe"), make([]byte, 100), 0o755)
	if got := pyRun(t, `print(ha.find_exe(sys.argv[1]))`, dir); got != filepath.Join(dir, "Game.exe") {
		t.Fatalf("find_exe = %q, want Game.exe", got)
	}
}

// setup_env must not rewrite os.environ after startup: it is called from
// every handler thread.
func TestAmazonSetupEnvIsIdempotent(t *testing.T) {
	data := t.TempDir()
	cmd := exec.Command("python3", "-c", pyLoad+`
import os
ha.setup_env()
first = os.environ["NILE_CONFIG_PATH"]
ha.setup_env()
print(first == os.environ["NILE_CONFIG_PATH"] == os.path.join(sys.argv[1], "nile-config"))
`, data)
	cmd.Env = append(os.Environ(), "PLATYPUS_PLUGIN_DATA="+data)
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "True" {
		t.Fatalf("%v: %s", err, out)
	}
}
