package epic_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// When legendary can't list the installed games, nothing is known about them:
// the library fails instead of showing them all as not installed, and a
// discard deletes nothing and can be tried again.
func TestEpicFailedInstalledListIsNotAnEmptyOne(t *testing.T) {
	tmp := t.TempDir()
	out, err := exec.Command("python3", "-c", `
import importlib.machinery, importlib.util, json, os, sys
tmp = sys.argv[1]
os.environ["PLATYPUS_PLUGIN_DATA"] = tmp
sys.dont_write_bytecode = True
loader = importlib.machinery.SourceFileLoader("p", "bin/platypus-epic")
p = importlib.util.module_from_spec(importlib.util.spec_from_loader("p", loader))
loader.exec_module(p)
p.log = lambda *a: None
p.auth_status = lambda *a: {"loggedIn": True}
def legendary_json(*args, **k):
    if args[0] == "list-installed":
        raise p.RPCError("legendary list-installed failed: locked")
    return []
p.legendary_json = legendary_json
base = os.path.join(tmp, "games")
os.makedirs(os.path.join(base, "Goose"))
p.save_meta({"j": {"app": "Goose", "installDir": base, "pre": [], "dirs": ["Goose"], "noted": True}})
for name, call in (("library", lambda: p.library_list({})),
                   ("discard", lambda: p.job_discard({"jobId": "j", "id": "Goose", "kind": "install", "installDir": base}))):
    try:
        call()
        print(name, "went on")
    except p.RPCError as e:
        print(name, "failed")
print("folder kept", os.path.isdir(os.path.join(base, "Goose")), "record kept", "j" in p.load_meta())
p.save_meta({"k": {"app": "Goose", "installDir": base, "pre": [], "dirs": []}})
p.note_job_dir("k")
print("claimed", p.load_meta()["k"]["dirs"])
p.archive_installed = lambda app: None
print("a finished job still reports:", p.installed_after("Goose", "install"))
`, tmp).CombinedOutput()
	if err != nil {
		t.Fatalf("python: %v\n%s", err, out)
	}
	want := "library failed\ndiscard failed\nfolder kept True record kept True\nclaimed []\na finished job still reports: {}"
	if got := strings.TrimSpace(string(out)); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if _, err := os.Stat(filepath.Join(tmp, "games", "Goose")); err != nil {
		t.Fatal(err)
	}
}
