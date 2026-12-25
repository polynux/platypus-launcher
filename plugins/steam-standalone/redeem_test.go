// Key redemption (redeem.submit, protocol 1.7, issue #202) against the fake
// CM, which answers Store.RegisterCDKey#1 from redeem_codes. No real key and
// no real account: the codes only exist in the fake's state file.
package steam_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"platypus/internal/jsonrpc"
)

// secretCode is distinctive, so a leak can be searched for.
const secretCode = "AAAAA-SECRET-CCCCC"

type redeemReply struct {
	Message string   `json:"message"`
	Titles  []string `json:"titles"`
}

func TestSteamRedeemGrantsTheTitles(t *testing.T) {
	e := setup(t)
	e.login()
	const code = secretCode
	e.setCMState("redeem_codes", map[string]any{code: map[string]any{"items": []string{"Fake Game", "Fake Soundtrack"}}})
	var got redeemReply
	if err := e.call("redeem.submit", map[string]any{"code": " " + code + "\n"}, &got); err != nil {
		t.Fatalf("redeem.submit: %v", err)
	}
	if got.Message == "" || strings.Join(got.Titles, "|") != "Fake Game|Fake Soundtrack" {
		t.Fatalf("reply = %+v", got)
	}
	if log := e.cmLog(); !strings.Contains(log, "redeem known=1 client=1") {
		t.Fatalf("Steam never got the code as a client request: %s", log)
	}
	e.noCodeOnDisk(code)
}

// noCodeOnDisk fails when the code was written anywhere under the test root
// (plugin logs, plugin data) or sent to core in a notification. The fake's
// own state file is the one place it belongs.
func (e *env) noCodeOnDisk(code string) {
	e.t.Helper()
	err := filepath.WalkDir(e.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || path == e.cmState {
			return err
		}
		raw, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(raw), code) {
			e.t.Errorf("the code was written to %s", path)
		}
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.notes.mu.Lock()
	defer e.notes.mu.Unlock()
	for _, n := range e.notes.all {
		if strings.Contains(string(n.params), code) {
			e.t.Errorf("the code was sent in a %s notification", n.method)
		}
	}
}

// Every refusal is -32000 with a readable reason, whether Steam reports it
// under an OK reply header or a failed one.
func TestSteamRedeemRefusals(t *testing.T) {
	e := setup(t)
	e.login()
	cases := []struct {
		name  string
		entry map[string]any
		want  string
	}{
		{"OWNED", map[string]any{"detail": 9, "status": 2}, "already own"},
		{"COUNTRY", map[string]any{"detail": 13, "status": 2}, "country"},
		{"BAD", map[string]any{"detail": 14, "status": 2}, "doesn't recognise"},
		{"BAD-HEADER", map[string]any{"detail": 14, "status": 2, "eresult": 2}, "doesn't recognise"},
		{"USED", map[string]any{"detail": 15, "status": 2, "eresult": 2}, "already been used"},
		{"BASE", map[string]any{"detail": 24, "status": 2}, "base game"},
		{"WALLET", map[string]any{"detail": 50, "status": 2}, "Wallet"},
		{"LIMIT", map[string]any{"detail": 53, "status": 2}, "Too many"},
		// The refusal wins over an EResult that otherwise means "log in again".
		{"EXPIRED", map[string]any{"detail": 14, "status": 2, "eresult": 27}, "doesn't recognise"},
		// A reason the plugin has no text for: the store's own message, else the number.
		{"STORE-TEXT", map[string]any{"detail": 44, "status": 2, "error": "Your account is locked."}, "Your account is locked."},
		{"NEGATIVE", map[string]any{"detail": -1, "status": 2}, "reason -1"},
		{"NUMBER", map[string]any{"detail": 44, "status": 2}, "44"},
		{"HEADER-ONLY", map[string]any{"no_receipt": true, "eresult": 84}, "Too many"},
		{secretCode, map[string]any{"detail": 14, "status": 2}, "doesn't recognise"},
	}
	codes := map[string]any{}
	for _, c := range cases {
		codes[c.name] = c.entry
	}
	e.setCMState("redeem_codes", codes)
	for _, c := range cases {
		err := e.call("redeem.submit", map[string]any{"code": c.name}, nil)
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if got := e.rpcCode(err); got != -32000 || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: code %d, %q; want -32000 with %q", c.name, got, err, c.want)
		}
		if strings.Contains(err.Error(), secretCode) {
			t.Errorf("the refusal repeats the code: %q", err)
		}
	}
	e.noCodeOnDisk(secretCode)
	// A refused login under the code's own call still asks for the login.
	e.setCMState("redeem_codes", map[string]any{"LOGIN": map[string]any{"no_receipt": true, "eresult": 27}})
	if got := e.rpcCode(e.call("redeem.submit", map[string]any{"code": "LOGIN"}, nil)); got != -32001 {
		t.Errorf("expired login: code %d, want -32001", got)
	}
}

// When Steam gives no verdict the code may have been used up, so the answer
// says to check the library: never "accepted", never "refused".
func TestSteamRedeemWithoutAVerdict(t *testing.T) {
	e := setup(t)
	e.login()
	codes := map[string]any{
		secretCode:   map[string]any{"drop": true},
		"NO-RECEIPT": map[string]any{"no_receipt": true},
		"PENDING":    map[string]any{"status": 22},
		"TIMEOUT":    map[string]any{"detail": 4, "status": 2},
		"TIMEOUT-H":  map[string]any{"no_receipt": true, "eresult": 16},
	}
	e.setCMState("redeem_codes", codes)
	for code := range codes {
		err := e.call("redeem.submit", map[string]any{"code": code}, nil)
		if err == nil {
			t.Errorf("%s: reported as accepted", code)
			continue
		}
		if got := e.rpcCode(err); got != -32000 || !strings.Contains(err.Error(), "didn't confirm") {
			t.Errorf("%s: code %d, %q", code, got, err)
		}
	}
	e.noCodeOnDisk(secretCode)
}

// When Steam can't be reached the code never left the machine, and the
// message says so.
func TestSteamRedeemOffline(t *testing.T) {
	e := setup(t)
	e.login()
	e.setCMState("logon_eresult", 20) // ServiceUnavailable
	err := e.call("redeem.submit", map[string]any{"code": secretCode}, nil)
	if err == nil || e.rpcCode(err) != -32000 || !strings.Contains(err.Error(), "wasn't sent") {
		t.Fatalf("err = %v, want -32000 saying the code wasn't sent", err)
	}
	e.setCMState("logon_eresult", 27) // Expired
	if got := e.rpcCode(e.call("redeem.submit", map[string]any{"code": secretCode}, nil)); got != -32001 {
		t.Errorf("login refused at logon: code %d, want -32001", got)
	}
	e.noCodeOnDisk(secretCode)
}

func TestSteamRedeemNeedsACodeAndALogin(t *testing.T) {
	e := setup(t)
	for _, params := range []map[string]any{{}, {"code": "  "}, {"code": 7}} {
		if got := e.rpcCode(e.call("redeem.submit", params, nil)); got != jsonrpc.CodeInvalidParams {
			t.Errorf("%v: code %d", params, got)
		}
	}
	if got := e.rpcCode(e.call("redeem.submit", map[string]any{"code": "X"}, nil)); got != -32001 {
		t.Errorf("logged out: code %d, want -32001", got)
	}
}

// The texts follow the user's language, and a granted code drops the cached
// add-on list: the code may have been for a DLC.
func TestSteamRedeemLocaleAndDLCCache(t *testing.T) {
	t.Setenv("PLATYPUS_PLUGIN_DATA", t.TempDir())
	got := pyRun(t, `
hs.refresh_token = lambda: "tok"
hs.set_locale("fr")
hs._dlc_cache[("1", "public")] = [0, {}]
answer = {"outcome": "refused", "detail": 15}
hs.dl_run = lambda sub, req, *a, **k: answer
try:
    hs.redeem_submit({"code": "X"})
except hs.RPCError as e:
    print(e.code, e, len(hs._dlc_cache))
answer = {"outcome": "granted", "titles": ["Jeu"]}
r = hs.redeem_submit({"code": "X"})
print(r["message"], r["titles"], len(hs._dlc_cache))
`)
	want := "-32000 Ce code a déjà été utilisé. 1\n" +
		"Steam a accepté le code. Actualisez la bibliothèque si le jeu n'apparaît pas. ['Jeu'] 0"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
