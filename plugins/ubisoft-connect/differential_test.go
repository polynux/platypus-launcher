// Differential test of the Go port against the Python plugin it replaces
// (issue #217): both executables are driven over raw stdio JSON-RPC with the
// same requests against the same fixtures, and every answer and
// notification must be the same JSON. It lives only as long as the Python
// plugin does.
package main_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// diffPlugin is one running plugin executable and everything it wrote.
type diffPlugin struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	mu     sync.Mutex
	msgs   []map[string]json.RawMessage
	taken  map[int]bool
	nextID int
}

func startDiffPlugin(t *testing.T, exe, data string, env map[string]string) *diffPlugin {
	t.Helper()
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "PLATYPUS_PLUGIN_DATA="+data)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &diffPlugin{t: t, cmd: cmd, stdin: stdin, taken: map[int]bool{}}
	go func() {
		in := bufio.NewScanner(stdout)
		in.Buffer(make([]byte, 64<<10), 32<<20)
		for in.Scan() {
			var m map[string]json.RawMessage
			if json.Unmarshal(in.Bytes(), &m) != nil {
				m = map[string]json.RawMessage{"unparsable": json.RawMessage(fmt.Sprintf("%q", in.Text()))}
			}
			p.mu.Lock()
			p.msgs = append(p.msgs, m)
			p.mu.Unlock()
		}
	}()
	t.Cleanup(func() { stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return p
}

func (p *diffPlugin) write(v any) {
	line, err := json.Marshal(v)
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.stdin.Write(append(line, '\n')); err != nil {
		p.t.Fatal(err)
	}
}

// take returns the first unread message matching fn within the window.
func (p *diffPlugin) take(fn func(map[string]json.RawMessage) bool, within time.Duration) map[string]json.RawMessage {
	deadline := time.Now().Add(within)
	for {
		p.mu.Lock()
		for i, m := range p.msgs {
			if !p.taken[i] && fn(m) {
				p.taken[i] = true
				p.mu.Unlock()
				return m
			}
		}
		p.mu.Unlock()
		if time.Now().After(deadline) {
			return nil
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// diffRun records one implementation's transcript of a scenario.
type diffRun struct {
	t      *testing.T
	p      *diffPlugin
	root   string
	prefix string
	lines  []string
}

func (r *diffRun) record(label string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		r.t.Fatal(err)
	}
	// Canonical form: decoded and re-encoded (sorted keys, one spelling),
	// with this run's temp root abstracted.
	var decoded any
	if err := json.Unmarshal(data, &decoded); err != nil {
		r.t.Fatal(err)
	}
	data, _ = json.Marshal(decoded)
	r.lines = append(r.lines, strings.ReplaceAll(label+" "+string(data), r.root, "<ROOT>"))
}

// req sends one request and records its answer, plus any log notification
// sent before it.
func (r *diffRun) req(method string, params any) {
	r.p.nextID++
	id := r.p.nextID
	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	r.p.write(msg)
	resp := r.p.take(func(m map[string]json.RawMessage) bool {
		return string(m["id"]) == fmt.Sprint(id)
	}, 30*time.Second)
	if resp == nil {
		r.t.Fatalf("no answer to %s %v", method, params)
	}
	for {
		note := r.p.take(func(m map[string]json.RawMessage) bool {
			return string(m["method"]) == `"log"`
		}, 0)
		if note == nil {
			break
		}
		r.record("log", note)
	}
	r.record(fmt.Sprintf("%s %s ->", method, mustJSON(params)), resp)
}

// notifyPlugin sends a notification (no answer).
func (r *diffRun) notifyPlugin(method string, params any) {
	r.p.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	r.lines = append(r.lines, "notify "+method)
}

// job records the job notification for jobID (by its JSON text), or none
// within the window.
func (r *diffRun) job(jobID string, within time.Duration) {
	note := r.p.take(func(m map[string]json.RawMessage) bool {
		var p struct {
			JobID json.RawMessage `json:"jobId"`
		}
		_ = json.Unmarshal(m["params"], &p)
		return strings.HasPrefix(string(m["method"]), `"job.`) && string(p.JobID) == jobID
	}, within)
	if note == nil {
		r.lines = append(r.lines, "job "+jobID+" none")
		return
	}
	r.record("job "+jobID, note)
}

func mustJSON(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// setup remembers the run's prefix through client.setup (loopback pin).
func (r *diffRun) setup() { r.req("client.setup", map[string]any{"jobId": "", "prefix": r.prefix}) }

func (r *diffRun) write(rel string, data []byte) {
	path := filepath.Join(r.prefix, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// userCache is the client's per-user cache folder, relative to the prefix.
const userCache = "drive_c/users/steamuser/AppData/Local/Ubisoft Game Launcher/cache"

func (r *diffRun) catalogue(records ...[]byte) {
	r.write(userCache+"/configuration/configurations", bytes.Join(records, nil))
}

func (r *diffRun) ownership(name string, data []byte) {
	r.write(userCache+"/ownership/"+name, data)
}

type scenario struct {
	name string
	env  map[string]string
	run  func(r *diffRun)
}

var (
	goBuildOnce sync.Once
	goBinary    string
	goBuildErr  error
)

func TestDifferentialPythonGo(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is missing: no reference implementation to compare with")
	}
	python, err := filepath.Abs(filepath.Join("bin", "platypus-ubisoft"))
	if err != nil {
		t.Fatal(err)
	}
	goBuildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "ubisoft-go-")
		if err != nil {
			goBuildErr = err
			return
		}
		goBinary = filepath.Join(dir, "platypus-ubisoft")
		out, err := exec.Command("go", "build", "-o", goBinary, ".").CombinedOutput()
		if err != nil {
			goBuildErr = fmt.Errorf("%v: %s", err, out)
		}
	})
	if goBuildErr != nil {
		t.Fatal(goBuildErr)
	}
	t.Cleanup(func() { os.RemoveAll(filepath.Dir(goBinary)) })

	data := fakeInstaller()
	mux := http.NewServeMux()
	mux.HandleFunc("/UbisoftConnectInstaller.exe", func(w http.ResponseWriter, _ *http.Request) { w.Write(data) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	pin := func(extra map[string]string) map[string]string {
		env := pinEnv(srv, data)
		for k, v := range extra {
			env[k] = v
		}
		return env
	}

	compared := 0
	for _, sc := range diffScenarios(pin, srv.URL) {
		t.Run(sc.name, func(t *testing.T) {
			var transcripts [2][]string
			for i, exe := range []string{python, goBinary} {
				root := t.TempDir()
				r := &diffRun{t: t, root: root, prefix: filepath.Join(root, "client")}
				r.p = startDiffPlugin(t, exe, filepath.Join(root, "data"), sc.env)
				sc.run(r)
				transcripts[i] = r.lines
			}
			py, gol := transcripts[0], transcripts[1]
			for i := 0; i < max(len(py), len(gol)); i++ {
				var a, b string
				if i < len(py) {
					a = py[i]
				}
				if i < len(gol) {
					b = gol[i]
				}
				if a != b {
					t.Errorf("step %d differs:\npython: %s\ngo:     %s", i, a, b)
				}
			}
			compared += len(py)
			if testing.Verbose() {
				for _, line := range py {
					t.Log(line)
				}
			}
		})
	}
	t.Logf("compared %d transcript steps across both implementations", compared)
}

func diffScenarios(pin func(map[string]string) map[string]string, base string) []scenario {
	game := func(id uint64, name, exe string) []byte { return configRecord(id, 0, gameYAML(name, exe)) }
	return []scenario{
		{name: "handshake", run: func(r *diffRun) {
			for _, offered := range [][]string{{"1.20", "1.23", "1.25"}, {"1.20", "1.23"}, {"1.20"}, {}, {"1.0"}, {"1.25"}} {
				r.req("initialize", map[string]any{"api": 1, "protocols": offered})
			}
			r.req("initialize", map[string]any{})
			r.req("initialize", map[string]any{"api": 1, "protocols": "1.25"})
			r.req("initialize", nil)
			r.req("game.install", map[string]any{"id": "635", "jobId": "j"})
			r.req("game.update", map[string]any{})
			r.req("game.uninstall", map[string]any{})
			r.req("game.installSize", map[string]any{})
			r.req("no.such.method", map[string]any{})
			r.req("job.cancel", map[string]any{"jobId": "nothing-running"})
			r.req("job.cancel", nil)
		}},
		{name: "needs-client", run: func(r *diffRun) {
			r.req("library.list", nil)
			r.req("game.details", map[string]any{"id": "635"})
			r.req("game.details", map[string]any{})
			r.req("game.launchSpec", map[string]any{})
			r.req("game.launchSpec", map[string]any{"id": "635"})
			r.req("game.clientStatus", map[string]any{})
			r.req("game.clientStatus", map[string]any{"id": "635", "since": 0})
			r.req("client.openSpec", map[string]any{})
			r.req("client.openSpec", map[string]any{"prefix": r.prefix})
			r.req("client.setup", map[string]any{"jobId": "x"})
			r.req("client.setup", map[string]any{"jobId": "x", "prefix": "relative/client"})
			r.req("game.install", map[string]any{"id": "635", "jobId": "j"})
			for _, loc := range []string{"fr-FR", "fr", "en-GB", "de", "FR_ca", " fr ", ""} {
				r.req("initialize", map[string]any{"api": 1, "protocols": []string{"1.23"}, "locale": loc})
				r.req("library.list", nil)
				r.req("game.install", map[string]any{"id": "635", "jobId": "j"})
			}
			r.notifyPlugin("locale.changed", map[string]any{"locale": "fr"})
			r.req("library.list", nil)
			r.notifyPlugin("locale.changed", map[string]any{})
			r.req("library.list", nil)
		}},
		{name: "setup", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			r.req("client.setup", map[string]any{"jobId": "again", "prefix": r.prefix})
			proton := filepath.Join(r.root, "proton")
			os.MkdirAll(filepath.Join(proton, "pfx", "drive_c"), 0o755)
			r.req("client.setup", map[string]any{"jobId": "pfx", "prefix": proton})
			r.req("client.setup", map[string]any{"jobId": "slash", "prefix": r.prefix + "/"})
			r.req("client.openSpec", map[string]any{})
		}},
		{name: "setup-sha-mismatch", env: pin(map[string]string{"PLATYPUS_UBISOFT_INSTALLER_SHA256": strings.Repeat("0", 64)}), run: func(r *diffRun) {
			r.setup()
			r.req("library.list", nil)
		}},
		{name: "setup-size-mismatch", env: pin(map[string]string{"PLATYPUS_UBISOFT_INSTALLER_SIZE": "65537"}), run: func(r *diffRun) {
			r.setup()
		}},
		{name: "setup-size-garbage", env: pin(map[string]string{"PLATYPUS_UBISOFT_INSTALLER_SIZE": "not-a-number"}), run: func(r *diffRun) {
			r.setup()
		}},
		{name: "setup-http-404", env: pin(map[string]string{"PLATYPUS_UBISOFT_INSTALLER_URL": base + "/missing.exe"}), run: func(r *diffRun) {
			r.setup()
		}},
		{name: "library-local-cache", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			r.catalogue(
				game(635, "Splinter Cell Conviction", `src\system\Conviction_game.exe`),
				game(636, "Owned Not Installed", "Game2.exe"),
				configRecord(96, 0, dlcYAML("Conviction DLC")),
				configRecord(97, 0, thirdPartyYAML("Steam Copy")),
				game(900, "Not Owned", "Other.exe"),
				configRecord(98, 0, dlcYAMLFlag("On DLC", "on")),
				configRecord(99, 0, dlcYAMLFlag("One DLC", "1")),
				configRecord(100, 0, dlcYAMLFlag("True DLC", "TRUE")),
				configRecord(101, 0, dlcYAMLFlag("Not DLC", "no")+"  start_game:\n    executables:\n      - path:\n          relative: x.exe\n"),
				configRecord(639, 0, "version: 2.0\nroot:\n  name: Commented Game # note\n"+
					"  start_game:\n    online:\n      executables:\n"+
					"        - path:\n            relative: \"Commented.exe\"\n"),
			)
			r.ownership("1234", ownershipFile(635, 636, 96, 97, 98, 99, 100, 101, 639))
			r.write("system.reg", []byte("WINE REGISTRY Version 2\n\n"+
				`[Software\\Wow6432Node\\Ubisoft\\Launcher\\Installs\\635] 1700000000`+"\n"+
				`"InstallDir"="C:\\Program Files (x86)\\Ubisoft\\Game"`+"\n"))
			r.req("library.list", nil)
			for _, id := range []any{"635", "636", "999", 635, nil, true, "101"} {
				r.req("game.details", map[string]any{"id": id})
				r.req("game.launchSpec", map[string]any{"id": id, "prefix": r.prefix, "preview": true})
				r.req("game.launchSpec", map[string]any{"id": id})
			}
			// Nothing owned: a valid, empty library.
			r.catalogue(game(635, "Splinter Cell Conviction", "Game.exe"))
			r.ownership("1234", ownershipFile())
			r.req("library.list", nil)
		}},
		{name: "library-catalogue-rewrite", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			r.catalogue(game(635, "Older", "a.exe"))
			r.ownership("1234", ownershipFile(635, 636))
			r.req("library.list", nil)
			r.catalogue(game(635, "Older", "a.exe"), game(636, "Newer", "b.exe"))
			r.req("library.list", nil)
		}},
		{name: "library-ownership-sidecars", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			r.catalogue(game(635, "Game", "Game.exe"), game(636, "Other", "Other.exe"), game(637, "Third", "T.exe"), game(638, "Fourth", "F.exe"))
			r.ownership("1234", ownershipFile(635))
			r.ownership("9999", []byte{0x0a, 0x05, 'x'})
			// Field 1 as packed ids (not an OwnedGame list), field 2 as a
			// plain varint.
			r.ownership("5555", append(pbBytes(1, pbVarint(636)), pbInt(2, 637)...))
			// A packed list in field 1 that is valid as fields too.
			r.ownership("6666", pbBytes(1, []byte{0x08, 0x02}))
			r.ownership("7777.vdat", []byte{1, 2, 3})
			os.MkdirAll(filepath.Join(r.prefix, userCache, "ownership", "dir"), 0o755)
			r.req("library.list", nil)
			os.Remove(filepath.Join(r.prefix, userCache, "ownership", "1234"))
			os.Remove(filepath.Join(r.prefix, userCache, "ownership", "5555"))
			os.Remove(filepath.Join(r.prefix, userCache, "ownership", "6666"))
			r.req("library.list", nil)
		}},
		{name: "library-registry", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			var records [][]byte
			var ids []uint64
			for i, name := range []string{"Wow", "Plain", "Both", "Traversal", "DDrive", "EDrive", "Bare", "Dots", "Slashes", "Escaped", "Lower", "CRLF", "Empty", "NotDir", "Unclosed", "Spaced"} {
				id := uint64(700 + i)
				records = append(records, game(id, name, name+".exe"))
				ids = append(ids, id)
			}
			r.catalogue(records...)
			r.ownership("1234", ownershipFile(ids...))
			ddrive := filepath.Join(r.root, "ddrive")
			os.MkdirAll(ddrive, 0o755)
			os.MkdirAll(filepath.Join(r.prefix, "dosdevices"), 0o755)
			os.Symlink(ddrive, filepath.Join(r.prefix, "dosdevices", "d:"))
			reg := strings.Join([]string{
				"WINE REGISTRY Version 2",
				";; comment",
				"#arch=win64",
				`[Software\\Wow6432Node\\Ubisoft\\Launcher\\Installs\\700] 1`,
				`"InstallDir"="C:\\Wow\\Game"`,
				`[Software\\Ubisoft\\Launcher\\Installs\\701] 1`,
				`"InstallDir"="C:\\Plain\\Game"`,
				`[Software\\Wow6432Node\\Ubisoft\\Launcher\\Installs\\702] 1`,
				`"InstallDir"="C:\\Both\\Wow"`,
				`[Software\\Ubisoft\\Launcher\\Installs\\702] 1`,
				`"InstallDir"="C:\\Both\\Plain"`,
				`[Software\\Ubisoft\\Launcher\\Installs\\703] 1`,
				`"InstallDir"="C:\\..\\..\\tmp\\x"`,
				`[Software\\Ubisoft\\Launcher\\Installs\\704] 1`,
				`"InstallDir"="D:\\Games\\Far Cry"`,
				`[Software\\Ubisoft\\Launcher\\Installs\\705] 1`,
				`"InstallDir"="E:\\Games\\Unmapped"`,
				`[Software\\Ubisoft\\Launcher\\Installs\\706] 1`,
				`"InstallDir"="C:"`,
				`[Software\\Ubisoft\\Launcher\\Installs\\707] 1`,
				`"InstallDir"="C:\\.\\Games\\.\\Dots\\"`,
				`[Software\\Ubisoft\\Launcher\\Installs\\708] 1`,
				`"InstallDir"="C:/Games/Slashes"`,
				`[Software\\Ubisoft\\Launcher\\Installs\\709] 1`,
				`"Other"="x"`,
				`"InstallDir" = "C:\\Games\\Quote\"d\\Tab\tEnd"`,
				`[SOFTWARE\\WOW6432NODE\\UBISOFT\\LAUNCHER\\INSTALLS\\710] 1`,
				`"InstallDir"="C:\\Games\\Lower"`,
				"[Software\\\\Ubisoft\\\\Launcher\\\\Installs\\\\711] 1\r",
				"\"InstallDir\"=\"C:\\\\Games\\\\CRLF\"\r",
				`[Software\\Ubisoft\\Launcher\\Installs\\712] 1`,
				`"InstallDir"=""`,
				`[Software\\Ubisoft\\Launcher\\Installs\\713] 1`,
				`"InstallDir"=dword:00000001`,
				`[Software\\Ubisoft\\Launcher\\Installs\\714] 1`,
				`"InstallDir"="C:\\Unclosed`,
				`[Software\\Ubisoft\\Launcher\\Installs\\715] 1`,
				`   "InstallDir"  =   "C:\\Games\\Spaced"   `,
				`[Software\\Ubisoft\\Launcher\\Installs\\notanid] 1`,
				`"InstallDir"="C:\\Bad"`,
				`[Software\\Ubisoft\\Launcher\\Installs\\716\\Sub] 1`,
				`"InstallDir"="C:\\Sub"`,
				`[Software\\Ubisoft\\Launcher\\Installs\\717`,
				`"InstallDir"="C:\\NoBracket"`,
			}, "\n") + "\n"
			r.write("system.reg", []byte(reg))
			r.req("library.list", nil)
			for _, id := range []string{"700", "703", "704", "706", "712", "713", "716"} {
				r.req("game.launchSpec", map[string]any{"id": id})
			}
		}},
		{name: "library-unreadable", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			r.req("library.list", nil)
			// Catalogue without any ownership file.
			r.catalogue(game(635, "Game", "Game.exe"))
			r.req("library.list", nil)
			bad := [][]byte{
				{0x0a, 0xff},      // truncated length
				{0x0a, 0x05, 'a'}, // declared length past the end
				{0x03},            // wire type 3
				{0x00, 0x01},      // field 0
				{0x09, 1, 2, 3},   // truncated fixed64
				{0x0d, 1, 2},      // truncated fixed32
				{0x08, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01}, // 11-byte varint
				{},                                     // empty
				pbBytes(1, pbInt(1, 635)),              // a record with no YAML
				pbBytes(1, pbBytes(3, []byte("x: y"))), // a record with no id
				bytes.Repeat([]byte{0xde, 0xad, 0xbe, 0xef}, 64),
			}
			for _, catalogue := range bad {
				r.catalogue(catalogue)
				r.ownership("1234", ownershipFile(635))
				r.req("library.list", nil)
			}
			// Fixed-width fields are skipped, not refused.
			r.catalogue(append(append([]byte{0x09, 1, 2, 3, 4, 5, 6, 7, 8, 0x0d, 1, 2, 3, 4}, game(635, "Fixed", "F.exe")...), pbInt(5, 1)...))
			r.req("library.list", nil)
			// A garbage ownership file.
			r.catalogue(game(635, "Game", "Game.exe"))
			r.ownership("1234", []byte{0x0a, 0x05, 'a'})
			r.req("library.list", nil)
			r.req("game.details", map[string]any{"id": "635"})
		}},
		{name: "library-encrypted", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			plantEncryptedCache(r.t, r.prefix)
			// The .vdat detail is logged once per process.
			r.req("library.list", nil)
			r.req("library.list", nil)
			r.req("game.details", map[string]any{"id": "635"})
			// A plaintext file shaped like the envelope is garbage.
			data, _ := os.ReadFile(filepath.Join(r.prefix, userCache, "configuration", "configurations.vdat"))
			os.RemoveAll(filepath.Join(r.prefix, userCache, "ownership"))
			os.Remove(filepath.Join(r.prefix, userCache, "configuration", "configurations.vdat"))
			r.catalogue(data)
			r.req("library.list", nil)
		}},
		{name: "library-encrypted-garbage", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			r.write(userCache+"/configuration/configurations.vdat", []byte{0x0a, 0x09, 0x0a, 0x07, 0x08, 0x02, 0x12, 0x03, 0x08, 0x05})
			r.req("library.list", nil)
		}},
		{name: "library-encrypted-undecodable", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			r.write(userCache+"/configuration/configurations.vdat", []byte{0xff, 0xff})
			r.req("library.list", nil)
		}},
		{name: "library-encrypted-no-header", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			// Field 1 holds no header (sub 1) message: no detail.
			r.write(userCache+"/configuration/configurations.vdat", append(pbBytes(1, pbInt(2, 3)), pbBytes(1, pbBytes(1, pbInt(1, 9)))...))
			r.req("library.list", nil)
		}},
		{name: "library-yaml", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			records := [][]byte{
				// Title from the installer's game_identifier.
				configRecord(801, 0, "version: 2.0\nroot:\n  start_game:\n    offline:\n      executables:\n      - path:\n          relative: \"Bin\\\\Ident.exe\"\n  installer:\n    game_identifier: 'Identified Game'\n"),
				// No title at all.
				configRecord(802, 0, "root:\n  start_game:\n    executables:\n      - path:\n          relative: NoTitle.exe\n"),
				// A deeper name never overrides the root's.
				configRecord(803, 0, "root:\n  name: Outer\n  start_game:\n    online:\n      name: Inner\n      executables:\n        - path:\n            relative: Outer.exe\n          working_directory: x\n        - path:\n            relative: Updater.exe\n"),
				// CRLF, tabs and comments.
				configRecord(804, 0, "# header\r\nroot:\r\n\tname: \"Tabbed Game\"\r\n\t# comment\r\n\tstart_game:\r\n\t\texecutables:\r\n\t\t- path:\r\n\t\t\trelative: Tab.exe\r\n"),
				// A second root block, and keys outside root.
				configRecord(805, 0, "name: Not Root\nroot:\n  name: First Root\nother:\n  name: Other\nroot:\n  start_game:\n    executables:\n    - path:\n        relative: Second.exe\n"),
				// Sorting: case-folded titles.
				game(806, "zebra", "z.exe"),
				game(807, "Apple", "a.exe"),
				game(808, "Éclair", "e.exe"),
				game(809, "apple", "a2.exe"),
				game(810, "Straße", "s.exe"),
				game(811, "Strasse", "s2.exe"),
				game(812, "Zebra", "Z.exe"),
				// Duplicate record: the first wins.
				game(806, "Duplicate zebra", "dup.exe"),
				// List items at the child indent before any key.
				configRecord(813, 0, "root:\n- stray\n  name: After Stray\n  start_game:\n    executables:\n      - path:\n          relative: Stray.exe\n"),
				// Executables listed at the key's own indent, a quoted
				// value with a trailing comment.
				configRecord(814, 0, "root:\n  name: 'Quoted' # c\n  start_game:\n    executables:\n    - path:\n        relative: \"Own Indent.exe\" # c\n    next_key: 1\n"),
				// An empty relative value, then a real one.
				configRecord(815, 0, "root:\n  name: Empty First\n  start_game:\n    executables:\n      - path:\n          relative:\n      - path:\n          relative: Real.exe\n"),
				// A Unicode line separator splits lines.
				configRecord(816, 0, "root:\n  name: Sep\u2028  start_game:\n    executables:\n      - path:\n          relative: Sep.exe\n"),
				// Invalid UTF-8 in the title.
				configRecord(817, 0, "root:\n  name: Bad\xff\xfeTitle\n  start_game:\n    executables:\n      - path:\n          relative: Bad.exe\n"),
				// third_party_platform with no value, nested is_ulc.
				configRecord(818, 0, "root:\n  name: Nested\n  start_game:\n    is_ulc: yes\n    executables:\n      - path:\n          relative: N.exe\n"),
				configRecord(819, 0, "root:\n  name: Third\n  third_party_platform:\n  start_game:\n    executables:\n      - path:\n          relative: T.exe\n"),
				// Product id 0 is not a product.
				configRecord(0, 0, gameYAML("Zero", "zero.exe")),
				// A big product id.
				game(4294967295, "Big", "big.exe"),
				// Uplay id present.
				configRecord(820, 46, gameYAML("With Uplay", "u.exe")),
			}
			r.catalogue(records...)
			r.ownership("1234", ownershipFile(801, 802, 803, 804, 805, 806, 807, 808, 809, 810, 811, 812, 813, 814, 815, 816, 817, 818, 819, 4294967295, 820))
			r.write("system.reg", []byte("WINE REGISTRY Version 2\n"+
				`[Software\\Ubisoft\\Launcher\\Installs\\803]`+"\n"+`"InstallDir"="C:\\Outer"`+"\n"+
				`[Software\\Ubisoft\\Launcher\\Installs\\814]`+"\n"+`"InstallDir"="C:\\Quoted"`+"\n"))
			r.req("library.list", nil)
			r.req("game.launchSpec", map[string]any{"id": "803"})
			r.req("game.launchSpec", map[string]any{"id": "814"})
		}},
		{name: "library-proton-layout", env: pin(nil), run: func(r *diffRun) {
			r.setup()
			// Both layouts and a Program Files cache: the users' Wine
			// cache wins; a user folder without caches is skipped.
			os.MkdirAll(filepath.Join(r.prefix, "drive_c", "users", "aaa"), 0o755)
			r.write("pfx/"+userCache+"/configuration/configurations", game(635, "Proton", "P.exe"))
			r.write("pfx/"+userCache+"/ownership/1", ownershipFile(635))
			r.req("library.list", nil)
			r.write("drive_c/Program Files (x86)/Ubisoft/Ubisoft Game Launcher/cache/configuration/configurations", game(636, "Program Files", "PF.exe"))
			r.write("drive_c/Program Files (x86)/Ubisoft/Ubisoft Game Launcher/cache/ownership/1", ownershipFile(636))
			r.req("library.list", nil)
			r.write(userCache+"/configuration/configurations", game(637, "Wine", "W.exe"))
			r.write(userCache+"/ownership/1", ownershipFile(637))
			r.req("library.list", nil)
		}},
		{name: "client-status", env: pin(nil), run: func(r *diffRun) {
			r.req("game.clientStatus", map[string]any{"id": "635", "since": 0})
			r.setup()
			r.req("game.clientStatus", map[string]any{"id": "635"})
			plantClient(r.t, r.prefix, "drive_c", "UbisoftConnect.exe")
			r.req("game.clientStatus", map[string]any{"id": "635"})
			r.catalogue(game(635, "Game", "Game.exe"), game(636, "Client", "UPC.EXE"))
			r.ownership("1234", ownershipFile(635, 636))
			r.req("game.clientStatus", map[string]any{"id": "635"})
			r.write("system.reg", []byte("WINE REGISTRY Version 2\n"+
				`[Software\\Ubisoft\\Launcher\\Installs\\635]`+"\n"+`"InstallDir"="C:\\Game"`+"\n"+
				`[Software\\Ubisoft\\Launcher\\Installs\\636]`+"\n"+`"InstallDir"="C:\\Client"`+"\n"))
			for _, id := range []any{"635", 635, "636", nil} {
				r.req("game.clientStatus", map[string]any{"id": id})
			}
			r.req("game.launchSpec", map[string]any{"id": "636"})
			legacy := filepath.Join(r.root, "legacy")
			r.req("client.setup", map[string]any{"jobId": "l", "prefix": legacy})
			plantClient(r.t, legacy, filepath.Join("pfx", "drive_c"), "upc.exe")
			r.req("game.clientStatus", map[string]any{"id": "635"})
		}},
		{name: "client-status-signin", env: pin(map[string]string{"PLATYPUS_UBISOFT_SIGNIN_GRACE": "0"}), run: func(r *diffRun) {
			r.setup()
			plantClient(r.t, r.prefix, "drive_c", "UbisoftConnect.exe")
			r.catalogue(game(635, "Game", "DiffGame.exe"))
			r.ownership("1234", ownershipFile(635))
			r.write("system.reg", []byte("WINE REGISTRY Version 2\n"+
				`[Software\\Ubisoft\\Launcher\\Installs\\635]`+"\n"+`"InstallDir"="C:\\Game"`+"\n"))
			spawn := func(name string) {
				cmd := exec.Command("bash", "-c", "exec -a '"+name+"' sleep 30")
				cmd.Env = append(os.Environ(), "WINEPREFIX="+r.prefix+"/")
				if err := cmd.Start(); err != nil {
					r.t.Skipf("can't spawn the fake %s process: %v", name, err)
				}
				r.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			}
			spawn("UbisoftConnect.exe")
			time.Sleep(100 * time.Millisecond)
			r.req("game.clientStatus", map[string]any{"id": "635"})
			spawn(`C:\Games\DiffGame.exe`)
			// Past the /proc scan cache.
			time.Sleep(2200 * time.Millisecond)
			r.req("game.clientStatus", map[string]any{"id": "635"})
		}},
		{name: "client-status-grace", env: pin(map[string]string{"PLATYPUS_UBISOFT_SIGNIN_GRACE": "60"}), run: func(r *diffRun) {
			r.setup()
			plantClient(r.t, r.prefix, "drive_c", "UbisoftConnect.exe")
			r.catalogue(game(635, "Game", "GraceGame.exe"))
			r.ownership("1234", ownershipFile(635))
			r.write("system.reg", []byte("WINE REGISTRY Version 2\n"+
				`[Software\\Ubisoft\\Launcher\\Installs\\635]`+"\n"+`"InstallDir"="C:\\Game"`+"\n"))
			cmd := exec.Command("bash", "-c", "exec -a upc.exe sleep 30")
			cmd.Env = append(os.Environ(), "WINEPREFIX="+r.prefix)
			if err := cmd.Start(); err != nil {
				r.t.Skipf("can't spawn the fake client: %v", err)
			}
			r.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			time.Sleep(100 * time.Millisecond)
			r.req("game.clientStatus", map[string]any{"id": "635"})
			r.req("game.clientStatus", map[string]any{"id": "635"})
		}},
		{name: "install-jobs", env: pin(map[string]string{"PLATYPUS_UBISOFT_WATCH_TIMEOUT": "10", "PLATYPUS_UBISOFT_WATCH_POLL": "0.05"}), run: func(r *diffRun) {
			r.req("initialize", map[string]any{"api": 1, "protocols": []string{"1.20", "1.23", "1.25"}})
			r.req("game.install", map[string]any{"id": "635", "jobId": "early"})
			r.setup()
			plantClient(r.t, r.prefix, "drive_c", "UbisoftConnect.exe")
			r.catalogue(game(635, "Game", "Game.exe"))
			r.ownership("1234", ownershipFile(635))
			for _, p := range []map[string]any{{}, {"id": "635"}, {"jobId": "j"}, {"id": "", "jobId": "j"}, {"id": "635", "jobId": ""}, {"id": 0, "jobId": "j"}, {"id": "635", "jobId": false}} {
				r.req("game.install", p)
			}
			r.req("game.install", map[string]any{"id": "635", "installDir": r.root, "jobId": "install-1"})
			time.Sleep(200 * time.Millisecond)
			r.write("system.reg", []byte("WINE REGISTRY Version 2\n"+
				`[Software\\Ubisoft\\Launcher\\Installs\\635]`+"\n"+`"InstallDir"="C:\\Game"`+"\n"))
			r.job(`"install-1"`, 5*time.Second)
			r.req("game.update", map[string]any{"id": 635, "jobId": 7})
			r.job("7", time.Second)
			r.catalogue(game(635, "Game", "Game2.exe"), game(636, "Other", "Other.exe"))
			r.job("7", 5*time.Second)
			r.req("game.uninstall", map[string]any{"id": "636", "jobId": "uninstall-x"})
			r.req("game.uninstall", map[string]any{"id": "635", "jobId": "uninstall-1"})
			time.Sleep(200 * time.Millisecond)
			r.write("system.reg", []byte("WINE REGISTRY Version 2\n"))
			r.job(`"uninstall-1"`, 5*time.Second)
			r.req("game.install", map[string]any{"id": "636", "jobId": "install-cancel"})
			r.req("job.cancel", map[string]any{"jobId": "install-cancel"})
			r.req("job.cancel", map[string]any{"jobId": "install-cancel"})
			r.write("system.reg", []byte("WINE REGISTRY Version 2\n"+
				`[Software\\Ubisoft\\Launcher\\Installs\\636]`+"\n"+`"InstallDir"="C:\\Other"`+"\n"))
			r.job(`"install-cancel"`, time.Second)
			// Over 1.20 the methods read as unimplemented again.
			r.req("initialize", map[string]any{"api": 1, "protocols": []string{"1.20"}})
			r.req("game.install", map[string]any{"id": "635", "jobId": "late"})
		}},
		{name: "install-timeout", env: pin(map[string]string{"PLATYPUS_UBISOFT_WATCH_TIMEOUT": "0.3", "PLATYPUS_UBISOFT_WATCH_POLL": "0.05"}), run: func(r *diffRun) {
			r.req("initialize", map[string]any{"api": 1, "protocols": []string{"1.23"}})
			r.setup()
			r.req("game.install", map[string]any{"id": "635", "jobId": "install-timeout"})
			r.job(`"install-timeout"`, 5*time.Second)
			r.write("system.reg", []byte("WINE REGISTRY Version 2\n"+
				`[Software\\Ubisoft\\Launcher\\Installs\\635]`+"\n"+`"InstallDir"="C:\\Game"`+"\n"))
			r.req("game.uninstall", map[string]any{"id": "635", "jobId": "uninstall-timeout"})
			r.job(`"uninstall-timeout"`, 5*time.Second)
		}},
		{name: "install-zero-timeout", env: pin(map[string]string{"PLATYPUS_UBISOFT_WATCH_TIMEOUT": "0", "PLATYPUS_UBISOFT_WATCH_POLL": "garbage"}), run: func(r *diffRun) {
			r.req("initialize", map[string]any{"api": 1, "protocols": []string{"1.25"}})
			r.setup()
			r.req("game.update", map[string]any{"id": "635", "jobId": "zero"})
			r.job(`"zero"`, 5*time.Second)
		}},
	}
}
