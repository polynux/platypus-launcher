package clientns

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Binding is the page function a bridged page passes events through:
// window.__platypus(string). The core relays each call to the plugin as a
// client.bridgeEvent, in the order the pages made them.
const Binding = "__platypus"

// maxEvent bounds one relayed event; a bigger one is dropped (and logged by
// size only).
const maxEvent = 8 << 20

// Bridge is a validated page bridge: the client's DevTools port inside the
// namespace, the URL prefix of the page target it drives, the observer
// injected into every new document under that prefix, and the page served
// on demand.
type Bridge struct {
	Port     int    `json:"port"`
	Target   string `json:"target"`
	Observer string `json:"observer,omitempty"`
	Page     *Page  `json:"page,omitempty"`
}

// Page is the page Swap navigates the bridged target to, served through
// DevTools Fetch interception at URL.
type Page struct {
	URL  string `json:"url"`
	HTML string `json:"html"`
}

// errClosed is what calls get once the DevTools link is gone (the client
// exited or the run is stopping).
var errClosed = errors.New("the client's DevTools closed")

// cdpMsg is one DevTools protocol message: a command, its response or an
// event, flattened sessions included.
type cdpMsg struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type targetInfo struct {
	TargetID string `json:"targetId"`
	Type     string `json:"type"`
	URL      string `json:"url"`
	Attached bool   `json:"attached"`
}

// pageSession is one attached page target.
type pageSession struct {
	id       string
	targetID string
	url      string
	seq      int  // attach order: the newest matching session is the driven one
	ready    bool // the binding and the observer are in place
	loads    []chan struct{}
}

// driver drives one client's DevTools from inside the namespace: it
// attaches to every page target, adds the binding and the observer, relays
// binding calls in order, serves the bridge page and runs calls on the
// newest page whose URL starts with the bridge's target.
type driver struct {
	b        Bridge
	emit     func(data string)
	onAttach func()
	logf     func(format string, args ...any)

	ws      *websocket.Conn
	writeMu sync.Mutex

	mu       sync.Mutex
	nextID   int64
	pending  map[int64]chan cdpMsg
	sessions map[string]*pageSession
	seq      int
	attached bool
	changed  chan struct{} // closed and replaced whenever a session changes
	closed   bool
	done     chan struct{}
}

// dialDriver waits for the client's DevTools on 127.0.0.1:port (polling
// until ctx ends), connects to the browser endpoint and starts attaching.
// emit receives page events in order, on the read loop; onAttach runs once,
// when a page under the bridge's target first has the observer in place.
func dialDriver(ctx context.Context, b Bridge, emit func(string), onAttach func(), logf func(string, ...any)) (*driver, error) {
	wsURL, err := waitDevTools(ctx, b.Port)
	if err != nil {
		return nil, err
	}
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	ws, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("DevTools: %w", err)
	}
	ws.SetReadLimit(64 << 20)
	d := &driver{
		b: b, emit: emit, onAttach: onAttach, logf: logf, ws: ws,
		pending:  map[int64]chan cdpMsg{},
		sessions: map[string]*pageSession{},
		changed:  make(chan struct{}),
		done:     make(chan struct{}),
	}
	go d.read()
	if err := d.setup(ctx); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// waitDevTools polls /json/version until the client serves it, and returns
// its browser endpoint, always on the loopback port the spec named.
func waitDevTools(ctx context.Context, port int) (string, error) {
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/json/version", nil)
		if resp, err := client.Do(req); err == nil {
			var v struct {
				WS string `json:"webSocketDebuggerUrl"`
			}
			err = json.NewDecoder(resp.Body).Decode(&v)
			resp.Body.Close()
			if err == nil && v.WS != "" {
				u, err := url.Parse(v.WS)
				if err == nil && (u.Scheme == "ws" || u.Scheme == "wss") {
					// Never follow the endpoint off the namespace's loopback.
					u.Scheme, u.Host = "ws", fmt.Sprintf("127.0.0.1:%d", port)
					return u.String(), nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("DevTools on port %d never came up: %w", port, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// setup intercepts the page URL (browser-wide, like the live-tested swap),
// then discovers and auto-attaches every target, pausing new ones until the
// binding and the observer are in place.
func (d *driver) setup(ctx context.Context) error {
	if d.b.Page != nil {
		if _, err := d.send(ctx, "", "Fetch.enable", map[string]any{
			"patterns": []map[string]any{{"urlPattern": fetchPattern(d.b.Page.URL), "requestStage": "Request"}},
		}); err != nil {
			return fmt.Errorf("DevTools Fetch.enable: %w", err)
		}
	}
	if _, err := d.send(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}); err != nil {
		return fmt.Errorf("DevTools Target.setDiscoverTargets: %w", err)
	}
	if _, err := d.send(ctx, "", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}); err != nil {
		return fmt.Errorf("DevTools Target.setAutoAttach: %w", err)
	}
	raw, err := d.send(ctx, "", "Target.getTargets", map[string]any{})
	if err != nil {
		return fmt.Errorf("DevTools Target.getTargets: %w", err)
	}
	var list struct {
		TargetInfos []targetInfo `json:"targetInfos"`
	}
	_ = json.Unmarshal(raw, &list)
	for _, t := range list.TargetInfos {
		if t.Type == "page" && !t.Attached {
			d.sendAsync("", "Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true})
		}
	}
	return nil
}

// fetchPattern is the page URL (without fragment) as a Fetch urlPattern:
// '*', '?' and '\' are escaped so only that exact URL matches.
func fetchPattern(u string) string {
	u, _, _ = strings.Cut(u, "#")
	r := strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`)
	return r.Replace(u)
}

// observerSource wraps the plugin's observer so it runs only in documents
// whose URL starts with the bridge's target. Any other document (another
// page, a frame inside the target's) loses the binding instead, before its
// own scripts run. The binding itself is added to every page: one added
// once a page navigated under the target would miss its first events.
func (d *driver) observerSource() string {
	prefix, _ := json.Marshal(d.b.Target)
	binding, _ := json.Marshal(Binding)
	return fmt.Sprintf("(function () {\n  if (!String(location.href).startsWith(%s)) { delete window[%s]; return; }\n%s\n})();", prefix, binding, d.b.Observer)
}

// attach prepares a freshly attached page target. Commands run in order per
// session; none of them is awaited on the read loop (a paused target only
// answers once resumed), so a goroutine collects the answers.
func (d *driver) attach(sessionID string, info targetInfo, waiting bool) {
	d.mu.Lock()
	d.seq++
	d.sessions[sessionID] = &pageSession{id: sessionID, targetID: info.TargetID, url: info.URL, seq: d.seq}
	d.mu.Unlock()
	var acks []<-chan cdpMsg
	acks = append(acks, d.sendAsync(sessionID, "Runtime.addBinding", map[string]any{"name": Binding}))
	acks = append(acks, d.sendAsync(sessionID, "Page.enable", map[string]any{}))
	acks = append(acks, d.sendAsync(sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": d.observerSource()}))
	acks = append(acks, d.sendAsync(sessionID, "Runtime.enable", map[string]any{}))
	if waiting {
		d.sendAsync(sessionID, "Runtime.runIfWaitingForDebugger", map[string]any{})
	} else {
		// The current document predates the script: run it there too.
		acks = append(acks, d.sendAsync(sessionID, "Runtime.evaluate", map[string]any{"expression": d.observerSource()}))
	}
	go func() {
		for _, ack := range acks {
			select {
			case m, ok := <-ack:
				if !ok {
					return
				}
				if m.Error != nil {
					d.logf("bridge: preparing a page failed: %s", m.Error.Message)
					return
				}
			case <-d.done:
				return
			}
		}
		d.mu.Lock()
		if s := d.sessions[sessionID]; s != nil {
			s.ready = true
		}
		d.wakeLocked()
		d.mu.Unlock()
		d.checkAttached()
	}()
}

// checkAttached reports the bridge attached the first time a page under the
// target has the observer in place.
func (d *driver) checkAttached() {
	d.mu.Lock()
	first := !d.attached && d.matchLocked() != nil
	if first {
		d.attached = true
	}
	d.mu.Unlock()
	if first && d.onAttach != nil {
		d.onAttach()
	}
}

// matchLocked is the newest ready session whose page is under the target.
func (d *driver) matchLocked() *pageSession {
	var best *pageSession
	for _, s := range d.sessions {
		if s.ready && strings.HasPrefix(s.url, d.b.Target) && (best == nil || s.seq > best.seq) {
			best = s
		}
	}
	return best
}

// wakeLocked wakes everyone waiting for a session change.
func (d *driver) wakeLocked() {
	close(d.changed)
	d.changed = make(chan struct{})
}

// target waits until a page under the target is ready, or ctx ends.
func (d *driver) target(ctx context.Context) (*pageSession, error) {
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return nil, errClosed
		}
		s := d.matchLocked()
		changed := d.changed
		d.mu.Unlock()
		if s != nil {
			return s, nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, fmt.Errorf("no page under %s is attached: %w", d.b.Target, ctx.Err())
		}
	}
}

// Call runs window[fn](...args) on the driven page, awaiting a promise, and
// returns its JSON value (null for undefined).
func (d *driver) Call(ctx context.Context, fn string, args []json.RawMessage) (json.RawMessage, error) {
	s, err := d.target(ctx)
	if err != nil {
		return nil, err
	}
	if args == nil {
		args = []json.RawMessage{}
	}
	fnJSON, _ := json.Marshal(fn)
	argsJSON, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("arguments aren't JSON: %w", err)
	}
	expr := fmt.Sprintf(`(async () => { const f = globalThis[%s]; if (typeof f !== "function") throw new Error("no page function " + %s); return await f(...%s); })()`, fnJSON, fnJSON, argsJSON)
	raw, err := d.send(ctx, s.id, "Runtime.evaluate", map[string]any{"expression": expr, "awaitPromise": true, "returnByValue": true})
	if err != nil {
		return nil, err
	}
	var res struct {
		Result struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("DevTools answered an unreadable result: %w", err)
	}
	if e := res.ExceptionDetails; e != nil {
		msg := e.Text
		if e.Exception != nil && e.Exception.Description != "" {
			msg = e.Exception.Description
		}
		return nil, &PageError{Message: clip(msg, 1024)}
	}
	if len(res.Result.Value) == 0 {
		return json.RawMessage("null"), nil
	}
	return res.Result.Value, nil
}

// PageError is an exception the page threw (or a call it couldn't run).
type PageError struct{ Message string }

func (e *PageError) Error() string { return e.Message }

// Swap navigates the driven page to the bridge page (served through Fetch
// interception) and returns once it loaded.
func (d *driver) Swap(ctx context.Context) error {
	if d.b.Page == nil {
		return errors.New("the bridge has no page to serve")
	}
	s, err := d.target(ctx)
	if err != nil {
		return err
	}
	loaded := make(chan struct{})
	d.mu.Lock()
	if d.sessions[s.id] != s {
		d.mu.Unlock()
		return errors.New("the page closed before the bridge page loaded")
	}
	s.loads = append(s.loads, loaded)
	d.mu.Unlock()
	// A page that closes leaves its navigation unanswered: loaded closing
	// ends the wait for the answer too.
	nav, id := d.dispatch(s.id, "Page.navigate", map[string]any{"url": d.b.Page.URL})
	select {
	case m, ok := <-nav:
		if !ok {
			return errClosed
		}
		if m.Error != nil {
			return fmt.Errorf("DevTools Page.navigate: %s", m.Error.Message)
		}
		var res struct {
			ErrorText string `json:"errorText"`
		}
		_ = json.Unmarshal(m.Result, &res)
		if res.ErrorText != "" {
			return fmt.Errorf("the page didn't load: %s", res.ErrorText)
		}
	case <-loaded:
		d.mu.Lock()
		delete(d.pending, id)
		d.mu.Unlock()
	case <-ctx.Done():
		d.mu.Lock()
		delete(d.pending, id)
		d.mu.Unlock()
		return fmt.Errorf("the bridge page didn't load: %w", ctx.Err())
	}
	select {
	case <-loaded:
		d.mu.Lock()
		gone := d.sessions[s.id] != s
		d.mu.Unlock()
		if gone {
			return errors.New("the page closed before the bridge page loaded")
		}
		d.logf("bridge: swapped to the bridge page")
		return nil
	case <-d.done:
		return errClosed
	case <-ctx.Done():
		return fmt.Errorf("the bridge page didn't load: %w", ctx.Err())
	}
}

// Close drops the DevTools link; pending calls fail.
func (d *driver) Close() {
	_ = d.ws.Close()
	<-d.done
}

// send runs one command and waits for its answer.
func (d *driver) send(ctx context.Context, sessionID, method string, params any) (json.RawMessage, error) {
	ch, id := d.dispatch(sessionID, method, params)
	select {
	case m, ok := <-ch:
		if !ok {
			return nil, errClosed
		}
		if m.Error != nil {
			return nil, fmt.Errorf("DevTools %s: %s", method, m.Error.Message)
		}
		return m.Result, nil
	case <-ctx.Done():
		d.mu.Lock()
		delete(d.pending, id)
		d.mu.Unlock()
		return nil, ctx.Err()
	}
}

// sendAsync runs one command without waiting; the channel gets its answer
// (or closes with the link).
func (d *driver) sendAsync(sessionID, method string, params any) <-chan cdpMsg {
	ch, _ := d.dispatch(sessionID, method, params)
	return ch
}

func (d *driver) dispatch(sessionID, method string, params any) (chan cdpMsg, int64) {
	ch := make(chan cdpMsg, 1)
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		close(ch)
		return ch, 0
	}
	d.nextID++
	id := d.nextID
	d.pending[id] = ch
	d.mu.Unlock()
	p, _ := json.Marshal(params)
	data, _ := json.Marshal(cdpMsg{ID: id, Method: method, Params: p, SessionID: sessionID})
	d.writeMu.Lock()
	err := d.ws.WriteMessage(websocket.TextMessage, data)
	d.writeMu.Unlock()
	if err != nil {
		d.mu.Lock()
		if c, ok := d.pending[id]; ok {
			delete(d.pending, id)
			close(c)
		}
		d.mu.Unlock()
	}
	return ch, id
}

// read is the one reader: answers go to their callers, events are handled
// here, in arrival order (page events are relayed from this loop).
func (d *driver) read() {
	defer d.shutdown()
	for {
		_, data, err := d.ws.ReadMessage()
		if err != nil {
			return
		}
		var m cdpMsg
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m.ID != 0 {
			d.mu.Lock()
			ch, ok := d.pending[m.ID]
			delete(d.pending, m.ID)
			d.mu.Unlock()
			if ok {
				ch <- m
			}
			continue
		}
		d.event(m)
	}
}

func (d *driver) shutdown() {
	d.mu.Lock()
	d.closed = true
	for id, ch := range d.pending {
		close(ch)
		delete(d.pending, id)
	}
	d.wakeLocked()
	d.mu.Unlock()
	_ = d.ws.Close()
	close(d.done)
}

func (d *driver) event(m cdpMsg) {
	switch m.Method {
	case "Target.attachedToTarget":
		var p struct {
			SessionID          string     `json:"sessionId"`
			TargetInfo         targetInfo `json:"targetInfo"`
			WaitingForDebugger bool       `json:"waitingForDebugger"`
		}
		if json.Unmarshal(m.Params, &p) != nil {
			return
		}
		if p.TargetInfo.Type != "page" {
			// Workers and the like: nothing to inject, just let them run.
			if p.WaitingForDebugger {
				d.sendAsync(p.SessionID, "Runtime.runIfWaitingForDebugger", map[string]any{})
			}
			return
		}
		d.attach(p.SessionID, p.TargetInfo, p.WaitingForDebugger)
	case "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(m.Params, &p)
		d.mu.Lock()
		if s := d.sessions[p.SessionID]; s != nil {
			// Fail a Swap waiting on this page now, not at its timeout.
			for _, ch := range s.loads {
				close(ch)
			}
			s.loads = nil
		}
		delete(d.sessions, p.SessionID)
		d.wakeLocked()
		d.mu.Unlock()
	case "Target.targetInfoChanged":
		var p struct {
			TargetInfo targetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(m.Params, &p) != nil {
			return
		}
		d.setURL(func(s *pageSession) bool { return s.targetID == p.TargetInfo.TargetID }, p.TargetInfo.URL)
	case "Page.frameNavigated":
		var p struct {
			Frame struct {
				ParentID string `json:"parentId"`
				URL      string `json:"url"`
			} `json:"frame"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.Frame.ParentID != "" {
			return
		}
		d.setURL(func(s *pageSession) bool { return s.id == m.SessionID }, p.Frame.URL)
	case "Page.loadEventFired":
		d.mu.Lock()
		if s := d.sessions[m.SessionID]; s != nil {
			for _, ch := range s.loads {
				close(ch)
			}
			s.loads = nil
		}
		d.mu.Unlock()
	case "Runtime.bindingCalled":
		var p struct {
			Name    string `json:"name"`
			Payload string `json:"payload"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.Name != Binding {
			return
		}
		// Only the target's pages speak to the plugin.
		d.mu.Lock()
		s := d.sessions[m.SessionID]
		ours := s != nil && strings.HasPrefix(s.url, d.b.Target)
		d.mu.Unlock()
		if !ours {
			return
		}
		if len(p.Payload) > maxEvent {
			d.logf("bridge: dropped a %d-byte page event (over %d)", len(p.Payload), maxEvent)
			return
		}
		if d.emit != nil {
			d.emit(p.Payload)
		}
	case "Fetch.requestPaused":
		var p struct {
			RequestID string `json:"requestId"`
			Request   struct {
				URL string `json:"url"`
			} `json:"request"`
		}
		if json.Unmarshal(m.Params, &p) != nil {
			return
		}
		d.servePage(m.SessionID, p.RequestID, p.Request.URL)
	}
}

// setURL updates the URL of the sessions match selects, and re-checks the
// attach (a page often attaches blank and navigates under the target later).
func (d *driver) setURL(match func(*pageSession) bool, u string) {
	d.mu.Lock()
	for _, s := range d.sessions {
		if match(s) {
			s.url = u
		}
	}
	d.wakeLocked()
	d.mu.Unlock()
	d.checkAttached()
}

// servePage answers an intercepted request: the bridge page for its URL,
// anything else continues to the network unchanged.
func (d *driver) servePage(sessionID, requestID, reqURL string) {
	got, _, _ := strings.Cut(reqURL, "#")
	if d.b.Page == nil || got != strings.SplitN(d.b.Page.URL, "#", 2)[0] {
		d.sendAsync(sessionID, "Fetch.continueRequest", map[string]any{"requestId": requestID})
		return
	}
	d.sendAsync(sessionID, "Fetch.fulfillRequest", map[string]any{
		"requestId":    requestID,
		"responseCode": 200,
		"responseHeaders": []map[string]string{
			{"name": "Content-Type", "value": "text/html; charset=utf-8"},
			{"name": "Cache-Control", "value": "no-store"},
		},
		"body": base64.StdEncoding.EncodeToString([]byte(d.b.Page.HTML)),
	})
	d.logf("bridge: served the bridge page (%d bytes)", len(d.b.Page.HTML))
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
