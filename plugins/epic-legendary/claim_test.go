package epic_test

import (
	"os/exec"
	"strings"
	"testing"
)

// Which folder a canceled install may delete: the only one that is new at its
// first progress. With two, nothing tells them apart, so neither is touched, and
// nothing that shows up later or before a resume is.
func TestEpicClaimsAFolderOnlyWhenItIsSure(t *testing.T) {
	out, err := exec.Command("python3", "-c", `
import importlib.machinery, importlib.util, os, sys, tempfile
tmp = sys.argv[1]
os.environ["PLATYPUS_PLUGIN_DATA"] = os.path.join(tmp, "data")
os.environ["XDG_CONFIG_HOME"] = os.path.join(tmp, "cfg")
os.makedirs(os.environ["PLATYPUS_PLUGIN_DATA"])
sys.dont_write_bytecode = True
loader = importlib.machinery.SourceFileLoader("p", "bin/platypus-epic")
p = importlib.util.module_from_spec(importlib.util.spec_from_loader("p", loader))
loader.exec_module(p)
p.installed_games = lambda: {}

def run(name, before, after, resumed=False):
    base = os.path.join(tmp, name)
    os.makedirs(os.path.join(base, "Old"))
    p.job_started(name, "App", "install", base)
    if resumed:  # canceled before its first progress, then resumed
        os.makedirs(os.path.join(base, "Mine"))
        p.job_started(name, "App", "install", base)
    for d in before:
        os.makedirs(os.path.join(base, d))
    p.note_job_dir(name)
    for d in after:
        os.makedirs(os.path.join(base, d))
    p.note_job_dir(name)
    p.job_discard({"jobId": name, "id": "App", "kind": "install", "installDir": base})
    print(name, sorted(os.listdir(base)))

run("sure", ["Mine"], ["Copied"])
run("unsure", ["Copied", "Mine"], [])
run("late", [], ["Copied"])
run("resumed", ["Copied"], [], resumed=True)
`, t.TempDir()).CombinedOutput()
	if err != nil {
		t.Fatalf("python: %v\n%s", err, out)
	}
	want := "sure ['Copied', 'Old']\nunsure ['Copied', 'Mine', 'Old']\nlate ['Copied', 'Old']\nresumed ['Copied', 'Mine', 'Old']"
	if got := strings.TrimSpace(string(out)); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}
