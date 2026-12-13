package clientns

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// fakeCDP is a DevTools endpoint shaped like CEF's, enough for the driver:
// /json/version, one browser websocket with flattened sessions, page
// targets that attach (paused when new), Fetch interception of a
// navigation, binding events on demand, and Runtime.evaluate of the
// driver's call expressions answered by onCall.
type fakeCDP struct {
	srv  *httptest.Server
	port int

	mu        sync.Mutex
	ws        *websocket.Conn
	writeMu   sync.Mutex
	targets   []*fakeTarget
	cmds      []cdpMsg
	cmdCh     chan cdpMsg
	pattern   string
	fulfillCh chan fakeFulfil // Fetch.fulfillRequest as received
	served    chan fakeFulfil // a navigation the fake served from a fulfil
	misses    int             // /json/version answers 404 this many times first
	onCall    func(t *fakeTarget, fn string, args []json.RawMessage) (value any, exception string, hang bool)
	connected chan struct{}
	nextReq   int
	stallNav  bool // Page.navigate is acknowledged but never loads
	holdNav   bool // Page.navigate is never answered
}

type fakeTarget struct {
	id, session, url string
	scripts          []string // addScriptToEvaluateOnNewDocument sources
	evaluated        []string // observer runs on the current document
	resumed          bool
}

type fakeFulfil struct {
	url  string
	body string
	code int
}

// newFakeCDP serves on 127.0.0.1 (an ephemeral port, or port when > 0).
func newFakeCDP(port int, pages ...string) (*fakeCDP, error) {
	f := &fakeCDP{
		cmdCh:     make(chan cdpMsg, 1024),
		fulfillCh: make(chan fakeFulfil, 16),
		served:    make(chan fakeFulfil, 16),
		connected: make(chan struct{}),
		onCall: func(_ *fakeTarget, fn string, args []json.RawMessage) (any, string, bool) {
			return map[string]any{"fn": fn, "args": args}, "", false
		},
	}
	for i, u := range pages {
		f.targets = append(f.targets, &fakeTarget{id: fmt.Sprintf("T%d", i+1), url: u})
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serveHTTP))
	f.srv.Listener = ln
	f.srv.Start()
	_, ps, _ := net.SplitHostPort(ln.Addr().String())
	f.port, _ = strconv.Atoi(ps)
	return f, nil
}

func (f *fakeCDP) Close() { f.srv.Close() }

func (f *fakeCDP) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/json/version":
		f.mu.Lock()
		miss := f.misses > 0
		if miss {
			f.misses--
		}
		f.mu.Unlock()
		if miss {
			http.NotFound(w, r)
			return
		}
		// CEF names "localhost"; the driver must pin 127.0.0.1 anyway.
		_ = json.NewEncoder(w).Encode(map[string]string{"webSocketDebuggerUrl": fmt.Sprintf("ws://localhost:%d/devtools/browser/fake", f.port)})
	case "/devtools/browser/fake":
		up := websocket.Upgrader{}
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		f.mu.Lock()
		f.ws = ws
		f.mu.Unlock()
		close(f.connected)
		f.serveWS(ws)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeCDP) send(m map[string]any) {
	data, _ := json.Marshal(m)
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	f.mu.Lock()
	ws := f.ws
	f.mu.Unlock()
	if ws != nil {
		_ = ws.WriteMessage(websocket.TextMessage, data)
	}
}

func (f *fakeCDP) reply(m cdpMsg, result any) {
	out := map[string]any{"id": m.ID, "result": result}
	if m.SessionID != "" {
		out["sessionId"] = m.SessionID
	}
	f.send(out)
}

func (f *fakeCDP) event(session, method string, params any) {
	out := map[string]any{"method": method, "params": params}
	if session != "" {
		out["sessionId"] = session
	}
	f.send(out)
}

// attachPage attaches a page target: new ones arrive paused.
func (f *fakeCDP) attachPage(t *fakeTarget, waiting bool) {
	f.mu.Lock()
	t.session = "S" + t.id
	f.mu.Unlock()
	f.event("", "Target.attachedToTarget", map[string]any{
		"sessionId":          t.session,
		"targetInfo":         map[string]any{"targetId": t.id, "type": "page", "url": t.url, "attached": true},
		"waitingForDebugger": waiting,
	})
}

// newPage opens a new page target after the driver attached (auto-attach).
func (f *fakeCDP) newPage(u string) *fakeTarget {
	f.mu.Lock()
	t := &fakeTarget{id: fmt.Sprintf("T%d", len(f.targets)+1), url: u}
	f.targets = append(f.targets, t)
	f.mu.Unlock()
	f.attachPage(t, true)
	return t
}

// navigate moves a page to u (as if the page did it): the URL change, a
// committed main frame, a load.
func (f *fakeCDP) navigate(t *fakeTarget, u string) {
	f.mu.Lock()
	t.url = u
	f.mu.Unlock()
	f.event("", "Target.targetInfoChanged", map[string]any{"targetInfo": map[string]any{"targetId": t.id, "type": "page", "url": u, "attached": true}})
	f.event(t.session, "Page.frameNavigated", map[string]any{"frame": map[string]any{"id": "F" + t.id, "url": u}})
	f.event(t.session, "Page.loadEventFired", map[string]any{"timestamp": 1})
}

// binding is the page calling window.__platypus(payload).
func (f *fakeCDP) binding(t *fakeTarget, name, payload string) {
	f.event(t.session, "Runtime.bindingCalled", map[string]any{"name": name, "payload": payload, "executionContextId": 1})
}

// dropClient ends the websocket, as when the client exits.
func (f *fakeCDP) dropClient() {
	f.mu.Lock()
	ws := f.ws
	f.mu.Unlock()
	if ws != nil {
		_ = ws.Close()
	}
}

func (f *fakeCDP) target(session string) *fakeTarget {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.targets {
		if t.session == session {
			return t
		}
	}
	return nil
}

// commands lists the methods received so far, in order (session-qualified
// as "S1:Page.enable").
func (f *fakeCDP) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.cmds {
		if m.SessionID != "" {
			out = append(out, m.SessionID+":"+m.Method)
		} else {
			out = append(out, m.Method)
		}
	}
	return out
}

// waitCommand waits for a command with method (any session).
func (f *fakeCDP) waitCommand(method string, timeout time.Duration) (cdpMsg, bool) {
	deadline := time.After(timeout)
	for {
		select {
		case m := <-f.cmdCh:
			if m.Method == method {
				return m, true
			}
		case <-deadline:
			return cdpMsg{}, false
		}
	}
}

var (
	callFn   = regexp.MustCompile(`globalThis\[("(?:[^"\\]|\\.)*")\]`)
	callArgs = regexp.MustCompile(`return await f\(\.\.\.(.*)\); \}\)\(\)$`)
)

func (f *fakeCDP) serveWS(ws *websocket.Conn) {
	for {
		_, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		var m cdpMsg
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		f.mu.Lock()
		f.cmds = append(f.cmds, m)
		f.mu.Unlock()
		select {
		case f.cmdCh <- m:
		default:
		}
		f.handle(m)
	}
}

func (f *fakeCDP) handle(m cdpMsg) {
	var p map[string]json.RawMessage
	_ = json.Unmarshal(m.Params, &p)
	str := func(k string) string {
		var s string
		_ = json.Unmarshal(p[k], &s)
		return s
	}
	t := f.target(m.SessionID)
	switch m.Method {
	case "Fetch.enable":
		var pp struct {
			Patterns []struct {
				URLPattern string `json:"urlPattern"`
			} `json:"patterns"`
		}
		_ = json.Unmarshal(m.Params, &pp)
		f.mu.Lock()
		if len(pp.Patterns) > 0 {
			f.pattern = pp.Patterns[0].URLPattern
		}
		f.mu.Unlock()
		f.reply(m, map[string]any{})
	case "Target.getTargets":
		f.mu.Lock()
		var infos []map[string]any
		for _, t := range f.targets {
			infos = append(infos, map[string]any{"targetId": t.id, "type": "page", "url": t.url, "attached": t.session != ""})
		}
		f.mu.Unlock()
		f.reply(m, map[string]any{"targetInfos": infos})
	case "Target.attachToTarget":
		id := str("targetId")
		f.mu.Lock()
		var found *fakeTarget
		for _, t := range f.targets {
			if t.id == id {
				found = t
			}
		}
		f.mu.Unlock()
		if found == nil {
			f.send(map[string]any{"id": m.ID, "error": map[string]any{"code": -32602, "message": "no target"}})
			return
		}
		f.reply(m, map[string]any{"sessionId": "S" + id})
		f.attachPage(found, false)
	case "Page.addScriptToEvaluateOnNewDocument":
		if t != nil {
			f.mu.Lock()
			t.scripts = append(t.scripts, str("source"))
			f.mu.Unlock()
		}
		f.reply(m, map[string]any{"identifier": "1"})
	case "Runtime.runIfWaitingForDebugger":
		if t != nil {
			f.mu.Lock()
			t.resumed = true
			f.mu.Unlock()
		}
		f.reply(m, map[string]any{})
	case "Runtime.evaluate":
		expr := str("expression")
		fnm := callFn.FindStringSubmatch(expr)
		am := callArgs.FindStringSubmatch(expr)
		if fnm == nil || am == nil {
			// The observer, run on the current document.
			if t != nil {
				f.mu.Lock()
				t.evaluated = append(t.evaluated, expr)
				f.mu.Unlock()
			}
			f.reply(m, map[string]any{"result": map[string]any{"type": "undefined"}})
			return
		}
		var fn string
		_ = json.Unmarshal([]byte(fnm[1]), &fn)
		var args []json.RawMessage
		_ = json.Unmarshal([]byte(am[1]), &args)
		go func() {
			value, exc, hang := f.onCall(t, fn, args)
			if hang {
				return
			}
			if exc != "" {
				f.reply(m, map[string]any{"result": map[string]any{"type": "object"}, "exceptionDetails": map[string]any{"text": "Uncaught", "exception": map[string]any{"description": exc}}})
				return
			}
			if value == nil {
				f.reply(m, map[string]any{"result": map[string]any{"type": "undefined"}})
				return
			}
			f.reply(m, map[string]any{"result": map[string]any{"type": "object", "value": value}})
		}()
	case "Page.navigate":
		u := str("url")
		f.mu.Lock()
		stall, hold := f.stallNav, f.holdNav
		f.mu.Unlock()
		if hold {
			return
		}
		f.reply(m, map[string]any{"frameId": "F1", "loaderId": "L1"})
		if !stall {
			go f.load(t, u)
		}
	default:
		// Target.setDiscoverTargets, Target.setAutoAttach, Page.enable,
		// Runtime.enable, Runtime.addBinding, Fetch.fulfillRequest,
		// Fetch.continueRequest: acknowledged.
		f.reply(m, map[string]any{})
		if m.Method == "Fetch.fulfillRequest" {
			var body []byte
			body, _ = base64.StdEncoding.DecodeString(str("body"))
			var code int
			_ = json.Unmarshal(p["responseCode"], &code)
			f.fulfillCh <- fakeFulfil{url: str("requestId"), body: string(body), code: code}
		}
	}
}

// load runs a navigation: intercepted (and waited for) when the Fetch
// pattern matches, then committed and loaded.
func (f *fakeCDP) load(t *fakeTarget, u string) {
	f.mu.Lock()
	pattern := f.pattern
	f.nextReq++
	req := fmt.Sprintf("R%d", f.nextReq)
	f.mu.Unlock()
	if pattern != "" && patternMatches(pattern, u) {
		f.event("", "Fetch.requestPaused", map[string]any{"requestId": req, "request": map[string]any{"url": u, "method": "GET"}, "resourceType": "Document"})
		select {
		case got := <-f.fulfillCh:
			if got.url != req {
				return
			}
			f.served <- fakeFulfil{url: u, body: got.body, code: got.code}
		case <-time.After(5 * time.Second):
			return
		}
	}
	if t != nil {
		f.navigate(t, u)
	}
}

// patternMatches understands the escaped exact patterns the driver sends.
func patternMatches(pattern, u string) bool {
	r := strings.NewReplacer(`\\`, `\`, `\*`, `*`, `\?`, `?`)
	base, _, _ := strings.Cut(u, "#")
	return r.Replace(pattern) == base
}
