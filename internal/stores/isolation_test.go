package stores

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"platypus/internal/plugins"
)

// An isolated client run (protocol 1.26) asks for the "private" network and
// may bridge one page target. Every client spec kind carries it the same
// way; a spec that asks for isolation where the core can't give it is
// refused, never run on the host network instead.
func TestValidateIsolation(t *testing.T) {
	root := t.TempDir()
	prefix := ClientPrefixDir("echo", filepath.Join(root, "prefixes"))
	binDir := filepath.Join(prefix, "drive_c", "client")
	os.MkdirAll(binDir, 0o755)
	exe := filepath.Join(binDir, "client.exe")
	os.WriteFile(exe, []byte("MZ"), 0o755)
	man := plugins.Manifest{ID: "echo", Name: "Echo"}
	folders := []string{filepath.Join(root, "Games", "echo"), prefix}

	const target = "https://client.example/overlay/"
	find := &plugins.FindSpec{Cmdline: []string{"game.exe"}}
	bridge := &plugins.ClientBridge{
		Port: 9222, Target: target, Observer: "window.__platypus('up')",
		Page: &plugins.BridgePage{URL: target + "platypus/min.html", HTML: "<p>bridge</p>"},
	}
	iso := &plugins.ClientIsolation{Network: "private", Bridge: bridge}

	launch, err := ValidateSpec(plugins.LaunchSpec{Delegate: "wine-client", Prefix: ClientPrefixKey, Exe: exe, Find: find, Isolation: iso}, man, folders, prefix)
	if err != nil {
		t.Fatalf("isolated wine-client launch: %v", err)
	}
	got := launch.Client.Wine.Isolation
	if got == nil || got.Bridge == nil || got.Bridge.Port != 9222 || got.Bridge.Target != target ||
		got.Bridge.Observer != bridge.Observer || got.Bridge.Page == nil || got.Bridge.Page.HTML != "<p>bridge</p>" {
		t.Fatalf("launch isolation = %+v, want the validated bridge", got)
	}
	run, err := ValidateClientRun(plugins.ClientRunSpec{Exe: exe, Isolation: &plugins.ClientIsolation{Network: "private"}}, man, folders, prefix)
	if err != nil || run.Isolation == nil || run.Isolation.Bridge != nil {
		t.Fatalf("isolated clientRun without a bridge: %+v, %v", run, err)
	}
	open, err := ValidateClientOpen(plugins.ClientOpenSpec{Exe: exe, Isolation: iso}, man, folders, prefix)
	if err != nil || open.Isolation == nil || open.Isolation.Bridge.Page.URL != target+"platypus/min.html" {
		t.Fatalf("isolated open spec: %+v, %v", open, err)
	}
	plain, err := ValidateClientOpen(plugins.ClientOpenSpec{Exe: exe}, man, folders, prefix)
	if err != nil || plain.Isolation != nil {
		t.Fatalf("open spec without isolation: %+v, %v", plain, err)
	}
	if open.Isolation.PlainWine || run.Isolation.PlainWine {
		t.Fatal("plain wine without isolation.wine")
	}
	// A bridged isolated client reports its game over the bridge: find is
	// optional; without a bridge it is still required.
	launch, err = ValidateSpec(plugins.LaunchSpec{Delegate: "wine-client", Prefix: ClientPrefixKey, Exe: exe, Isolation: iso}, man, folders, prefix)
	if err != nil || launch.Client.Find != nil {
		t.Fatalf("bridged launch without find: %+v, %v", launch, err)
	}
	if _, err := ValidateSpec(plugins.LaunchSpec{Delegate: "wine-client", Prefix: ClientPrefixKey, Exe: exe,
		Isolation: &plugins.ClientIsolation{Network: "private"}}, man, folders, prefix); err == nil {
		t.Fatal("an isolated launch without a bridge or find was accepted")
	}
	// isolation.wine "plain": the client runs on the runner's own wine.
	plainIso := *iso
	plainIso.Wine = "plain"
	launch, err = ValidateSpec(plugins.LaunchSpec{Delegate: "wine-client", Prefix: ClientPrefixKey, Exe: exe, Find: find, Isolation: &plainIso}, man, folders, prefix)
	if err != nil || !launch.Client.Wine.Isolation.PlainWine || launch.Client.Wine.Isolation.Bridge == nil {
		t.Fatalf("plain-wine launch: %+v, %v", launch, err)
	}
	run, err = ValidateClientRun(plugins.ClientRunSpec{Exe: exe, Isolation: &plugins.ClientIsolation{Network: "private", Wine: "plain"}}, man, folders, prefix)
	if err != nil || !run.Isolation.PlainWine {
		t.Fatalf("plain-wine clientRun: %+v, %v", run, err)
	}

	with := func(edit func(b *plugins.ClientBridge)) *plugins.ClientIsolation {
		b := *bridge
		page := *bridge.Page
		b.Page = &page
		edit(&b)
		return &plugins.ClientIsolation{Network: "private", Bridge: &b}
	}
	for name, iso := range map[string]*plugins.ClientIsolation{
		"no network":       {},
		"host network":     {Network: "host"},
		"unknown wine":     {Network: "private", Wine: "proton"},
		"port 0":           with(func(b *plugins.ClientBridge) { b.Port = 0 }),
		"port too big":     with(func(b *plugins.ClientBridge) { b.Port = 70000 }),
		"relative target":  with(func(b *plugins.ClientBridge) { b.Target = "/overlay/" }),
		"file target":      with(func(b *plugins.ClientBridge) { b.Target = "file:///overlay/" }),
		"huge target":      with(func(b *plugins.ClientBridge) { b.Target = target + strings.Repeat("a", maxBridgeTarget) }),
		"huge observer":    with(func(b *plugins.ClientBridge) { b.Observer = strings.Repeat("a", maxBridgeObserver+1) }),
		"page elsewhere":   with(func(b *plugins.ClientBridge) { b.Page.URL = "https://other.example/min.html" }),
		"empty page":       with(func(b *plugins.ClientBridge) { b.Page.HTML = "" }),
		"huge page":        with(func(b *plugins.ClientBridge) { b.Page.HTML = strings.Repeat("a", maxBridgePage+1) }),
		"page without url": with(func(b *plugins.ClientBridge) { b.Page.URL = "" }),
	} {
		if _, err := ValidateClientOpen(plugins.ClientOpenSpec{Exe: exe, Isolation: iso}, man, folders, prefix); err == nil {
			t.Errorf("open spec, %s: accepted", name)
		}
		if _, err := ValidateClientRun(plugins.ClientRunSpec{Exe: exe, Isolation: iso}, man, folders, prefix); err == nil {
			t.Errorf("clientRun, %s: accepted", name)
		}
		if _, err := ValidateSpec(plugins.LaunchSpec{Delegate: "wine-client", Prefix: ClientPrefixKey, Exe: exe, Find: find, Isolation: iso}, man, folders, prefix); err == nil {
			t.Errorf("wine-client launch, %s: accepted", name)
		}
	}

	// A broken isolation fails before the client is set up, too.
	missing := filepath.Join(binDir, "not-installed.exe")
	bad := &plugins.ClientIsolation{Network: "host"}
	if _, err := ValidateClientOpen(plugins.ClientOpenSpec{Exe: missing, Isolation: bad}, man, folders, prefix); err == nil || !strings.Contains(err.Error(), "isolation") {
		t.Errorf("open spec, broken isolation before setup: %v", err)
	}
	if _, err := ValidateSpec(plugins.LaunchSpec{Delegate: "wine-client", Prefix: ClientPrefixKey, Exe: missing, Find: find, Isolation: bad}, man, folders, prefix); err == nil || !strings.Contains(err.Error(), "isolation") {
		t.Errorf("wine-client launch, broken isolation before setup: %v", err)
	}

	// Only a wine-client launch runs a client the core can isolate.
	for name, spec := range map[string]plugins.LaunchSpec{
		"direct":       {Exe: exe, Isolation: iso},
		"store-client": {Delegate: "store-client", Command: []string{"true"}, Isolation: iso},
	} {
		if _, err := ValidateSpec(spec, man, folders, prefix); err == nil || !strings.Contains(err.Error(), "isolation") {
			t.Errorf("%s launch with isolation: got %v, want a refusal", name, err)
		}
	}
}
