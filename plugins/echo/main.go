// Command platypus-echo is a fake store plugin for tests and for trying the
// plugin UI without a real store: a login that accepts the code "letmein", a
// small library, installs that write a tiny shell-script "game" with fake
// progress, and launch specs for each launch path. It never downloads
// anything.
//
// Install it with plugins/install.sh echo.
//
// Library:
//
//	tiny     native script, installs in ~1 s
//	slow     native script, installs in ~20 s (try cancel)
//	huge     claims 32 PiB, so the free-space check refuses it
//	flaky    the plugin crashes once mid-install, then resumes
//	client   always installed; "launches" through a store client (a sleep whose
//	         command line is unique to this plugin process)
//	wine     always installed; launches through a fake store client in a
//	         Platypus-managed prefix (protocol 1.20): run client.setup first,
//	         then launch; the fake client is a shell script standing in for
//	         the real client executable (Wine isn't available in tests)
//	escape   always installed outside the install folder; Platypus must refuse it
//	ana, ben borrowed from the family (family.go): installed, launched through a store client
//	shared   lent by ana and ben, whose copies differ (family.go): the user picks one
//	renderers native script with three launch entries (launchchoices.go): the user picks one
//
// Besides the store protocol it answers echo (returns its params), pid and
// crash (exits without answering). It exits when stdin closes.
//
// Capability knobs: echo is the test store for the capability system
// (docs/plugins/protocol.md, "Capabilities"), so it can declare a capability in
// plugin.json and still switch it off, report features, narrow them per game,
// and fail a method on demand. Each knob is an environment variable, read at
// start, and can be changed while running with the `config` method:
//
//	ECHO_OFF           capabilities initialize leaves out although the manifest declares them
//	ECHO_EXTRA         capabilities initialize adds that the manifest doesn't declare (a protocol violation)
//	ECHO_FEATURES      JSON {"versions": {"channels": true}} - the features initialize reports
//	ECHO_GAME_FEATURES JSON {"tiny": ["install"]} - library.list `features` for those games
//	ECHO_UNAVAILABLE   methods that answer -32002 "unavailable right now"
//	ECHO_MISSING       methods that answer -32601 "method not found"
//	ECHO_INIT_OMIT     set: initialize leaves `capabilities` out (means "all declared")
//	ECHO_PROTOCOLS     protocol versions echo speaks (default 1.0 to 1.20); it answers the highest Platypus also offers
//	ECHO_NO_PROTOCOL   set: initialize leaves `protocol` out, like a plugin from before negotiation
//	ECHO_PROTOCOL      protocol version initialize answers whatever was negotiated (a protocol violation)
//	ECHO_FUTURE        set: initialize carries a field, and echo sends a notification, that only a newer Platypus knows
//	ECHO_FAMILY_IN_USE borrowed game ids that are in use: launching them answers -32002 (see family.go)
//	ECHO_FAMILY_WARN   seconds: launching a borrowed game also raises family.warning with that count
//	ECHO_COPY_IN_USE   member ids whose copy of a shared game is in use (launching it answers -32002)
//	ECHO_COPY_UNAVAILABLE member ids whose copy of a shared game can't be picked or launched
//	ECHO_COMPAT        JSON {"<id>": {steamAppId, platforms, drm, ...}} - game.details compat facts (compat.go, protocol 1.10)
//	ECHO_SEED          integer seed: the ECHO_GAMES extras also carry deterministic
//	                   lastPlayed/status/playtime/releaseDate/compat facts (seeded.go)
//	ECHO_FIXTURES      JSON {"<id>": {mode, log, code, afterMs, title}} - extra installed
//	                   games whose launch script runs, exits or crashes on demand (fixtures.go)
//	ECHO_TERMS_BUMP   set: the licence term of "licensed" has its next version (terms.go)
//	ECHO_TERMS_AUTH   set: game.details answers -32001 when asked for terms (a store that isn't logged in)
//	ECHO_TERMS_ASKED_ONLY set: game.details lists terms only when asked with terms:true (a store that keeps them out of the game page)
//	ECHO_AUTH_STATUS_DELAY_MS milliseconds auth.status waits before it answers (a slow login check)
//	ECHO_INSTALLER_SLEEP seconds the fake client installer waits before installing (a cancel window for client.setup tests)
//	ECHO_SETUP_CONFIRM text making client.setup ask for download confirmation (protocol 1.20)
//	ECHO_CLIENT_RUN set: game.install/game.update/game.uninstall (and game.verify, 1.29) answer a clientRun command (protocol 1.23) for the core to run in the client prefix, and echo ends the job itself as if it watched the client. Answers regardless of the negotiated protocol, so a 1.20 core run proves the rejection.
//	ECHO_CLIENT_RUN_SLEEP seconds the client-run stand-in waits before exiting (a cancel window for clientRun tests)
//	ECHO_CLIENT_RUN_OWNS set: the answer sets clientOwnsLocation (the client owns installs)
//	ECHO_CLIENT_RUN_DONE_MS milliseconds before echo ends the clientRun job itself (default 200)
//	ECHO_CLIENT_RUN_HOLD set: echo never ends the clientRun job (a hold for cancel/launch tests)
//	ECHO_CLIENT_RUN_QUIT file written on a clientRun job's job.cancel: echo asking its client to quit, as a plugin does over the page bridge (protocol 1.29)
//	ECHO_OPEN_BUSY     client.openSpec answers -32002: the client can't open right now
//	ECHO_ISOLATION     JSON isolation (protocol 1.26) added to the wine-client launch, clientRun and client.openSpec answers, whatever was negotiated (so a 1.25 core run proves the refusal)
//	ECHO_NO_FIND       when set, the wine-client launch spec has no find (an isolated client with a bridge, protocol 1.26)
//	ECHO_REFRESH_FILE  the library is one only the client reads (protocol 1.27), last read at the time in this file (refresh.go)
//	ECHO_CLIENT_STATUS_FILE  game.clientStatus answers the state written in this file (default "updating")
//
// Cloud saves (cloud.go) have their own ECHO_CLOUD* knobs, listed there, and
// social (social.go) its ECHO_SOCIAL_TICK and `config` social knobs; chat
// (chat.go, protocol 1.9) its ECHO_CHAT_TICK and `config` chat knobs.
// Verify and move (maintenance.go, protocol 1.4) need no env knobs: `config`
// {damage: {"tiny": 3}} sets the damaged files a check finds. Switch `move` off
// (ECHO_OFF=move) and Platypus moves the game folder itself and sends
// game.relocated, which echo accepts.
//
// `config` takes {off, extra, features, gameFeatures, unavailable, missing,
// initOmit, damage, familyInUse, familyWarn, copyInUse,
// copyUnavailable, settingsRefuse, settingsDelayMs} (absent keys are left alone) and answers what settings.apply
// last received (settings.go), so tests can read the values back. `calls`
// returns how many times each method was received, so tests can tell a cached
// -32601 from a retry. `bridgeSeen` returns the client.bridge* and
// job.termsAccepted notifications the core sent (protocol 1.26), in order,
// as {method, params}.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type message struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  any              `json:"result,omitempty"`
	Error   *rpcError        `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

const (
	codeAuthRequired = -32001
	codeUnavailable  = -32002
)

type game struct {
	title    string
	size     int64 // download == disk size
	steps    int
	stepMs   int
	native   bool
	note     string
	external string // always installed here, outside Platypus's folder
	client   bool
	wine     bool   // launches through a store client in a Platypus-managed prefix (protocol 1.20)
	details  bool   // answers game.details with store metadata
	terms    bool   // lists terms in game.details (terms.go)
	lentBy   string // a family member's game: installed, launched through the client (family.go)
}

var games = map[string]game{
	"tiny":   {title: "Echo Tiny", size: 3 << 20, steps: 10, stepMs: 100, native: true, details: true},
	"slow":   {title: "Echo Slow", size: 40 << 20, steps: 100, stepMs: 200, native: true},
	"huge":   {title: "Echo Huge", size: 32 << 50, steps: 10, stepMs: 100, native: true},
	"flaky":  {title: "Echo Flaky", size: 8 << 20, steps: 20, stepMs: 100, native: true, note: "The plugin crashes once while installing this."},
	"client": {title: "Echo Client", client: true, note: "Launches through a store client (a 5 s sleep)."},
	"wine":   {title: "Echo Wine Game", wine: true, note: "Launches through a fake store client in a Platypus-managed prefix (the client stays up, protocol 1.20)."},
	"escape": {title: "Echo Escape", external: "/usr/bin", note: "Installed outside the plugin's folder: Platypus must refuse to launch it."},
	"ana":    {title: "Echo Borrowed Quest", lentBy: "ana", native: true},
	"ben":    {title: "Echo Borrowed Kart", lentBy: "ben", native: true},
	// lentBy is the copy a game is played from until the user picks another.
	"shared": {title: "Echo Shared Racer", lentBy: "ana", native: true},
	// "licensed" lists two terms to accept before an install (terms.go).
	"licensed":  {title: "Echo Licensed", size: 4 << 20, steps: 10, stepMs: 100, native: true, details: true, terms: true},
	"renderers": {title: "Echo Renderers", size: 3 << 20, steps: 10, stepMs: 100, native: true},
}

var order = []string{"tiny", "slow", "huge", "flaky", "client", "wine", "escape", "ana", "ben", "shared", "licensed", "renderers"}

// state is persisted in $PLATYPUS_PLUGIN_DATA/state.json.
type state struct {
	LoggedIn  bool              `json:"loggedIn"`
	Installed map[string]string `json:"installed"` // id → install path
	Partial   map[string]int64  `json:"partial"`   // id → bytes done (resume)
	Crashed   map[string]bool   `json:"crashed"`
	// Versions is the version echo installed, by game id; Unlocked remembers
	// the channels whose password was accepted ("game/channel"). The password
	// itself is not kept: echo only compares it.
	Versions map[string]versionRec `json:"versions"`
	Unlocked map[string]bool       `json:"unlocked"`
	// Damage is how many files a check finds damaged, by game id (the
	// `damage` knob; see maintenance.go).
	Damage map[string]int `json:"damage"`
	// Options are the install-option choices of each installed game (options.go).
	Options map[string]optionRec `json:"options"`
	// PreferredCopy is the member whose copy of a shared game the user picked,
	// by game id (family.setPreferredCopy).
	PreferredCopy map[string]string `json:"preferredCopy"`
	// AcceptedTerms are the "id@version" terms the user accepted, by game id
	// (game.acceptTerms, terms.go).
	AcceptedTerms map[string][]string `json:"acceptedTerms"`
	// ClientPrefix remembers where client.setup installed the fake store
	// client, for cores that don't pass the prefix in game.launchSpec.
	ClientPrefix string `json:"clientPrefix,omitempty"`
}

var (
	outMu   sync.Mutex
	out     = json.NewEncoder(os.Stdout)
	stMu    sync.Mutex
	st      = state{Installed: map[string]string{}, Partial: map[string]int64{}, Crashed: map[string]bool{}, Options: map[string]optionRec{}}
	jobsMu  sync.Mutex
	cancels = map[string]chan struct{}{}
)

// knobs are the capability test settings (see the package comment).
type knobs struct {
	// ClientRunSize is the size of a clientRun answer (protocol 1.23), none when 0.
	ClientRunSize int64
	Off           []string                   `json:"off"`
	Extra         []string                   `json:"extra"`
	Features      map[string]map[string]bool `json:"features"`
	GameFeatures  map[string][]string        `json:"gameFeatures"`
	Unavailable   []string                   `json:"unavailable"`
	Missing       []string                   `json:"missing"`
	InitOmit      bool                       `json:"initOmit"`
	// FamilyInUse are borrowed game ids in use; FamilyWarn is the seconds a
	// family.warning counts down from when a borrowed game launches (0: none).
	FamilyInUse []string `json:"familyInUse"`
	FamilyWarn  int      `json:"familyWarn"`
	// CopyInUse and CopyUnavailable are member ids whose copy of a shared game
	// is in use, or can't be borrowed right now.
	CopyInUse       []string `json:"copyInUse"`
	CopyUnavailable []string `json:"copyUnavailable"`
	// TermsBump makes the licence term of "licensed" its next version (terms.go).
	TermsBump bool `json:"termsBump"`
	// TermsAuth makes game.details answer auth-required when it is asked
	// for terms (a store that isn't logged in), and leaves it alone
	// otherwise (terms.go).
	TermsAuth bool `json:"termsAuth"`
	// TermsAskedOnly lists a game's terms only when asked with terms:true
	// (terms.go): a game page's game.details carries none, like a store
	// that keeps the terms out of it.
	TermsAskedOnly bool `json:"termsAskedOnly"`
	// SettingsRefuse makes settings.apply answer an error; SettingsDelayMs holds
	// settings.apply that many milliseconds first (settings.go).
	SettingsRefuse  bool `json:"settingsRefuse"`
	SettingsDelayMs int  `json:"settingsDelayMs"`
}

// defaultProtocols is what echo speaks: every revision through 1.29, so it
// meets the highest one Platypus offers (the negotiation picks the best both
// speak).
var defaultProtocols = []string{"1.0", "1.1", "1.2", "1.3", "1.4", "1.5", "1.6", "1.7", "1.8", "1.9", "1.10", "1.11", "1.12", "1.13", "1.14", "1.15", "1.16", "1.17", "1.18", "1.19", "1.20", "1.21", "1.22", "1.23", "1.24", "1.25", "1.26", "1.27", "1.28", "1.29"}

var (
	knobMu  sync.Mutex
	kn      knobs
	callsMu sync.Mutex
	calls   = map[string]int{}
)

func csv(name string) []string {
	var out []string
	for _, f := range strings.Split(os.Getenv(name), ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func loadKnobs() {
	kn = knobs{Off: csv("ECHO_OFF"), Extra: csv("ECHO_EXTRA"), Unavailable: csv("ECHO_UNAVAILABLE"),
		Missing: csv("ECHO_MISSING"), InitOmit: os.Getenv("ECHO_INIT_OMIT") != "",
		FamilyInUse: csv("ECHO_FAMILY_IN_USE"), CopyInUse: csv("ECHO_COPY_IN_USE"), CopyUnavailable: csv("ECHO_COPY_UNAVAILABLE"),
		TermsBump: os.Getenv("ECHO_TERMS_BUMP") != "", TermsAuth: os.Getenv("ECHO_TERMS_AUTH") != "", TermsAskedOnly: os.Getenv("ECHO_TERMS_ASKED_ONLY") != ""}
	kn.FamilyWarn, _ = strconv.Atoi(os.Getenv("ECHO_FAMILY_WARN"))
	if v := os.Getenv("ECHO_FEATURES"); v != "" {
		_ = json.Unmarshal([]byte(v), &kn.Features)
	}
	if v := os.Getenv("ECHO_GAME_FEATURES"); v != "" {
		_ = json.Unmarshal([]byte(v), &kn.GameFeatures)
	}
}

// configure applies a `config` request: only the keys present change.
func configure(raw json.RawMessage) {
	var present map[string]json.RawMessage
	_ = json.Unmarshal(raw, &present)
	knobMu.Lock()
	defer knobMu.Unlock()
	set := func(key string, dst any) {
		if v, ok := present[key]; ok {
			_ = json.Unmarshal(v, dst)
		}
	}
	set("off", &kn.Off)
	set("extra", &kn.Extra)
	set("features", &kn.Features)
	set("gameFeatures", &kn.GameFeatures)
	set("unavailable", &kn.Unavailable)
	set("missing", &kn.Missing)
	set("initOmit", &kn.InitOmit)
	set("familyInUse", &kn.FamilyInUse)
	set("familyWarn", &kn.FamilyWarn)
	set("copyInUse", &kn.CopyInUse)
	set("copyUnavailable", &kn.CopyUnavailable)
	set("termsBump", &kn.TermsBump)
	set("termsAuth", &kn.TermsAuth)
	set("termsAskedOnly", &kn.TermsAskedOnly)
	set("settingsRefuse", &kn.SettingsRefuse)
	set("settingsDelayMs", &kn.SettingsDelayMs)
	set("clientRunSize", &kn.ClientRunSize)
}

// manifestCapabilities reads the capabilities plugin.json declares; Platypus runs
// the plugin from its folder.
func manifestCapabilities() []string {
	var m struct {
		Capabilities []string `json:"capabilities"`
	}
	if data, err := os.ReadFile("plugin.json"); err == nil && json.Unmarshal(data, &m) == nil {
		return m.Capabilities
	}
	return []string{"library", "install", "launch", "auth", "discard"}
}

// manifestAccepts reports whether plugin.json declares protocol version v: in
// its list, inside its range, or (a legacy manifest with only "api") 1.0.
func manifestAccepts(v string) bool {
	var m struct {
		Protocol struct {
			Versions json.RawMessage `json:"versions"`
		} `json:"protocol"`
	}
	data, err := os.ReadFile("plugin.json")
	if err != nil || json.Unmarshal(data, &m) != nil || len(m.Protocol.Versions) == 0 {
		return v == "1.0" || err != nil
	}
	var list []string
	if json.Unmarshal(m.Protocol.Versions, &list) == nil {
		return slices.Contains(list, v)
	}
	var rng struct{ Min, Max string }
	if json.Unmarshal(m.Protocol.Versions, &rng) != nil {
		return false
	}
	return (rng.Min == "" || !versionLess(v, rng.Min)) && (rng.Max == "" || !versionLess(rng.Max, v))
}

// negotiate answers the highest protocol version that echo speaks, its
// manifest declares and Platypus offered ("major.minor", compared numerically).
func negotiate(offered []string) (string, bool) {
	speaks := csv("ECHO_PROTOCOLS")
	if len(speaks) == 0 {
		speaks = defaultProtocols
	}
	best, found := "", false
	for _, o := range offered {
		if slices.Contains(speaks, o) && manifestAccepts(o) && (!found || versionLess(best, o)) {
			best, found = o, true
		}
	}
	return best, found
}

func versionLess(a, b string) bool {
	var a1, a2, b1, b2 int
	fmt.Sscanf(a, "%d.%d", &a1, &a2)
	fmt.Sscanf(b, "%d.%d", &b1, &b2)
	return a1 < b1 || (a1 == b1 && a2 < b2)
}

func initializeResult(p params) (map[string]any, error) {
	knobMu.Lock()
	defer knobMu.Unlock()
	res := map[string]any{"name": "Echo (test plugin)", "version": ownManifest().Version, "api": 1, "missing": []any{}}
	loc := strings.TrimSpace(p.Locale)
	if loc == "" {
		loc = "en"
	}
	setLocale(loc)
	if os.Getenv("ECHO_NO_PROTOCOL") == "" {
		picked, ok := negotiate(p.Protocols)
		if v := os.Getenv("ECHO_PROTOCOL"); v != "" {
			picked, ok = v, true
		}
		if !ok {
			return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("no protocol version in common with Platypus's %v", p.Protocols)}
		}
		res["protocol"] = picked
	}
	if os.Getenv("ECHO_FUTURE") != "" {
		res["flux"] = map[string]any{"capacitor": true}
	}
	if !kn.InitOmit {
		caps := []string{}
		for _, c := range manifestCapabilities() {
			if !slices.Contains(kn.Off, c) {
				caps = append(caps, c)
			}
		}
		res["capabilities"] = append(caps, kn.Extra...)
	}
	if kn.Features != nil {
		res["features"] = kn.Features
		return res, nil
	}
	features := map[string]map[string]bool{}
	if caps, _ := res["capabilities"].([]string); slices.Contains(caps, "versions") {
		features["versions"] = versionsFeatures()
	}
	if refreshFile() != "" {
		features["library"] = map[string]bool{"clientRefresh": true}
	}
	if len(features) > 0 {
		res["features"] = features
	}
	return res, nil
}

// forced says whether a test knob makes this method fail, and how.
func forced(method string) error {
	knobMu.Lock()
	defer knobMu.Unlock()
	switch {
	case slices.Contains(kn.Missing, method):
		return &rpcError{Code: -32601, Message: "method not found: " + method}
	case slices.Contains(kn.Unavailable, method):
		return &rpcError{Code: codeUnavailable, Message: "Echo can't do that right now: the fake service is down (test knob)"}
	}
	return nil
}

func gameFeatures(id string) (list []string, set bool) {
	knobMu.Lock()
	defer knobMu.Unlock()
	list, set = kn.GameFeatures[id]
	if list == nil {
		list = []string{}
	}
	return list, set
}

func send(m message) {
	m.JSONRPC = "2.0"
	outMu.Lock()
	defer outMu.Unlock()
	_ = out.Encode(m)
}

func notify(method string, params any) {
	raw, _ := json.Marshal(params)
	send(message{Method: method, Params: raw})
}

func statePath() string {
	dir := os.Getenv("PLATYPUS_PLUGIN_DATA")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "state.json")
}

func load() {
	if p := statePath(); p != "" {
		if data, err := os.ReadFile(p); err == nil {
			_ = json.Unmarshal(data, &st)
		}
	}
	if st.Installed == nil {
		st.Installed = map[string]string{}
	}
	if st.Partial == nil {
		st.Partial = map[string]int64{}
	}
	if st.Crashed == nil {
		st.Crashed = map[string]bool{}
	}
	if st.Versions == nil {
		st.Versions = map[string]versionRec{}
	}
	if st.Unlocked == nil {
		st.Unlocked = map[string]bool{}
	}
	if st.Damage == nil {
		st.Damage = map[string]int{}
	}
	if st.Options == nil {
		st.Options = map[string]optionRec{}
	}
	if st.PreferredCopy == nil {
		st.PreferredCopy = map[string]string{}
	}
}

// save writes the state. Callers hold stMu.
func save() {
	if p := statePath(); p != "" {
		data, _ := json.MarshalIndent(st, "", "  ")
		_ = os.WriteFile(p, data, 0o600)
	}
}

func main() {
	load()
	loadKnobs()
	loadLocales()
	loadCloud()
	loadSocial()
	loadChat()
	loadCompat()
	loadFixtures()
	// Fixture games (fixtures.go) join the library when ECHO_FIXTURES names
	// them; the seeded bulk facts (seeded.go) need no setup.
	// The local test storefront (issue #17): serving it from startup means
	// the embedded store view finds it even when no game page was opened
	// first. A taken port only means no local storefront this run.
	go storeBaseURL()
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64<<10), 32<<20)
	for in.Scan() {
		var m message
		if err := json.Unmarshal(in.Bytes(), &m); err != nil {
			send(message{Error: &rpcError{Code: -32700, Message: err.Error()}})
			continue
		}
		if m.ID == nil {
			handleNotification(m.Method, m.Params)
			continue // notifications need no answer
		}
		go handle(m)
	}
}

// bridgeSeen records the client.bridge* and job.termsAccepted
// notifications the core sent (protocol 1.26), for the `bridgeSeen` test
// method.
var (
	bridgeMu   sync.Mutex
	bridgeSeen = []map[string]any{}
)

// handleNotification applies core→plugin notifications that carry no reply.
// locale.changed (protocol 1.14) keeps the plugin's texts in the user's
// language without a restart.
func handleNotification(method string, raw json.RawMessage) {
	if strings.HasPrefix(method, "client.bridge") || method == "job.termsAccepted" {
		bridgeMu.Lock()
		bridgeSeen = append(bridgeSeen, map[string]any{"method": method, "params": raw})
		bridgeMu.Unlock()
		return
	}
	if method != "locale.changed" {
		return
	}
	var p struct {
		Locale string `json:"locale"`
	}
	_ = json.Unmarshal(raw, &p)
	setLocale(p.Locale)
}

func handle(m message) {
	result, err := dispatch(m.Method, m.Params)
	resp := message{ID: m.ID, Result: result}
	var re *rpcError
	switch {
	case errors.As(err, &re):
		resp.Error, resp.Result = re, nil
	case err != nil:
		resp.Error, resp.Result = &rpcError{Code: -32000, Message: err.Error()}, nil
	case result == nil:
		resp.Result = struct{}{}
	}
	send(resp)
}

func (e *rpcError) Error() string { return e.Message }

type params struct {
	Ctx        json.RawMessage   `json:"ctx"`     // cloud.*: the CloudContext
	Choices    map[string]string `json:"choices"` // cloud.resolve
	Via        string            `json:"via"`     // game.launchSpec: "client"
	ID         string            `json:"id"`
	JobID      string            `json:"jobId"`
	InstallDir string            `json:"installDir"`
	Preview    bool              `json:"preview"`
	// Terms is game.details asking for the terms (protocol 1.11): Platypus
	// reads them only before an install or update, never for a game page.
	Terms bool `json:"terms"`
	// Executable is the user's per-game executable override (protocol 1.15):
	// the plugin answers with a direct spec for that file.
	Executable string `json:"executable"`
	// Choice is the launch entry to start (game.launchSpec, protocol 1.28).
	Choice    string            `json:"choice"`
	Fields    map[string]string `json:"fields"`
	Protocols []string          `json:"protocols"` // initialize: the versions Platypus speaks
	Locale    string            `json:"locale"`    // initialize (1.14): the user's BCP 47 locale
	Games     []json.RawMessage `json:"games"`

	// family.setPreferredCopy: the owner whose copy of the game is picked.
	OwnerID string `json:"ownerId"`

	// settings.apply: the values, and the store's game id for a per-game one.
	Values map[string]any `json:"values"`
	GameID string         `json:"gameId"`

	// versions.* and the target of game.install/game.update.
	Target   *targetParam  `json:"target"`
	Channel  string        `json:"channel"`
	Password string        `json:"password"`
	Ledger   []ledgerParam `json:"ledger"`
	Pinned   *pinParam     `json:"pinned"`

	// redeem.submit (protocol 1.7).
	Code string `json:"code"`

	// game.verify and game.move (protocol 1.4).
	Repair bool   `json:"repair"`
	From   string `json:"from"`
	To     string `json:"to"`
	// client.setup and game.launchSpec (protocol 1.20): the Platypus-managed
	// client prefix. The core creates the folder and passes it in; echo only
	// writes into it.
	Prefix string `json:"prefix"`
	// options of game.installSize, game.install and game.update.
	Options map[string]any `json:"options"`
	// social.setStatus: the status to set.
	State string `json:"state"`
}

func dispatch(method string, raw json.RawMessage) (any, error) {
	var p params
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &p)
	}
	callsMu.Lock()
	calls[method]++
	callsMu.Unlock()
	if method != "config" && method != "calls" {
		if err := forced(method); err != nil {
			return nil, err
		}
	}
	switch method {
	case "initialize":
		notify("log", map[string]string{"level": "info", "message": "echo initialized"})
		res, err := initializeResult(p)
		if err == nil && os.Getenv("ECHO_FUTURE") != "" {
			notify("future.news", map[string]any{"headline": "a newer Platypus would show this"})
		}
		return res, err
	case "config":
		configure(raw)
		configureCloud(raw)
		configureMaintenance(raw)
		configureSocial(raw)
		configureChat(raw)
		configureCompat(raw)
		return map[string]any{"settings": settingsSnapshot()}, nil
	case "calls":
		callsMu.Lock()
		defer callsMu.Unlock()
		return maps.Clone(calls), nil
	case "bridgeSeen":
		bridgeMu.Lock()
		defer bridgeMu.Unlock()
		return slices.Clone(bridgeSeen), nil
	case "echo":
		if len(raw) == 0 {
			return json.RawMessage("null"), nil
		}
		return raw, nil
	case "pid":
		return os.Getpid(), nil
	case "env":
		return map[string]string{"PYTHONDONTWRITEBYTECODE": os.Getenv("PYTHONDONTWRITEBYTECODE")}, nil
	case "crash":
		os.Exit(3)

	case "auth.status":
		if ms, err := strconv.Atoi(os.Getenv("ECHO_AUTH_STATUS_DELAY_MS")); err == nil && ms > 0 {
			time.Sleep(time.Duration(ms) * time.Millisecond) // a slow login check
		}
		stMu.Lock()
		defer stMu.Unlock()
		return authStatus(), nil
	case "auth.begin":
		return map[string]any{
			"url":          "https://example.com/platypus-echo-login",
			"instructions": text("auth_instructions"),
			"fields":       []map[string]any{{"id": "code", "label": "Code", "placeholder": "letmein"}},
		}, nil
	case "auth.complete":
		if p.Fields["code"] != "letmein" {
			return nil, &rpcError{Code: -32000, Message: "wrong code (it's letmein)"}
		}
		stMu.Lock()
		defer stMu.Unlock()
		st.LoggedIn = true
		save()
		return authStatus(), nil
	case "auth.logout":
		stMu.Lock()
		defer stMu.Unlock()
		st.LoggedIn = false
		save()
		return authStatus(), nil

	case "library.list":
		return library()
	case "game.saveContext":
		return map[string]any{"roots": map[string]string{}}, nil
	case "game.clientStatus":
		if path := os.Getenv("ECHO_CLIENT_STATUS_FILE"); path != "" {
			if data, err := os.ReadFile(path); err == nil {
				state := strings.TrimSpace(string(data))
				return map[string]any{"state": state, "label": "Echo client: " + state}, nil
			}
		}
		return map[string]any{"state": "updating", "label": "Echo client: updating"}, nil
	case "game.details":
		noteDetailsAsk(p.Terms)
		if termsRefused(p.Terms) {
			return nil, &rpcError{Code: -32001, Message: "log in to Echo first"}
		}
		g, ok := games[p.ID]
		if !ok && strings.HasPrefix(p.ID, "bulk-") {
			// The ECHO_GAMES extras have no store metadata of their own;
			// with ECHO_SEED they carry the seeded releaseDate/compat facts
			// (seeded.go), overruled by explicit ECHO_COMPAT entries.
			out := seededBulkDetails(p.ID)
			if out == nil {
				out = map[string]any{}
			}
			for k, v := range compatFor(p.ID) {
				out[k] = v
			}
			return out, nil
		}
		if !ok {
			return nil, fmt.Errorf("unknown game %q", p.ID)
		}
		// A game without metadata answers an empty object, not -32601: -32601
		// means the method isn't implemented, and Platypus would stop asking for
		// every game for the rest of the run.
		facts := compatFor(p.ID)
		out := map[string]any{}
		if g.details {
			out = map[string]any{
				"summary":     text("details_summary"),
				"screenshots": echoScreenshots(p.ID),
				"genres":      []string{"Test"},
				"developers":  []string{"Echo Software"},
				"publishers":  []string{"Echo Software"},
				"releaseDate": "2024-01-01",
				"achievements": map[string]any{
					"total": 2,
					"list": []map[string]any{
						{"id": "installed", "name": "Get installed", "description": "Install the game.", "globalPercent": 100},
						{"id": "played", "name": "Play it", "description": "Start the game once.", "globalPercent": 84.1},
					},
				},
			}
			// The game's page on the local test store (issue #17): the game
			// page offers it as "Open in store". Absent when the port is
			// taken (no local storefront then).
			if sb := storeBaseURL(); sb != "" {
				out["storeUrl"] = sb + "/store/game/" + p.ID
			}
			if g.terms && !termsOmitted(p.Terms) {
				out["terms"] = termsList(p.ID)
			}
			for k, v := range mediaFor(p.ID) {
				out[k] = v
			}
		}
		for k, v := range facts {
			out[k] = v
		}
		return out, nil
	case "game.acceptTerms":
		return acceptTerms(raw)
	case "game.options":
		return gameOptions(p)
	case "game.installSize":
		if p.ID == "" {
			return nil, &rpcError{Code: -32602, Message: "invalid params: id is required"}
		}
		g, ok := games[p.ID]
		if !ok {
			return nil, fmt.Errorf("unknown game %q", p.ID)
		}
		rec, err := parseOptions(p.ID, p.Options)
		if err != nil {
			return nil, err
		}
		size := g.size + optionsSize(rec)
		return map[string]int64{"downloadBytes": size, "diskBytes": size}, nil
	case "game.install", "game.update":
		return startInstall(p)
	case "game.uninstall":
		return startUninstall(p)
	case "game.verify":
		return startVerify(p)
	case "game.move":
		return startMove(p)
	case "game.relocated":
		return relocated(p)
	case "job.cancel":
		jobsMu.Lock()
		if c, ok := cancels[p.JobID]; ok {
			close(c)
			delete(cancels, p.JobID)
			if quit := os.Getenv("ECHO_CLIENT_RUN_QUIT"); quit != "" {
				_ = os.WriteFile(quit, nil, 0o644)
			}
		}
		jobsMu.Unlock()
		return nil, nil
	case "job.discard":
		return discardJob(p)
	case "client.setup":
		return startClientSetup(p)
	case "client.openSpec":
		return clientOpenSpec(p)
	case "client.refreshSpec":
		return clientRefreshSpec(p)
	case "game.launchSpec":
		return launchSpec(p)
	case "game.launchChoices":
		return launchChoices(p)
	case "cloud.status", "cloud.pull", "cloud.push", "cloud.resolve":
		return cloudCall(method, p)
	case "versions.list":
		return versionsList(p)
	case "versions.unlock":
		return versionsUnlock(p)
	case "social.start":
		return socialStart()
	case "social.stop":
		return socialStopped()
	case "social.state":
		return socialSnapshot()
	case "social.setStatus":
		return socialSetStatus(p)
	case "social.setPlaying":
		return socialSetPlaying(raw)
	case "chat.history":
		return chatHistory(raw)
	case "chat.send":
		return chatSend(raw)
	case "chat.markRead":
		return chatMarkRead(raw)
	case "chat.unreadCounts":
		return chatUnreadCounts()
	case "recorded":
		rec := socialRecorded().(map[string]any)
		rec["chat"] = chatRecorded()
		rec["detailsAskedTerms"] = detailsAskedTerms()
		stMu.Lock()
		rec["acceptedTerms"] = st.AcceptedTerms
		stMu.Unlock()
		return rec, nil
	case "workshop.list":
		return workshopList(p)
	case "workshop.sync":
		return startWorkshop(p)
	case "achievements.list":
		return achievementsList(p)
	case "playtime.list":
		return playtimeList()
	case "redeem.submit":
		return redeemSubmit(p)
	case "family.members":
		return familyMembers()
	case "family.setPreferredCopy":
		return setPreferredCopy(p)
	case "settings.schema":
		return settingsSchema(), nil
	case "settings.apply":
		return settingsApply(p)
	case "compat.lookup":
		if len(p.Games) == 0 {
			return nil, &rpcError{Code: -32602, Message: "invalid params: games is required"}
		}
		return map[string]any{"facts": []any{}}, nil
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + method}
}

// discardJob throws away the data a canceled install left. For this fake
// store that is the saved resume point (state.json's partial map) and the
// "crashed mid-install" memory — a canceled flaky would otherwise resume from
// its own crash rather than from what Platypus knows — as well as an install
// folder the game never finished into. A game the store still reports as
// installed is never touched: its folder lives inside the same map.
func discardJob(p params) (any, error) {
	if p.ID == "" {
		return nil, &rpcError{Code: -32602, Message: "invalid params: id is required"}
	}
	stMu.Lock()
	defer stMu.Unlock()
	dir, installed := st.Installed[p.ID]
	if !installed && filepath.IsAbs(p.InstallDir) {
		dir = filepath.Join(p.InstallDir, p.ID)
		// Only a folder the game never finished into, and never one outside
		// the install folder (the external games'/client's path).
		if real, err := filepath.EvalSymlinks(dir); err == nil && real == filepath.Join(p.InstallDir, p.ID) {
			os.RemoveAll(dir)
		}
	}
	if installed {
		return nil, nil
	}
	delete(st.Partial, p.ID)
	delete(st.Crashed, p.ID)
	save()
	return nil, nil
}

func authStatus() map[string]any {
	if st.LoggedIn {
		return map[string]any{"loggedIn": true, "user": "echo-user"}
	}
	return map[string]any{"loggedIn": false}
}

func library() (any, error) {
	stMu.Lock()
	defer stMu.Unlock()
	if !st.LoggedIn {
		return nil, &rpcError{Code: codeAuthRequired, Message: "log in to Echo first"}
	}
	var list []map[string]any
	for _, id := range order {
		g := games[id]
		path, installed := st.Installed[id]
		if g.external != "" {
			path, installed = g.external, true
		}
		if g.client || g.wine {
			installed = true
		}
		if g.lentBy != "" {
			installed = true
		}
		e := map[string]any{
			"id": id, "title": g.title, "installed": installed, "installable": g.external == "" && !g.client && !g.wine && g.lentBy == "",
			"version": "1.0", "note": g.note, "native": g.native,
		}
		if g.client || g.wine {
			e["clientLaunch"] = true
		}
		// Offline-launch fixtures (protocol 1.15, issue #44).
		if off := offlineFor(id); off != "" {
			e["offline"] = off
		}
		if cloudSyncFor(id) {
			e["cloudSync"] = true
		}
		if art := echoArtURL(id); art != "" {
			e["coverUrl"] = art
		}
		// Status and notes hints (protocol 1.16, issue #51): only tiny
		// suggests anything, and valid, so conformance exercises both
		// fields; the rest suggest nothing.
		if id == "tiny" {
			e["status"] = "playing"
			e["userNotes"] = "Echo's own suggestion for this game."
		}
		if g.lentBy != "" {
			owner := effectiveOwnerLocked(id)
			e["sharedBy"] = map[string]any{"id": owner, "name": familyName(owner)}
			e["note"] = "Lent to you by " + familyName(owner)
			if copies := copiesList(id); copies != nil {
				e["copies"] = copies
				if pref := st.PreferredCopy[id]; pref != "" {
					e["preferredCopy"] = pref
				}
			}
		}
		if rec, ok := st.Versions[id]; ok && installed {
			e["version"] = rec.Name
			e["updateAvailable"] = rec.Build != latestBuild
		}
		if f, set := gameFeatures(id); set {
			e["features"] = f
		}
		if g.size > 0 {
			e["sizeBytes"] = g.size
		}
		if installed && path != "" {
			e["installPath"] = path
		}
		list = append(list, e)
	}
	list = append(list, bulkGames()...)
	out := map[string]any{"games": list}
	if refreshFile() != "" {
		at, err := refreshedAt()
		if err != nil {
			return nil, err
		}
		out["refreshedAt"] = at
	}
	return out, nil
}

func startInstall(p params) (any, error) {
	g, ok := games[p.ID]
	if !ok || g.external != "" || g.client {
		return nil, fmt.Errorf("%q can't be installed", p.ID)
	}
	if !filepath.IsAbs(p.InstallDir) {
		return nil, fmt.Errorf("installDir %q is not absolute", p.InstallDir)
	}
	// An unpinned update stays on the channel the game was installed from
	// (like the Steam client); only a fresh install takes the default. A
	// build with no channel has none to keep.
	target := p.Target
	if target == nil {
		stMu.Lock()
		prev, installed := st.Versions[p.ID]
		stMu.Unlock()
		if installed && prev.Channel != "" {
			target = &targetParam{Channel: prev.Channel}
		}
	}
	rec, err := resolveTarget(p.ID, target)
	if err != nil {
		return nil, err
	}
	opts, err := parseOptions(p.ID, p.Options)
	if err != nil {
		return nil, err
	}
	stop := make(chan struct{})
	jobsMu.Lock()
	if _, running := cancels[p.JobID]; running {
		// Platypus resends a job with the same jobId after a crash: run it once.
		jobsMu.Unlock()
		return map[string]any{}, nil
	}
	cancels[p.JobID] = stop
	jobsMu.Unlock()
	if os.Getenv("ECHO_CLIENT_RUN") != "" {
		// The core-run client command (protocol 1.23): answered
		// regardless of the negotiated protocol, so a 1.20 core proves
		// the rejection of a clientRun it must not accept.
		return startClientRun(p, stop)
	}
	go func() {
		defer func() {
			jobsMu.Lock()
			delete(cancels, p.JobID)
			jobsMu.Unlock()
		}()
		stepMs := g.stepMs
		if v, err := strconv.Atoi(os.Getenv("ECHO_STEP_MS")); err == nil {
			stepMs = v
		}
		chunk := g.size / int64(g.steps)
		stMu.Lock()
		done := st.Partial[p.ID]
		stMu.Unlock()
		for done < g.size {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(stepMs) * time.Millisecond):
			}
			done = min(done+chunk, g.size)
			stMu.Lock()
			st.Partial[p.ID] = done
			crash := p.ID == "flaky" && !st.Crashed[p.ID] && done >= g.size/2
			if crash {
				st.Crashed[p.ID] = true
			}
			save()
			stMu.Unlock()
			if crash {
				os.Exit(4)
			}
			notify("job.progress", map[string]any{
				"jobId": p.JobID, "phase": "downloading", "bytes": done, "total": g.size,
				"speed": float64(chunk) / (float64(stepMs) / 1000),
			})
		}
		dir := filepath.Join(p.InstallDir, p.ID)
		script := "#!/bin/sh\necho \"echo game " + rec.Build + " $*\"\nsleep \"${ECHO_GAME_SECONDS:-3}\"\n"
		if f := fixtureScript(p.ID, rec.Build); f != "" {
			script = f // a fixture game runs, exits or crashes on demand (fixtures.go)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			notify("job.failed", map[string]any{"jobId": p.JobID, "error": err.Error()})
			return
		}
		if err := os.WriteFile(filepath.Join(dir, "game.sh"), []byte(script), 0o755); err != nil {
			notify("job.failed", map[string]any{"jobId": p.JobID, "error": err.Error()})
			return
		}
		stMu.Lock()
		st.Installed[p.ID] = dir
		st.Versions[p.ID] = rec
		st.Options[p.ID] = opts
		delete(st.Partial, p.ID)
		save()
		stMu.Unlock()
		notify("job.done", map[string]any{"jobId": p.JobID, "installed": installedAnswer(rec)})
	}()
	return nil, nil
}

func startUninstall(p params) (any, error) {
	if os.Getenv("ECHO_CLIENT_RUN") != "" {
		stop := make(chan struct{})
		jobsMu.Lock()
		if _, running := cancels[p.JobID]; running {
			jobsMu.Unlock()
			return map[string]any{}, nil
		}
		cancels[p.JobID] = stop
		jobsMu.Unlock()
		return startClientRun(p, stop)
	}
	stMu.Lock()
	dir, ok := st.Installed[p.ID]
	stMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%q is not installed", p.ID)
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		if err := os.RemoveAll(dir); err != nil {
			notify("job.failed", map[string]any{"jobId": p.JobID, "error": err.Error()})
			return
		}
		stMu.Lock()
		delete(st.Installed, p.ID)
		delete(st.Versions, p.ID)
		delete(st.Options, p.ID)
		save()
		stMu.Unlock()
		notify("job.done", map[string]any{"jobId": p.JobID})
	}()
	return nil, nil
}

// startClientRun answers a core-run client command (protocol 1.23): the
// stand-in the core runs under the runner in the client prefix, as part of
// this job. Echo ends the job itself after doneMs, like a watch of the
// client's state would; HOLD leaves it running for cancel/launch tests.
func startClientRun(p params, stop chan struct{}) (any, error) {
	out, err := clientRunAnswer(p)
	if err != nil || os.Getenv("ECHO_CLIENT_RUN_HOLD") != "" {
		return out, err
	}
	uninstall := p.InstallDir == ""
	owns := os.Getenv("ECHO_CLIENT_RUN_OWNS") != ""
	stMu.Lock()
	prefix := st.ClientPrefix
	stMu.Unlock()
	go func() {
		defer jobEnd(p.JobID)
		if !pause(stop, clientRunDuration()) {
			return
		}
		if uninstall {
			stMu.Lock()
			dir, ok := st.Installed[p.ID]
			if ok {
				delete(st.Installed, p.ID)
				delete(st.Versions, p.ID)
				delete(st.Options, p.ID)
			}
			save()
			stMu.Unlock()
			if ok {
				_ = os.RemoveAll(dir)
			}
			notify("job.done", map[string]any{"jobId": p.JobID})
			return
		}
		rec, err := resolveTarget(p.ID, p.Target)
		if err != nil {
			notify("job.failed", map[string]any{"jobId": p.JobID, "error": err.Error()})
			return
		}
		dir := filepath.Join(p.InstallDir, p.ID)
		if owns {
			// The client owns installs: the game lands in the client
			// prefix, never in the job's installDir.
			dir = filepath.Join(prefix, "drive_c", "echo-client", "games", p.ID)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			notify("job.failed", map[string]any{"jobId": p.JobID, "error": err.Error()})
			return
		}
		if err := os.WriteFile(filepath.Join(dir, "game.sh"), []byte("#!/bin/sh\necho \"echo game "+rec.Build+" $*\"\n"), 0o755); err != nil {
			notify("job.failed", map[string]any{"jobId": p.JobID, "error": err.Error()})
			return
		}
		stMu.Lock()
		st.Installed[p.ID] = dir
		st.Versions[p.ID] = rec
		delete(st.Partial, p.ID)
		save()
		stMu.Unlock()
		notify("job.done", map[string]any{"jobId": p.JobID, "installed": installedAnswer(rec)})
	}()
	return out, nil
}

// clientRunDuration is how long echo's client works before echo ends the job.
func clientRunDuration() time.Duration {
	if v, err := strconv.Atoi(os.Getenv("ECHO_CLIENT_RUN_DONE_MS")); err == nil && v >= 0 {
		return time.Duration(v) * time.Millisecond
	}
	return 200 * time.Millisecond
}

// clientRunAnswer writes the stand-in client and names it as the command to run.
func clientRunAnswer(p params) (map[string]any, error) {
	stMu.Lock()
	prefix := st.ClientPrefix
	stMu.Unlock()
	if prefix == "" {
		return nil, fmt.Errorf("Echo client isn't set up yet (no client prefix)")
	}
	dir := filepath.Join(prefix, "drive_c", "echo-client")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	exe := filepath.Join(dir, "client-run.sh")
	sleep := os.Getenv("ECHO_CLIENT_RUN_SLEEP")
	if sleep == "" {
		sleep = "30"
	}
	script := "#!/bin/sh\nsleep \"${ECHO_CLIENT_RUN_SLEEP:-" + sleep + "}\"\n" // the core's own environment wins
	// Renamed into place: a canceled run of the last job may still be
	// executing the old one ("text file busy").
	if err := os.WriteFile(exe+".new", []byte(script), 0o755); err != nil {
		return nil, err
	}
	if err := os.Rename(exe+".new", exe); err != nil {
		return nil, err
	}
	out := map[string]any{"clientRun": withIsolation(map[string]any{"exe": exe, "args": []string{p.ID}})}
	if os.Getenv("ECHO_CLIENT_RUN_OWNS") != "" {
		out["clientOwnsLocation"] = true
	}
	knobMu.Lock()
	defer knobMu.Unlock()
	if kn.ClientRunSize != 0 {
		out["size"] = kn.ClientRunSize
	}
	return out, nil
}

// clientSleep is the command the store client "launches" for a game reached
// through it, and the string the core finds that game by (find.cmdline →
// session.FindByCmdline, a scan of /proc). It carries this plugin process's
// pid so the marker is unique to this plugin instance: two runs of the tests
// each start their own echo plugin, and one must never find the other's
// launch (issue #112).
var clientSleep = fmt.Sprintf("5.%d", os.Getpid())

func launchSpec(p params) (any, error) {
	g, ok := games[p.ID]
	if !ok {
		return nil, fmt.Errorf("unknown game %q", p.ID)
	}
	// The user's per-game executable override (protocol 1.15): answer with
	// a direct spec for that file. The core sends it instead of bypassing
	// the plugin.
	if p.Executable != "" {
		if !filepath.IsAbs(p.Executable) {
			return nil, fmt.Errorf("executable %q must be an absolute path", p.Executable)
		}
		return map[string]any{"exe": p.Executable}, nil
	}
	if g.lentBy != "" {
		stMu.Lock()
		owner := effectiveOwnerLocked(p.ID)
		stMu.Unlock()
		if err := borrowedLaunch(p.ID, owner); err != nil {
			return nil, err
		}
	}
	switch {
	case g.wine:
		return wineLaunchSpec(p)
	case g.client || g.lentBy != "" || p.Via == "client":
		return map[string]any{
			"delegate": "store-client", "client": "Echo client",
			"command": []string{"sleep", clientSleep},
			"find":    map[string]any{"cmdline": []string{"sleep\x00" + clientSleep}},
		}, nil
	case g.external != "":
		return map[string]any{"exe": filepath.Join(g.external, "true")}, nil
	}
	stMu.Lock()
	dir, installed := st.Installed[p.ID]
	stMu.Unlock()
	if !installed {
		return nil, fmt.Errorf("%s is not installed", g.title)
	}
	token := "preview"
	if !p.Preview {
		token = fmt.Sprintf("s3cret-%d", time.Now().UnixNano())
	}
	out := map[string]any{
		"exe":    filepath.Join(dir, "game.sh"),
		"args":   []string{"--from-echo", "-AUTH_PASSWORD=" + token},
		"cwd":    dir,
		"env":    map[string]string{"ECHO_GAME": "1"},
		"redact": []string{"-AUTH_PASSWORD="},
	}
	if arg := choiceArg(p); arg != "" {
		out["args"] = append([]string{arg}, out["args"].([]string)...)
	}
	// A wine fixture launches through the runner so the core creates a
	// prefix for it (issue #69); native fixtures run directly as before.
	if spec, ok := fixtureSpecs[p.ID]; ok && spec.Wine {
		out["needsWine"] = true
	}
	return out, nil
}

// wineClientSleep is the marker the fake store client runs its "game" with
// (find.cmdline → session.FindByCmdline, a scan of /proc). Like clientSleep
// it carries this plugin process's pid so one test run never finds another's
// launch (issue #112).
var wineClientSleep = fmt.Sprintf("7.%d", os.Getpid())

// wineClientExe is the fake client executable the installer writes, relative
// to the client prefix.
const wineClientExe = "drive_c/echo-client/echo-client.sh"

// wineLaunchSpec answers a wine-client launch (protocol 1.20): the core runs
// the client executable under the runner in its own prefix and follows the
// game through find. The core passes the prefix in; the remembered one from
// client.setup covers cores that don't.
func wineLaunchSpec(p params) (any, error) {
	prefix := p.Prefix
	if prefix == "" {
		stMu.Lock()
		prefix = st.ClientPrefix
		stMu.Unlock()
	}
	if prefix == "" {
		return nil, fmt.Errorf("Echo client isn't set up yet (no client prefix)")
	}
	spec := withIsolation(map[string]any{
		"delegate": "wine-client", "client": "Echo client",
		"exe": filepath.Join(prefix, wineClientExe), "args": []string{wineClientSleep},
		"prefix":       "client",
		"find":         map[string]any{"cmdline": []string{"sleep\x00" + wineClientSleep}},
		"startTimeout": 60,
	})
	if os.Getenv("ECHO_NO_FIND") != "" {
		delete(spec, "find") // an isolated client reporting its game over the bridge
	}
	return spec, nil
}

// withIsolation adds ECHO_ISOLATION (protocol 1.26) to a client spec.
func withIsolation(spec map[string]any) map[string]any {
	if raw := os.Getenv("ECHO_ISOLATION"); raw != "" {
		spec["isolation"] = json.RawMessage(raw)
	}
	return spec
}

// startClientSetup answers client.setup (protocol 1.20) with the installer
// spec the core runs: a shell script standing in for the real client
// installer (Wine isn't available in tests, so it runs natively). The core
// runs it under the runner in the prefix, then launches the client it
// installs. ECHO_INSTALLER_SLEEP delays the installer (a cancel window for
// tests); ECHO_SETUP_CONFIRM makes the answer ask for download confirmation.
func startClientSetup(p params) (any, error) {
	// jobId is empty when the core inspects the installer (SetupClient's
	// confirmation check) without queueing a job.
	if !filepath.IsAbs(p.Prefix) {
		return nil, &rpcError{Code: -32602, Message: "invalid params: prefix is required"}
	}
	script := "#!/bin/sh\n" +
		"# Echo's fake client installer (protocol 1.20): waits, then installs the fake client.\n" +
		"sleep \"${ECHO_INSTALLER_SLEEP:-0}\"\n" +
		"prefix=\"$1\"\n" +
		"mkdir -p \"$prefix/drive_c/echo-client\"\n" +
		"cat > \"$prefix/drive_c/echo-client/echo-client.sh\" <<'CLIENT_EOF'\n" +
		"#!/bin/sh\n" +
		"# Echo's fake store client: runs the \"game\" (sleep carrying the find marker)\n" +
		"# as a child and waits for it, so stopping the game never kills the client.\n" +
		"# The client stays up afterwards like a real one; the core never kills\n" +
		"# it on a game stop (the tests kill it themselves).\n" +
		"echo \"client up $1\"\n" +
		"sleep \"$1\" &\n" +
		"wait $!\n" +
		"exec sleep 300\n" +
		"CLIENT_EOF\n" +
		"chmod +x \"$prefix/drive_c/echo-client/echo-client.sh\"\n"
	dir := filepath.Join(p.Prefix, "drive_c", "echo-installer")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	exe := filepath.Join(dir, "install-echo-client.sh")
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		return nil, err
	}
	stMu.Lock()
	st.ClientPrefix = p.Prefix
	save()
	stMu.Unlock()
	out := map[string]any{"exe": exe, "args": []string{p.Prefix}, "size": int64(8 << 20)}
	if confirm := os.Getenv("ECHO_SETUP_CONFIRM"); confirm != "" {
		out["confirm"] = confirm
	}
	return out, nil
}

// clientOpenSpec answers client.openSpec (protocol 1.25) with the fake
// client the setup installed: the core runs it with no game, tracked like a
// client session. Answered without preflighting: a missing client exe is the
// core's client.notSetUp, not a plugin error.
func clientOpenSpec(p params) (any, error) {
	prefix := p.Prefix
	if prefix == "" {
		stMu.Lock()
		prefix = st.ClientPrefix
		stMu.Unlock()
	}
	if prefix == "" {
		return nil, &rpcError{Code: -32602, Message: "invalid params: prefix is required"}
	}
	if os.Getenv("ECHO_OPEN_BUSY") != "" {
		return nil, &rpcError{Code: -32002, Message: "the client is still finishing"}
	}
	return withIsolation(map[string]any{"exe": filepath.Join(prefix, wineClientExe)}), nil
}

// echoScreenshots are the screenshots a game page shows for an echo game: six
// images from echo's own local server (no network), so the thumbnail strip is
// wider than the page at 1024 px.
func echoScreenshots(id string) []string {
	bulkOnce.Do(startCoverServer)
	if bulkBase == "" {
		return nil
	}
	seed := len(id)
	out := make([]string, 0, 6)
	for i := 1; i <= 6; i++ {
		out = append(out, fmt.Sprintf("%s/shot/%d.jpg", bulkBase, seed*7+i))
	}
	return out
}
