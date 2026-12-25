package clientns

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testTarget = "https://shell.example.test/overlay/"
	testShell  = "https://shell.example.test/overlay/default/?env=prod"
	testPage   = "https://shell.example.test/overlay/platypus/min.html?v=1*#init=1"
)

// driverFixture dials a driver to a fake CDP endpoint and records what it
// relays.
type driverFixture struct {
	f        *fakeCDP
	d        *driver
	mu       sync.Mutex
	events   []string
	attached chan struct{}
}

func newDriverFixture(t *testing.T, b Bridge, pages ...string) *driverFixture {
	t.Helper()
	f, err := newFakeCDP(0, pages...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	b.Port = f.port
	fx := &driverFixture{f: f, attached: make(chan struct{})}
	var once sync.Once
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d, err := dialDriver(ctx, b,
		func(data string) {
			fx.mu.Lock()
			fx.events = append(fx.events, data)
			fx.mu.Unlock()
		},
		func() { once.Do(func() { close(fx.attached) }) },
		t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	fx.d = d
	return fx
}

func (fx *driverFixture) waitAttached(t *testing.T) {
	t.Helper()
	select {
	case <-fx.attached:
	case <-time.After(5 * time.Second):
		t.Fatalf("never attached; commands: %v", fx.f.commands())
	}
}

func (fx *driverFixture) waitEvents(t *testing.T, n int) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		fx.mu.Lock()
		got := slices.Clone(fx.events)
		fx.mu.Unlock()
		if len(got) >= n {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("got %d events, want %d", len(fx.events), n)
	return nil
}

func TestDriverAttachesAndInjectsTheObserver(t *testing.T) {
	observer := "window.__observed = true;"
	fx := newDriverFixture(t, Bridge{Target: testTarget, Observer: observer, Page: &Page{URL: testPage, HTML: "<p>bridge</p>"}}, testShell)
	fx.waitAttached(t)

	// The page URL is intercepted exactly: wildcards in it are escaped and
	// the fragment dropped.
	fx.f.mu.Lock()
	pattern := fx.f.pattern
	fx.f.mu.Unlock()
	if want := `https://shell.example.test/overlay/platypus/min.html\?v=1\*`; pattern != want {
		t.Fatalf("Fetch pattern %q, want %q", pattern, want)
	}

	// The page that existed before the attach got the binding, the
	// observer for its next documents and a run on its current one.
	shell := fx.f.target("ST1")
	cmds := fx.f.commands()
	for _, want := range []string{"Fetch.enable", "Target.setDiscoverTargets", "Target.setAutoAttach", "Target.getTargets", "Target.attachToTarget", "ST1:Runtime.addBinding", "ST1:Page.enable", "ST1:Page.addScriptToEvaluateOnNewDocument", "ST1:Runtime.enable"} {
		if !slices.Contains(cmds, want) {
			t.Fatalf("no %s in %v", want, cmds)
		}
	}
	fx.f.mu.Lock()
	scripts, evaluated := slices.Clone(shell.scripts), slices.Clone(shell.evaluated)
	fx.f.mu.Unlock()
	if len(scripts) != 1 || !strings.Contains(scripts[0], observer) || !strings.Contains(scripts[0], `startsWith("https://shell.example.test/overlay/")`) {
		t.Fatalf("observer script %q", scripts)
	}
	if len(evaluated) != 1 || evaluated[0] != scripts[0] {
		t.Fatalf("current document not observed: %q", evaluated)
	}

	// A page opened later arrives paused: it gets the same, then resumes.
	local := fx.f.newPage("uplay://localhost/ui/view/start/main.html")
	deadline := time.Now().Add(5 * time.Second)
	for {
		fx.f.mu.Lock()
		ok := local.resumed && len(local.scripts) == 1 && len(local.evaluated) == 0
		fx.f.mu.Unlock()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("new page not prepared then resumed: %v", fx.f.commands())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if i, j := slices.Index(fx.f.commands(), "ST2:Page.addScriptToEvaluateOnNewDocument"), slices.Index(fx.f.commands(), "ST2:Runtime.runIfWaitingForDebugger"); i < 0 || j < i {
		t.Fatalf("resumed before the observer was in place: %v", fx.f.commands())
	}
}

func TestDriverAttachesOnceAPageNavigatesUnderTheTarget(t *testing.T) {
	fx := newDriverFixture(t, Bridge{Target: testTarget}, "about:blank")
	select {
	case <-fx.attached:
		t.Fatal("attached to a page outside the target")
	case <-time.After(300 * time.Millisecond):
	}
	fx.f.navigate(fx.f.target("ST1"), testShell)
	fx.waitAttached(t)
}

func TestDriverRelaysPageEventsInOrder(t *testing.T) {
	fx := newDriverFixture(t, Bridge{Target: testTarget}, testShell)
	fx.waitAttached(t)
	shell := fx.f.target("ST1")
	for _, e := range []string{`{"n":1}`, `{"n":2}`, `{"n":3}`} {
		fx.f.binding(shell, Binding, e)
	}
	fx.f.binding(shell, "__other", `{"n":"not ours"}`)
	fx.f.binding(shell, Binding, `{"n":4}`)
	got := fx.waitEvents(t, 4)
	if want := []string{`{"n":1}`, `{"n":2}`, `{"n":3}`, `{"n":4}`}; !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}

// Only pages under the target speak to the plugin: a page elsewhere can't
// forge a message, whether it opened there or navigated away, and its
// documents lose the binding before their own scripts run.
func TestDriverDropsEventsFromOutsideTheTarget(t *testing.T) {
	fx := newDriverFixture(t, Bridge{Target: testTarget}, testShell)
	fx.waitAttached(t)
	shell := fx.f.target("ST1")
	other := fx.f.newPage("https://evil.example.test/overlay/")
	if _, ok := fx.f.waitCommand("Runtime.runIfWaitingForDebugger", 5*time.Second); !ok {
		t.Fatalf("the other page never resumed: %v", fx.f.commands())
	}
	fx.f.mu.Lock()
	scripts := slices.Clone(other.scripts)
	fx.f.mu.Unlock()
	if len(scripts) != 1 || !strings.Contains(scripts[0], `delete window["__platypus"]`) {
		t.Fatalf("the other page keeps the binding: scripts %q", scripts)
	}
	fx.f.binding(other, Binding, `{"n":"forged"}`)
	fx.f.binding(shell, Binding, `{"n":1}`)
	fx.f.navigate(shell, "https://evil.example.test/login")
	fx.f.binding(shell, Binding, `{"n":"forged too"}`)
	fx.f.navigate(shell, testShell)
	fx.f.binding(shell, Binding, `{"n":2}`)
	if got, want := fx.waitEvents(t, 2), []string{`{"n":1}`, `{"n":2}`}; !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}

func TestDriverCallsThePageFunction(t *testing.T) {
	fx := newDriverFixture(t, Bridge{Target: testTarget}, testShell)
	fx.waitAttached(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	args := []json.RawMessage{json.RawMessage(`"MessageDownloadGame"`), json.RawMessage(`{"myGameId":111,"s":"</script> "}`), json.RawMessage(`-1`)}
	v, err := fx.d.Call(ctx, "pbSend", args)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Fn   string            `json:"fn"`
		Args []json.RawMessage `json:"args"`
	}
	if err := json.Unmarshal(v, &got); err != nil {
		t.Fatalf("value %s: %v", v, err)
	}
	if got.Fn != "pbSend" || len(got.Args) != 3 {
		t.Fatalf("page saw %+v", got)
	}
	var obj map[string]any
	if err := json.Unmarshal(got.Args[1], &obj); err != nil || obj["s"] != "</script> " {
		t.Fatalf("argument lost on the way: %s", got.Args[1])
	}

	// undefined is null; a throw is a PageError with the page's words.
	fx.f.onCall = func(_ *fakeTarget, fn string, _ []json.RawMessage) (any, string, bool) {
		if fn == "boom" {
			return nil, "TypeError: boom is broken", false
		}
		return nil, "", false
	}
	if v, err := fx.d.Call(ctx, "nothing", nil); err != nil || string(v) != "null" {
		t.Fatalf("undefined: %s, %v", v, err)
	}
	_, err = fx.d.Call(ctx, "boom", nil)
	var pe *PageError
	if !errors.As(err, &pe) || pe.Message != "TypeError: boom is broken" {
		t.Fatalf("throw: %v", err)
	}
}

func TestDriverSwapServesThePageThroughFetch(t *testing.T) {
	html := "<!doctype html><title>bridge</title>"
	fx := newDriverFixture(t, Bridge{Target: testTarget, Page: &Page{URL: testPage, HTML: html}}, testShell)
	fx.waitAttached(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := fx.d.Swap(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-fx.f.served:
		if got.url != testPage || got.body != html || got.code != 200 {
			t.Fatalf("served %+v", got)
		}
	default:
		t.Fatal("the navigation wasn't served from interception")
	}
	if !slices.Contains(fx.f.commands(), "ST1:Page.navigate") {
		t.Fatalf("navigated the wrong session: %v", fx.f.commands())
	}
	// Calls go to the swapped page (still under the target).
	if _, err := fx.d.Call(ctx, "pbSend", nil); err != nil {
		t.Fatal(err)
	}
	// Anything else the browser pauses continues unchanged.
	fx.f.event("", "Fetch.requestPaused", map[string]any{"requestId": "X1", "request": map[string]any{"url": "https://shell.example.test/other.js"}})
	if m, ok := fx.f.waitCommand("Fetch.continueRequest", 5*time.Second); !ok || !strings.Contains(string(m.Params), `"X1"`) {
		t.Fatalf("other request not continued: %v", fx.f.commands())
	}
}

func TestDriverSwapFailsAtOnceWhenThePageCloses(t *testing.T) {
	fx := newDriverFixture(t, Bridge{Target: testTarget, Page: &Page{URL: testPage, HTML: "<p>bridge</p>"}}, testShell)
	fx.waitAttached(t)
	fx.f.mu.Lock()
	fx.f.stallNav = true
	fx.f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fx.d.Swap(ctx) }()
	if _, ok := fx.f.waitCommand("Page.navigate", 5*time.Second); !ok {
		t.Fatalf("no navigation: %v", fx.f.commands())
	}
	fx.f.event("", "Target.detachedFromTarget", map[string]any{"sessionId": "ST1"})
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "closed") {
			t.Fatalf("Swap = %v, want the page-closed error", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Swap still waits after its page closed")
	}
}

// The page closes while its navigation is still unanswered (a closed
// session's commands get no answer): Swap fails at once, not at its timeout.
func TestDriverSwapFailsWhenThePageClosesBeforeNavigateAnswers(t *testing.T) {
	fx := newDriverFixture(t, Bridge{Target: testTarget, Page: &Page{URL: testPage, HTML: "<p>bridge</p>"}}, testShell)
	fx.waitAttached(t)
	fx.f.mu.Lock()
	fx.f.holdNav = true
	fx.f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fx.d.Swap(ctx) }()
	if _, ok := fx.f.waitCommand("Page.navigate", 5*time.Second); !ok {
		t.Fatalf("no navigation: %v", fx.f.commands())
	}
	fx.f.event("", "Target.detachedFromTarget", map[string]any{"sessionId": "ST1"})
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "closed") {
			t.Fatalf("Swap = %v, want the page-closed error", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Swap still waits for the navigation of a closed page")
	}
}

func TestDriverWaitsForDevToolsToComeUp(t *testing.T) {
	f, err := newFakeCDP(0, testShell)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	f.misses = 5
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d, err := dialDriver(ctx, Bridge{Port: f.port, Target: testTarget}, nil, nil, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()

	// A port nobody serves: the wait ends with the context.
	ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	f2, _ := newFakeCDP(0)
	port := f2.port
	f2.Close()
	if _, err := dialDriver(ctx, Bridge{Port: port, Target: testTarget}, nil, nil, t.Logf); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want a deadline, got %v", err)
	}
}

func TestDriverCallTimesOut(t *testing.T) {
	// No page under the target: the call waits for one, then gives up.
	fx := newDriverFixture(t, Bridge{Target: testTarget}, "about:blank")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := fx.d.Call(ctx, "pbSend", nil); err == nil || !strings.Contains(err.Error(), "no page under") {
		t.Fatalf("want a not-attached timeout, got %v", err)
	}

	// The page never answers: the call ends with its context.
	fx.f.navigate(fx.f.target("ST1"), testShell)
	fx.waitAttached(t)
	fx.f.onCall = func(*fakeTarget, string, []json.RawMessage) (any, string, bool) { return nil, "", true }
	ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := fx.d.Call(ctx, "pbSend", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want a deadline, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the timeout didn't bound the call")
	}
	fx.d.mu.Lock()
	pending := len(fx.d.pending)
	fx.d.mu.Unlock()
	if pending != 0 {
		t.Fatalf("%d answers still pending after the timeout", pending)
	}
}

func TestDriverClientExitFailsPendingCalls(t *testing.T) {
	fx := newDriverFixture(t, Bridge{Target: testTarget}, testShell)
	fx.waitAttached(t)
	fx.f.onCall = func(*fakeTarget, string, []json.RawMessage) (any, string, bool) { return nil, "", true }
	errc := make(chan error, 1)
	go func() {
		_, err := fx.d.Call(context.Background(), "pbSend", nil)
		errc <- err
	}()
	if _, ok := fx.f.waitCommand("Runtime.evaluate", 5*time.Second); !ok {
		t.Fatal("the call never reached the page")
	}
	fx.f.dropClient()
	select {
	case err := <-errc:
		if !errors.Is(err, errClosed) {
			t.Fatalf("want errClosed, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the pending call outlived the client")
	}
	// Later calls fail at once.
	if _, err := fx.d.Call(context.Background(), "pbSend", nil); !errors.Is(err, errClosed) {
		t.Fatalf("after exit: %v", err)
	}
	if err := fx.d.Swap(context.Background()); err == nil {
		t.Fatal("swap after exit succeeded")
	}
}
