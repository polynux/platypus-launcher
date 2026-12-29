package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// The client executable: UbisoftConnect.exe is the modern name (preferred),
// upc.exe the older one both the research and unifideck attest. The exact
// install folder is confirmed against a real prefix in L-U1 (#195).
const clientDirWindows = `C:\Program Files (x86)\Ubisoft\Ubisoft Game Launcher`

var clientNames = []string{"UbisoftConnect.exe", "upc.exe"}

// clientExeWindows is the preferred client exe every spec names.
var clientExeWindows = clientDirWindows + `\` + clientNames[0]

// clientNamesLower: find must never match the client command itself, only
// the game process.
var clientNamesLower = map[string]bool{"ubisoftconnect.exe": true, "upc.exe": true}

// startTimeout covers a first-run self-update plus sign-in (within the
// protocol's 30-minute clamp on startTimeout).
const startTimeout = 900

// signinGraceSeconds is how long a client process may run without the game
// before clientStatus reports signin (the user must act in the client).
const signinGraceSeconds = 30.0

const hookSigninGrace = "PLATYPUS_UBISOFT_SIGNIN_GRACE"

// clientSeen holds the first-seen times of a running client without the
// game, by prefix and app: the signin grace heuristic. In memory only.
var clientSeen = map[[2]string]time.Time{}

func resetClientSeen() {
	stateMu.Lock()
	clear(clientSeen)
	stateMu.Unlock()
}

func forgetClientSeen(prefix, app string) {
	stateMu.Lock()
	delete(clientSeen, [2]string{prefix, app})
	stateMu.Unlock()
}

// envSeconds is a duration hook in seconds, def when unset or unparsable.
func envSeconds(name string, def float64) float64 {
	if s := os.Getenv(name); s != "" {
		if f, err := strconv.ParseFloat(pyStrip(s), 64); err == nil {
			return f
		}
	}
	return def
}

// findClientExe is the client's absolute Linux path, preferred name then
// fallback, Wine layout then Proton layout, or "".
func findClientExe(prefix string) string {
	for _, drive := range drives(prefix) {
		for _, name := range clientNames {
			exe := pyJoin(drive, "Program Files (x86)", "Ubisoft", "Ubisoft Game Launcher", name)
			if isFile(exe) {
				return exe
			}
		}
	}
	return ""
}

// gameExeName is the exe name launchSpec tracks for the launch entry at
// index (the client's index is its position in the catalogue's list), or ""
// when the game isn't installed (or the catalogue names no game exe, or names
// the client itself, which find must never match).
func gameExeName(prefix, app string, index int) string {
	if installDir(prefix, app) == "" {
		return ""
	}
	exes := readLibrary(prefix).exes[app]
	exe := exes.first
	if index > 0 && index < len(exes.list) && exes.list[index] != "" {
		exe = exes.list[index]
	}
	if exe == "" || clientNamesLower[strings.ToLower(exe)] {
		return ""
	}
	return exe
}

// gameUp says whether one of the game's executables runs in this prefix,
// whichever launch entry started it.
func gameUp(prefix, app string) bool {
	for i := range max(1, len(readLibrary(prefix).exes[app].list)) {
		if exe := gameExeName(prefix, app, i); exe != "" && gameRunning(prefix, exe) {
			return true
		}
	}
	return false
}

// specPrefix is the request's prefix, else the one client.setup remembered.
func specPrefix(p params) (string, error) {
	prefix := p.str("prefix")
	if prefix == "" {
		prefix = rememberedPrefix()
	}
	if prefix == "" {
		return "", errorf(-32602, "invalid params: prefix is required")
	}
	return prefix, nil
}

type launchFind struct {
	Cmdline []string `json:"cmdline"`
}

type launchAnswer struct {
	Delegate     string         `json:"delegate"`
	Client       string         `json:"client"`
	Exe          string         `json:"exe"`
	Args         []string       `json:"args"`
	Prefix       string         `json:"prefix"`
	Find         *launchFind    `json:"find,omitempty"`
	StartTimeout int            `json:"startTimeout"`
	Isolation    *isolationSpec `json:"isolation,omitempty"`
}

// launchSpec answers the wine-client delegate for the game (protocol 1.20):
// the client exe with `uplay://launch/<id>/<index>` (the chosen launch
// entry's, 0 without a choice), and find carries the game's exe name from
// the client's own product catalogue, never anything matching the client
// command. It is answered from Windows paths without preflighting the
// client: a missing client exe is the core's
// client.notSetUp, not a plugin error. Over 1.26, when stage 1 can run, it
// is the hidden isolated upc.exe instead, with no find: the run's driver
// sends MessagePlayGame and reports the game through game.clientStatus
// (stage1.go). A preview shows upc.exe itself without its DevTools flag: the
// user may copy it into a terminal, outside any isolation.
func launchSpec(p params) (any, error) {
	app, err := p.required("id")
	if err != nil {
		return nil, err
	}
	prefix, err := specPrefix(p)
	if err != nil {
		return nil, err
	}
	if clientInstallDir(prefix, app) == "" {
		return nil, errorf(-32000, app+" is not installed in Ubisoft Connect")
	}
	ans := launchAnswer{Delegate: "wine-client", Client: "Ubisoft Connect", Prefix: "client", StartTimeout: startTimeout}
	if p.truthy("preview") {
		clearTrayPolicy(prefix)
		if stage1Why(prefix) == "" {
			ans.Exe, ans.Args, ans.Isolation = upcExeWindows, stage1Args[:1], stage1Isolation()
			return ans, nil
		}
	} else {
		stage1, err := stage1Start(prefix, "launch of "+app)
		if err != nil {
			return nil, err
		}
		if stage1 {
			ans.Exe, ans.Args = stage1Command()
			ans.Isolation = stage1Isolation()
			s1AddLaunch(app, prefix, p.str("choice"))
			return ans, nil
		}
		s1ForgetLaunch(app)
	}
	index := exeIndex(keptGameOf(prefix, app), p.str("choice"), 0)
	exe := gameExeName(prefix, app, index)
	if exe == "" {
		return nil, errorf(-32000, app+" is installed, but its game executable "+
			"isn't in Ubisoft Connect's catalogue cache")
	}
	ans.Exe, ans.Args, ans.Find = clientExeWindows, []string{fmt.Sprintf("uplay://launch/%s/%d", app, index)}, &launchFind{Cmdline: []string{exe}}
	return ans, nil
}

// openSpec is the standalone client spec (protocol 1.25): the client exe
// with no game args, so the card can open the client for sign-in. Answered
// from Windows paths without preflighting the client, like launchSpec. It
// stays visible and unisolated over 1.26: it is where the user signs in
// when stage 1 reports the session expired. A live hidden run refuses it as
// "unavailable right now": the card still reads the client as set up.
func openSpec(p params) (any, error) {
	prefix, err := specPrefix(p)
	if err != nil {
		return nil, err
	}
	if err := s1Refuse(codeUnavailable, "client's opening"); err != nil {
		return nil, err
	}
	clearTrayPolicy(prefix)
	return map[string]string{"exe": upcExeWindows}, nil
}

// refreshSpec is a library refresh (protocol 1.27): the hidden stage-1
// client, whose run reads the library, keeps it and ends the core's jobId
// (stage1.go). There is no visible way to do it, so what keeps the hidden
// client from running is an error here: "unavailable right now" for what
// ends by itself or waits for the user (a run that isn't over, an open
// client, one not set up or never signed in to). A spec always comes with
// the prefix ready and no client in it, whatever the core's own isolation
// check says: a run that starts beside a client would stop it when it ends.
func refreshSpec(p params) (any, error) {
	if !negotiatedSince("1.27") {
		return nil, errorf(-32601, "method not found: client.refreshSpec")
	}
	prefix, err := specPrefix(p)
	if err != nil {
		return nil, err
	}
	jobID, ok := canonicalJSON(p["jobId"])
	if !ok || !p.truthy("jobId") {
		return nil, errorf(-32602, "invalid params: jobId is required")
	}
	if err := s1Refuse(codeUnavailable, "library refresh"); err != nil {
		return nil, err
	}
	if upcPath(prefix) == "" || winePrefixDir(prefix) == "" {
		return nil, errorf(codeUnavailable, tr("status_not_set_up"))
	}
	if cacheState(prefix).root == "" {
		return nil, needsClient() // the client kept nothing yet: nobody signed in here
	}
	why := isolationBlocked()
	if why == "" {
		var busy error
		if why, busy = prepareStage1(prefix); busy != nil {
			return nil, errorf(codeUnavailable, busy.Error())
		}
	}
	if why != "" {
		return nil, errorf(-32000, fmt.Sprintf(tr("no_hidden_run"), why))
	}
	s1AddJob(string(jobID), p["jobId"], "", "refresh", prefix)
	exe, args := stage1Command()
	return clientRun{Exe: exe, Args: args, Isolation: stage1Isolation()}, nil
}

type clientRun struct {
	Exe       string         `json:"exe"`
	Args      []string       `json:"args"`
	Isolation *isolationSpec `json:"isolation,omitempty"`
}

type clientRunAnswer struct {
	ClientRun          clientRun `json:"clientRun"`
	ClientOwnsLocation bool      `json:"clientOwnsLocation"`
}

func clientURL(action, app string) string {
	if action == "uninstall" {
		return "uplay://uninstall/" + app
	}
	return "uplay://install/" + app
}

// answerClientRun is the clientRun answer for an install/update/uninstall
// (protocol 1.23): the client exe with its install/uninstall URL. The client
// owns the install location, so no size is sent and the free-space check is
// skipped.
func answerClientRun(app, action string) clientRunAnswer {
	return clientRunAnswer{
		ClientRun:          clientRun{Exe: clientExeWindows, Args: []string{clientURL(action, app)}},
		ClientOwnsLocation: true,
	}
}

type status struct {
	State string `json:"state"`
	Label string `json:"label"`
}

// clientStatus is the client-side launch status (protocol 1.18, plus signin
// over 1.23). It maps what the prefix shows onto the accepted states: no
// client exe is idle; a launchable game (a catalogue record naming a game
// exe) whose client runs in this prefix without the game past the signin
// grace is a client waiting for the user (signin: sign in, accept terms,
// confirm a dialog); a running game, or nothing running yet, is launching;
// anything else is updating (waiting for sign-in).
func clientStatus(p params) (any, error) {
	app, err := p.required("id")
	if err != nil {
		return nil, err
	}
	if st, ok := s1LaunchStatus(app, p.num("since")); ok {
		return st, nil
	}
	prefix := rememberedPrefix()
	if prefix == "" || findClientExe(prefix) == "" {
		return status{"idle", tr("status_not_set_up")}, nil
	}
	waitingClient := status{"updating", tr("status_waiting")}
	launching := status{"launching", fmt.Sprintf(tr("status_launching"), gameTitle(prefix, app))}
	if gameExeName(prefix, app, 0) == "" {
		forgetClientSeen(prefix, app)
		return waitingClient, nil
	}
	if gameUp(prefix, app) {
		forgetClientSeen(prefix, app)
		return launching, nil
	}
	if clientRunning(prefix) {
		key := [2]string{prefix, app}
		now := time.Now()
		stateMu.Lock()
		seen, ok := clientSeen[key]
		if !ok {
			clientSeen[key] = now
			seen = now
		}
		stateMu.Unlock()
		if now.Sub(seen).Seconds() >= envSeconds(hookSigninGrace, signinGraceSeconds) {
			return status{"signin", tr("status_your_turn")}, nil
		}
		return waitingClient, nil
	}
	forgetClientSeen(prefix, app)
	return launching, nil
}
