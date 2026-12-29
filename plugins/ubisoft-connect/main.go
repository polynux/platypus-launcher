// Command platypus-ubisoft is the Platypus store plugin for Ubisoft Connect
// (issues #192/#193/#194, #212/#213, #217).
//
// The official Ubisoft Connect client, in one Platypus-managed Wine prefix,
// owns installs and launches; this plugin only answers specs and reads the
// client's on-disk state (docs/research/ubisoft-options.md §1-§5). No Ubisoft
// account is handled here: the user signs into the real client, Platypus never
// sees the password and never sends an app id. The plugin starts no process of
// its own: only the core runs Wine (installer, client, client commands), from
// the specs this plugin answers.
//
// Speaks Platypus's plugin protocol (api 1, docs/plugins/protocol.md): JSON-RPC
// 2.0 over stdin/stdout, one object per line. Negotiates 1.20, 1.23, 1.25,
// 1.26, 1.27 or 1.28 (whichever the core offers highest): the `install` capability is on only
// over 1.23 and later, where game.install/game.update/game.uninstall answer a
// clientRun command (`uplay://install/<id>` / `uplay://uninstall/<id>`) the
// core runs in the pinned client prefix as part of the plugin's job, and the
// plugin ends the job from its watch of the client's on-disk install state.
//
// The files split by concern:
//
//   - main.go: the JSON-RPC loop, initialize and the localized status.
//   - library.go: the clean-room reader of the client's caches and install
//     registry (issue #192, docs/research/ubisoft-library-format.md).
//   - installer.go: the pinned Connect installer and client.setup.
//   - client.go: the client specs (launchSpec, openSpec, refreshSpec,
//     clientRun) and clientStatus.
//   - jobs.go: the install/update/uninstall watch that ends the core's job.
//   - process.go: the /proc scan behind the signin heuristic.
//   - isolation.go, stage1.go, realign.go, regedit.go: stage 1 over protocol
//     1.26 (issue #217): the hidden, isolated, short-lived client driven over
//     the core's page bridge, and the prefix preparation before it starts.
//   - cmd/platypus-hide: the Windows helper every hidden run starts the client
//     through, so that its window never shows (issue #236).
//   - pytext.go: the few Python string semantics the reader keeps (this
//     plugin was a Python script until 0.4.0, and its answers stay identical).
//
// What is real here and what is a stand-in (live checks L-U1/L-U2, issue
// #195): see the README.
//
// Test hooks (never set in production): PLATYPUS_UBISOFT_INSTALLER_URL,
// PLATYPUS_UBISOFT_INSTALLER_SHA256 and PLATYPUS_UBISOFT_INSTALLER_SIZE
// override the installer pin, so tests drive the real fetch path through a
// loopback server with no network. PLATYPUS_UBISOFT_WATCH_TIMEOUT and
// PLATYPUS_UBISOFT_WATCH_POLL bound the install/uninstall watch;
// PLATYPUS_UBISOFT_SIGNIN_GRACE overrides the signin grace. Stage 1:
// PLATYPUS_UBISOFT_T_<NAME> (stage1.go), PLATYPUS_UBISOFT_PROC_SYS,
// PLATYPUS_UBISOFT_WINE_TMP and PLATYPUS_UBISOFT_WINESERVER_GRACE.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const (
	api           = 1
	pluginVersion = "0.7.1"
)

// protocols are the versions spoken: 1.20 (setup + launch), 1.23 (plus
// install via clientRun, and the signin clientStatus state) and 1.25 (plus
// client.openSpec, so the card can open the client with no game), 1.26
// (plus isolated client runs and their page bridge: stage 1), 1.27 (plus
// client.refreshSpec, so the core can have the library read again) and 1.28
// (plus game.launchChoices, the client's launch entries of a game). The
// install capability is on only when 1.23 or later is negotiated.
var protocols = []string{"1.20", "1.23", "1.25", "1.26", "1.27", "1.28"}

// codeUnavailable is the "library not readable" state: -32002 is the
// protocol's "unavailable right now", which the core shows as a library
// warning with the message as written and no login prompt (there is no auth
// capability here).
const codeUnavailable = -32002

// codeAuthRequired is the protocol's "log in first": a library refresh whose
// saved session expired ends with it (protocol 1.27).
const codeAuthRequired = -32001

// locales hold the user-facing strings, keyed by the BCP 47 primary tag.
var locales = map[string]map[string]string{
	"en": {
		"needs_client": "Start Ubisoft Connect once and sign in so Platypus " +
			"can read your games",
		"needs_login": "Ubisoft Connect needs you to sign in again. Open it " +
			"with \"Open Ubisoft Connect\" on its card in Plugins, sign in, " +
			"then try again",
		"client_open": "Ubisoft Connect is open: quit it (from its tray icon " +
			"too), then try again",
		"client_finishing": "Ubisoft Connect is still finishing its last run " +
			"(it syncs your saves or updates itself), which can take up to a " +
			"few minutes: try again then",
		"client_game": "A game is running through Ubisoft Connect: stop it " +
			"first, then try again",
		"client_job": "Ubisoft Connect is installing or uninstalling a game: " +
			"stop that first or let it finish, then try again",
		"client_refresh": "Ubisoft Connect is reading your library in the " +
			"background: try again in a moment",
		"client_stuck": "Ubisoft Connect finished, but its hidden client " +
			"doesn't stop: restart Platypus before you try anything else with it",
		"no_hidden_run": "Ubisoft Connect can't run in the background: %s",
		"no_tool":       "%s isn't installed",
		"no_namespaces": "the system blocks the isolation Platypus needs (%s), " +
			"so Ubisoft games can't be read or started hidden. An administrator " +
			"can allow it by changing that sysctl, for every app; a fix is " +
			"tracked in Platypus issue #10",
		"client_closed":     "Ubisoft Connect closed before it finished",
		"no_answer":         "Ubisoft Connect isn't answering: try again (it stalled at: %s)",
		"step_sign_in":      "signing in",
		"game_closed":       "The game closed or crashed while it was starting",
		"no_space":          "Not enough disk space: the game needs %s, %s free",
		"terms_timeout":     "The licence wasn't accepted in time",
		"not_on_disk":       "Ubisoft Connect finished, but %s isn't installed on disk",
		"still_on_disk":     "Ubisoft Connect finished, but %s is still installed",
		"licence_title":     "Ubisoft licence (%s)",
		"status_starting":   "Starting Ubisoft Connect in the background",
		"status_signing_in": "Signing in to Ubisoft Connect",
		"status_launching":  "Starting %s in Ubisoft Connect",
		"status_not_set_up": "Ubisoft Connect isn't set up yet",
		"status_waiting":    "Waiting for Ubisoft Connect (sign in if it asks)",
		"status_your_turn":  "Waiting for you in Ubisoft Connect",
	},
	"fr": {
		"needs_client": "Lancez Ubisoft Connect une fois et connectez-vous " +
			"pour que Platypus puisse lire vos jeux",
		"needs_login": "Ubisoft Connect vous demande de vous reconnecter. " +
			"Ouvrez-le avec « Ouvrir Ubisoft Connect » sur sa carte dans " +
			"Extensions, connectez-vous, puis réessayez",
		"client_open": "Ubisoft Connect est ouvert : quittez-le (depuis son " +
			"icône dans la zone de notification aussi), puis réessayez",
		"client_finishing": "Ubisoft Connect termine encore sa session " +
			"précédente (il synchronise vos sauvegardes ou se met à jour), ce " +
			"qui peut prendre jusqu'à quelques minutes : réessayez ensuite",
		"client_game": "Un jeu est en cours via Ubisoft Connect : arrêtez-le " +
			"d'abord, puis réessayez",
		"client_job": "Ubisoft Connect installe ou désinstalle un jeu : " +
			"arrêtez l'opération d'abord ou laissez-la finir, puis réessayez",
		"client_refresh": "Ubisoft Connect lit votre bibliothèque en " +
			"arrière-plan : réessayez dans un instant",
		"client_stuck": "Ubisoft Connect a terminé, mais son client caché " +
			"ne s'arrête pas : redémarrez Platypus avant de vous en resservir",
		"no_hidden_run": "Ubisoft Connect ne peut pas s'exécuter en arrière-plan : %s",
		"no_tool":       "%s n'est pas installé",
		"no_namespaces": "le système bloque l'isolation dont Platypus a besoin (%s), " +
			"donc les jeux Ubisoft ne peuvent être ni lus ni lancés de façon " +
			"cachée. Un administrateur peut l'autoriser en changeant ce réglage " +
			"sysctl, pour toutes les applications ; le correctif est suivi dans " +
			"le ticket #10 de Platypus",
		"client_closed":     "Ubisoft Connect s'est fermé avant d'avoir terminé",
		"no_answer":         "Ubisoft Connect ne répond pas : réessayez (étape bloquée : %s)",
		"step_sign_in":      "connexion",
		"game_closed":       "Le jeu s'est fermé ou a planté au démarrage",
		"no_space":          "Pas assez d'espace disque : le jeu demande %s, %s libres",
		"terms_timeout":     "La licence n'a pas été acceptée à temps",
		"not_on_disk":       "Ubisoft Connect a terminé, mais %s n'est pas installé sur le disque",
		"still_on_disk":     "Ubisoft Connect a terminé, mais %s est toujours installé",
		"licence_title":     "Licence Ubisoft (%s)",
		"status_starting":   "Démarrage d'Ubisoft Connect en arrière-plan",
		"status_signing_in": "Connexion à Ubisoft Connect",
		"status_launching":  "Lancement de %s dans Ubisoft Connect",
		"status_not_set_up": "Ubisoft Connect n'est pas encore configuré",
		"status_waiting":    "En attente d'Ubisoft Connect (connectez-vous s'il le demande)",
		"status_your_turn":  "Ubisoft Connect attend une action de votre part",
	},
}

var (
	outMu sync.Mutex
	out   = bufio.NewWriter(os.Stdout)

	stateMu sync.Mutex
	// locale is the user's BCP 47 locale from initialize {locale} (protocol
	// 1.14), kept current through locale.changed {locale}: the
	// empty-library status is returned already-localized for it (issue
	// #39), English by default.
	locale = "en"
	// negotiated is the protocol picked by initialize ("1.20" until it
	// runs); the install capability is on only over 1.23 and later.
	negotiated = "1.20"
)

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

func errorf(code int, message string) *rpcError {
	return &rpcError{Code: code, Message: message}
}

// response is one answer; ID is the request's id as sent (null included).
type response struct {
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
	JSONRPC string          `json:"jsonrpc"`
}

type notification struct {
	Method  string `json:"method"`
	Params  any    `json:"params"`
	JSONRPC string `json:"jsonrpc"`
}

func sendLine(v any) {
	line, err := json.Marshal(v)
	if err != nil {
		return
	}
	outMu.Lock()
	defer outMu.Unlock()
	out.Write(line)
	out.WriteByte('\n')
	out.Flush()
}

func notify(method string, params any) {
	sendLine(notification{Method: method, Params: params, JSONRPC: "2.0"})
}

func logf(level, message string) {
	notify("log", map[string]string{"level": level, "message": message})
}

// params is a request's params object, read field by field: the answers
// depend on which fields are present, empty or of another type.
type params map[string]json.RawMessage

// has reports whether the key is present (null included).
func (p params) has(key string) bool {
	_, ok := p[key]
	return ok
}

// str is the key's string value, "" when absent or not a string.
func (p params) str(key string) string {
	var s string
	if raw, ok := p[key]; ok {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

// num is the key's number value, 0 when absent or not a number.
func (p params) num(key string) float64 {
	var f float64
	if raw, ok := p[key]; ok {
		_ = json.Unmarshal(raw, &f)
	}
	return f
}

// truthy reports whether the key's value is set and not empty (null,
// false, 0, "", [] and {} are all unset).
func (p params) truthy(key string) bool {
	raw, ok := p[key]
	if !ok {
		return false
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

// id is a game id as text: a string as sent, an integer in decimal, null
// and booleans spelled as the protocol's first (Python) plugin printed
// them. Other values (fractions, lists, objects) are refused.
func (p params) id(key string) (string, error) {
	raw := bytes.TrimSpace(p[key])
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "", errorf(-32602, "invalid params: "+key+" must be a string")
	}
	switch v := v.(type) {
	case nil:
		return "None", nil
	case bool:
		if v {
			return "True", nil
		}
		return "False", nil
	case string:
		return v, nil
	case json.Number:
		if n, err := strconv.ParseInt(v.String(), 10, 64); err == nil {
			return strconv.FormatInt(n, 10), nil
		}
	}
	return "", errorf(-32602, "invalid params: "+key+" must be a string")
}

// required is id for a key the method can't run without.
func (p params) required(key string) (string, error) {
	if !p.has(key) {
		return "", errorf(-32602, "invalid params: '"+key+"'")
	}
	return p.id(key)
}

func dataDir() string {
	if d := os.Getenv("PLATYPUS_PLUGIN_DATA"); d != "" {
		return d
	}
	return "."
}

func prefixFile() string { return pyJoin(dataDir(), "client-prefix") }

func rememberPrefix(prefix string) error {
	return os.WriteFile(prefixFile(), []byte(prefix), 0o644)
}

func rememberedPrefix() string {
	data, err := os.ReadFile(prefixFile())
	if err != nil {
		return ""
	}
	return pyStrip(string(data))
}

// setLocale keeps the user's BCP 47 locale (protocol 1.14); English when
// empty.
func setLocale(tag string) {
	tag = pyStrip(tag)
	if tag == "" {
		tag = "en"
	}
	stateMu.Lock()
	locale = tag
	stateMu.Unlock()
}

// tr is a user-facing string for the current locale, English per key.
func tr(key string) string {
	stateMu.Lock()
	tag := strings.ReplaceAll(strings.ToLower(pyStrip(locale)), "_", "-")
	stateMu.Unlock()
	table, ok := locales[strings.SplitN(tag, "-", 2)[0]]
	if !ok {
		table = locales["en"]
	}
	if s := table[key]; s != "" {
		return s
	}
	return locales["en"][key]
}

// needsClient is the one status every unreadable library answers.
func needsClient() *rpcError { return errorf(codeUnavailable, tr("needs_client")) }

// pickProtocol is the highest protocol both sides speak; 1.20 when the core
// offers no later one.
func pickProtocol(offered []string) string {
	for _, version := range slices.Backward(protocols) {
		if slices.Contains(offered, version) {
			return version
		}
	}
	return protocols[0]
}

// negotiatedSince reports whether version, one of protocols, or a later one
// was negotiated: 1.23 for the install capability, 1.26 for isolated runs
// (stage 1), 1.27 for library refreshes, 1.28 for launch choices.
func negotiatedSince(version string) bool {
	stateMu.Lock()
	defer stateMu.Unlock()
	return slices.Index(protocols, negotiated) >= slices.Index(protocols, version)
}

type initResult struct {
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	API          int      `json:"api"`
	Protocol     string   `json:"protocol"`
	Capabilities []string `json:"capabilities"`
	Missing      []string `json:"missing"`
	// Features: over 1.23, the client picks where its games install; over
	// 1.27, the core may have the library read again.
	Features map[string]map[string]bool `json:"features,omitempty"`
}

func initialize(p params) (any, error) {
	var offered []string
	var list []json.RawMessage
	if json.Unmarshal(p["protocols"], &list) == nil {
		for _, raw := range list {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				offered = append(offered, s)
			} else {
				offered = append(offered, string(bytes.TrimSpace(raw)))
			}
		}
	}
	setLocale(p.str("locale"))
	picked := pickProtocol(offered)
	caps := []string{"library", "launch"}
	if picked != "1.20" {
		caps = []string{"library", "install", "launch"}
	}
	stateMu.Lock()
	negotiated = picked
	stateMu.Unlock()
	resetClientSeen()
	res := initResult{Name: "Ubisoft Connect", Version: pluginVersion, API: api,
		Protocol: picked, Capabilities: caps, Missing: []string{}}
	if negotiatedSince("1.23") {
		res.Features = map[string]map[string]bool{"install": {"clientOwnsLocation": true}}
	}
	if negotiatedSince("1.27") {
		res.Features["library"] = map[string]bool{"clientRefresh": true}
	}
	return res, nil
}

var methods = map[string]func(params) (any, error){
	"initialize":         initialize,
	"library.list":       libraryList,
	"game.details":       gameDetails,
	"game.install":       func(p params) (any, error) { return startClientCommand(p, "install") },
	"game.update":        func(p params) (any, error) { return startClientCommand(p, "update") },
	"game.uninstall":     func(p params) (any, error) { return startClientCommand(p, "uninstall") },
	"job.cancel":         jobCancel,
	"client.setup":       clientSetup,
	"client.openSpec":    openSpec,
	"client.refreshSpec": refreshSpec,
	"game.launchSpec":    launchSpec,
	"game.launchChoices": launchChoices,
	"game.clientStatus":  clientStatus,
}

// methodName is the request's method as text ("None" when absent).
func methodName(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	var s string
	if len(raw) == 0 || string(raw) == "null" {
		return "None"
	}
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// readParams is the request's params object; an unset value (absent, null,
// false, 0, "", []) reads as no params.
func readParams(raw json.RawMessage) (params, error) {
	p := params{}
	if json.Unmarshal(raw, &p) == nil {
		return p, nil
	}
	probe := params{"v": raw}
	if len(bytes.TrimSpace(raw)) == 0 || !probe.truthy("v") {
		return params{}, nil
	}
	return nil, errorf(-32602, "invalid params: params must be an object")
}

func handle(msg map[string]json.RawMessage) {
	resp := response{ID: msg["id"], JSONRPC: "2.0"}
	name := methodName(msg["method"])
	fn, ok := methods[name]
	if !ok {
		resp.Error = errorf(-32601, "method not found: "+name)
		sendLine(resp)
		return
	}
	p, err := readParams(msg["params"])
	var result any
	if err == nil {
		result, err = fn(p)
	}
	var re *rpcError
	switch {
	case errors.As(err, &re):
		resp.Error = re
	case err != nil:
		resp.Error = errorf(-32000, err.Error())
	case result == nil:
		resp.Result = struct{}{}
	default:
		resp.Result = result
	}
	sendLine(resp)
}

func main() {
	// Requests in flight when stdin closes still get their answer.
	var inflight sync.WaitGroup
	defer inflight.Wait()
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64<<10), 32<<20)
	for in.Scan() {
		line := bytes.TrimSpace(in.Bytes())
		if len(line) == 0 {
			continue
		}
		var msg map[string]json.RawMessage
		if err := json.Unmarshal(line, &msg); err != nil || msg == nil {
			msg := "invalid JSON-RPC message"
			if err != nil {
				msg = err.Error()
			}
			sendLine(map[string]any{"error": errorf(-32700, msg), "jsonrpc": "2.0"})
			continue
		}
		if _, ok := msg["id"]; !ok {
			// Notifications need no answer: the core's language switch
			// (protocol 1.14), and the bridge and licence notifications
			// stage 1 reads (1.26), in order.
			p, _ := readParams(msg["params"])
			switch name := methodName(msg["method"]); name {
			case "locale.changed":
				setLocale(p.str("locale"))
			case "client.bridgeState", "client.bridgeEvent", "client.bridgeResult", "job.termsAccepted":
				stage1Notify(name, p)
			}
			continue
		}
		inflight.Add(1)
		go func() {
			defer inflight.Done()
			handle(msg)
		}()
	}
}
