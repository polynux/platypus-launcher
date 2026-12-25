package cloudsync

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"platypus/internal/types"
)

type call struct {
	Method string
	Params map[string]any
}

// fakeBackend plays a store plugin: handlers answer by method.
type fakeBackend struct {
	mu       sync.Mutex
	offers   bool
	asked    int // Offers calls
	calls    []call
	handlers map[string]func(ctx context.Context, params map[string]any) (any, error)
}

func newBackend() *fakeBackend {
	return &fakeBackend{offers: true, handlers: map[string]func(context.Context, map[string]any) (any, error){}}
}

func (f *fakeBackend) Offers(context.Context, string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	return f.offers
}

func (f *fakeBackend) offered() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked
}

func (f *fakeBackend) Call(ctx context.Context, _ string, method string, params, result any) error {
	raw, _ := json.Marshal(params)
	var p map[string]any
	_ = json.Unmarshal(raw, &p)
	f.mu.Lock()
	f.calls = append(f.calls, call{method, p})
	h := f.handlers[method]
	f.mu.Unlock()
	if h == nil {
		return errors.New("no handler for " + method)
	}
	res, err := h(ctx, p)
	if err != nil || result == nil {
		return err
	}
	out, _ := json.Marshal(res)
	return json.Unmarshal(out, result)
}

func (f *fakeBackend) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, c.Method)
	}
	return out
}

func (f *fakeBackend) count(method string) int {
	n := 0
	for _, m := range f.methods() {
		if m == method {
			n++
		}
	}
	return n
}

func (f *fakeBackend) last(method string) call {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].Method == method {
			return f.calls[i]
		}
	}
	return call{}
}

func (f *fakeBackend) answer(method string, res any) {
	f.mu.Lock()
	f.handlers[method] = func(context.Context, map[string]any) (any, error) { return res, nil }
	f.mu.Unlock()
}

// untilCanceled makes method work until job.cancel, like a real plugin. started
// closes when it is called.
func (f *fakeBackend) untilCanceled(method string) (started chan struct{}) {
	started = make(chan struct{})
	stop := make(chan struct{})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[method] = func(ctx context.Context, _ map[string]any) (any, error) {
		close(started)
		select {
		case <-stop:
			return nil, errors.New("canceled")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.handlers["job.cancel"] = func(context.Context, map[string]any) (any, error) {
		close(stop)
		return map[string]any{}, nil
	}
	return started
}

type fakeSettings struct{ plugin, game string }

func (s fakeSettings) CloudPluginMode(string) string { return s.plugin }
func (s fakeSettings) CloudGameMode(string) string   { return s.game }

type events struct {
	mu   sync.Mutex
	list []types.CloudEvent
}

func (e *events) emit(ev types.CloudEvent) {
	e.mu.Lock()
	e.list = append(e.list, ev)
	e.mu.Unlock()
}

// wantReasons fails for an event whose text is Platypus's own but has no
// reason: the UI could only show it in English.
func (e *events) wantReasons(t *testing.T) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ev := range e.list {
		conflict := ev.Prompt == types.CloudPromptConflict || (ev.Status != nil && ev.Status.State == types.CloudStateConflict)
		switch ev.Kind {
		case types.CloudEvPrompt, types.CloudEvSkipped, types.CloudEvFailed:
			if ev.Reason == "" && !conflict {
				t.Errorf("%s event without a reason: %q", ev.Kind, ev.Message)
			}
		}
	}
}

func (e *events) kinds() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, ev := range e.list {
		out = append(out, ev.Kind)
	}
	return out
}

func (e *events) find(kind string) *types.CloudEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := len(e.list) - 1; i >= 0; i-- {
		if e.list[i].Kind == kind {
			ev := e.list[i]
			return &ev
		}
	}
	return nil
}

var game = Game{ID: "p.echo.tiny", PluginID: "echo", StoreID: "tiny", Title: "Echo Tiny"}
var cctx = types.CloudContext{OS: "linux", Home: "/home/u", InstallDir: "/home/u/Games/echo/tiny"}

type rig struct {
	be     *fakeBackend
	ev     *events
	o      *Orchestrator
	sleeps []time.Duration
	state  string
	jobN   int
}

func newRig(t *testing.T, set fakeSettings) *rig {
	t.Helper()
	r := &rig{be: newBackend(), ev: &events{}, state: filepath.Join(t.TempDir(), "cloud.json")}
	r.o = r.build(set)
	t.Cleanup(func() { r.o.Shutdown(time.Second); r.ev.wantReasons(t) })
	return r
}

var rigMu sync.Mutex

func (r *rig) build(set fakeSettings) *Orchestrator {
	return New(Options{
		Backend: r.be, Settings: set, StatePath: r.state, Emit: r.ev.emit,
		Sleep: func(ctx context.Context, d time.Duration) error {
			rigMu.Lock()
			r.sleeps = append(r.sleeps, d)
			rigMu.Unlock()
			return ctx.Err()
		},
		NewJobID: func() string {
			rigMu.Lock()
			defer rigMu.Unlock()
			r.jobN++
			return "job-" + string(rune('0'+r.jobN))
		},
	})
}

func status(state string, counts types.CloudCounts, extra ...func(*types.CloudStatus)) types.CloudStatus {
	st := types.CloudStatus{State: state, Counts: counts, Stamp: "s1"}
	for _, f := range extra {
		f(&st)
	}
	return st
}

func conflictStatus() types.CloudStatus {
	return status(types.CloudStateConflict, types.CloudCounts{Conflict: 1}, func(s *types.CloudStatus) {
		s.Message = "1 file changed on both sides"
		s.Conflicts = []types.CloudConflict{{Path: "save.dat",
			Local: types.CloudFile{Size: 10, Mtime: 100}, Remote: types.CloudFile{Size: 12, Mtime: 200, Machine: "Deck"}}}
	})
}

func TestPullHappensBeforeLaunchWhenTheCloudHasNewerFiles(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Download: 2, Same: 1}))
	r.be.answer("cloud.pull", status(types.CloudStateSynced, types.CloudCounts{Same: 3}))

	d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
	if !d.Proceed || !d.Sync || d.Prompt != "" {
		t.Fatalf("decision %+v", d)
	}
	if got := r.be.methods(); !slices.Equal(got, []string{"cloud.status", "cloud.pull"}) {
		t.Fatalf("calls %v, want status then pull", got)
	}
	pull := r.be.last("cloud.pull")
	if pull.Params["id"] != "tiny" || pull.Params["jobId"] == "" || pull.Params["ctx"] == nil {
		t.Fatalf("pull params %+v", pull.Params)
	}
	if st := r.o.Last(game.ID); st == nil || st.State != types.CloudStateSynced {
		t.Fatalf("last status %+v", st)
	}
	if ev := r.ev.find(types.CloudEvStatus); ev == nil || ev.Message != "Downloaded 2 files from the cloud" {
		t.Fatalf("the user should hear what the pull did: %+v", ev)
	}
	// The feed logs downloads from Done, not from the message text (issue #145).
	if ev := r.ev.find(types.CloudEvStatus); ev == nil || ev.Done != 2 {
		t.Fatalf("the pull status should carry the downloaded count: %+v", ev)
	}
}

func TestACleanGameLaunchesWithoutAPull(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStateSynced, types.CloudCounts{Same: 3}))
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); !d.Proceed || !d.Sync {
		t.Fatalf("%+v", d)
	}
	if r.be.count("cloud.pull") != 0 {
		t.Fatal("pulled although nothing changed in the cloud")
	}
}

func TestAConflictBlocksTheLaunchUntilTheUserChooses(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", conflictStatus())

	d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
	if d.Proceed || d.Prompt != types.CloudPromptConflict || d.Status == nil || len(d.Status.Conflicts) != 1 {
		t.Fatalf("a conflict must block: %+v", d)
	}
	if ev := r.ev.find(types.CloudEvPrompt); ev == nil || ev.Prompt != types.CloudPromptConflict || ev.GameID != game.ID {
		t.Fatalf("no conflict prompt event: %v", r.ev.kinds())
	}
	if r.be.count("cloud.pull")+r.be.count("cloud.push") != 0 {
		t.Fatal("moved files while a conflict is open")
	}

	// The same launch again is blocked again: nothing was decided.
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); d.Proceed {
		t.Fatal("the second attempt went through without a choice")
	}

	// The user resolves, and the launch goes through.
	r.be.answer("cloud.resolve", status(types.CloudStateSynced, types.CloudCounts{Same: 3}))
	r.be.answer("cloud.status", status(types.CloudStateSynced, types.CloudCounts{Same: 3}))
	if _, err := r.o.Resolve(context.Background(), game, cctx, map[string]string{"save.dat": "remote"}); err != nil {
		t.Fatal(err)
	}
	if ch := r.be.last("cloud.resolve").Params["choices"].(map[string]any); ch["save.dat"] != "remote" {
		t.Fatalf("choices %v", ch)
	}
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); !d.Proceed {
		t.Fatalf("still blocked after resolving: %+v", d)
	}
}

func TestConflictAfterAPullStillBlocks(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Download: 1, Conflict: 1}))
	r.be.answer("cloud.pull", conflictStatus())
	d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
	if d.Proceed || d.Prompt != types.CloudPromptConflict {
		t.Fatalf("%+v", d)
	}
	if r.be.count("cloud.pull") != 1 {
		t.Fatal("the files that changed only in the cloud should still be pulled")
	}
}

func TestAnUnreachableStoreAsksForConfirmation(t *testing.T) {
	for _, state := range []string{types.CloudStateOffline, types.CloudStateError} {
		r := newRig(t, fakeSettings{})
		r.be.answer("cloud.status", status(state, types.CloudCounts{}, func(s *types.CloudStatus) { s.Message = "no route to the store" }))
		d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
		if d.Proceed || d.Prompt != types.CloudPromptOffline || d.Message != "no route to the store" ||
			d.Reason != types.CloudReasonUnreachable || d.Detail != "no route to the store" {
			t.Fatalf("%s: %+v", state, d)
		}
		// "Launch anyway" lets exactly one launch through.
		if d := r.o.BeforeLaunch(context.Background(), game, cctx, true); !d.Proceed {
			t.Fatalf("%s: launch anyway didn't launch: %+v", state, d)
		}
		before := len(r.be.methods())
		if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); d.Proceed {
			t.Fatalf("%s: the confirmation outlived one launch in ask mode", state)
		}
		if len(r.be.methods()) == before {
			t.Fatalf("%s: the second launch skipped the cloud step", state)
		}
	}
}

func TestAutoModeStopsAskingOnceTheUserConfirmedAnUnreachableStore(t *testing.T) {
	r := newRig(t, fakeSettings{plugin: types.CloudAuto})
	r.be.answer("cloud.status", status(types.CloudStateOffline, types.CloudCounts{}, func(s *types.CloudStatus) { s.Message = "offline" }))
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); d.Proceed {
		t.Fatal("auto mode went past an unreachable store before the user ever confirmed")
	}
	r.o.Confirm(game.ID)
	d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
	if !d.Proceed || r.ev.find(types.CloudEvSkipped) == nil {
		t.Fatalf("auto mode still asks after the confirmation: %+v %v", d, r.ev.kinds())
	}
	// The confirmation is remembered across restarts.
	again := r.build(fakeSettings{plugin: types.CloudAuto})
	if d := again.BeforeLaunch(context.Background(), game, cctx, false); !d.Proceed {
		t.Fatalf("confirmation lost on restart: %+v", d)
	}
	// ... and conflicts are never skipped.
	r.be.answer("cloud.status", conflictStatus())
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); d.Proceed {
		t.Fatal("auto mode launched over a conflict")
	}
}

func TestAPluginErrorIsTreatedLikeAnUnreachableStore(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.handlers["cloud.status"] = func(context.Context, map[string]any) (any, error) { return nil, errors.New("the plugin crashed") }
	d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
	if d.Proceed || d.Prompt != types.CloudPromptOffline || d.Message == "" {
		t.Fatalf("%+v", d)
	}
}

// A plugin error reaches the user as a plain sentence; the raw reason is kept
// for the Details disclosure, never in the message itself.
func TestAPluginErrorKeepsTheRawReasonOutOfTheMessage(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.handlers["cloud.status"] = func(context.Context, map[string]any) (any, error) {
		return nil, errors.New("invalid params: ctx needs os (linux or windows)")
	}
	st, err := r.o.Check(context.Background(), game, cctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != types.CloudStateError || strings.Contains(st.Message, "invalid params") {
		t.Fatalf("the message shows the raw reason: %+v", st)
	}
	if !strings.Contains(st.Detail, "invalid params") {
		t.Fatalf("the raw reason is lost: %q", st.Detail)
	}
}

func TestAPluginCannotSetAReason(t *testing.T) {
	st := types.CloudStatus{State: types.CloudStateOffline, Message: "from the plugin", Reason: types.CloudReasonBusy}
	st.Normalize()
	if st.Reason != "" || st.Message != "from the plugin" {
		t.Fatalf("%+v", st)
	}
}

func TestAnUnknownStateIsAnError(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", map[string]any{"state": "wobbly"})
	d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
	if d.Proceed || d.Prompt != types.CloudPromptOffline || d.Reason != types.CloudReasonCheckFailed || !strings.Contains(d.Detail, "wobbly") {
		t.Fatalf("%+v", d)
	}
}

// Each way a sync can fail says what failed, not just that something did.
func TestAFailureNamesTheStepThatFailed(t *testing.T) {
	boom := func(context.Context, map[string]any) (any, error) { return nil, errors.New("boom") }
	pull := status(types.CloudStatePending, types.CloudCounts{Download: 1})
	push := status(types.CloudStatePending, types.CloudCounts{Upload: 1})
	n := 0
	changing := func(context.Context, map[string]any) (any, error) {
		n++
		return status(types.CloudStatePending, types.CloudCounts{Upload: 1}, func(s *types.CloudStatus) { s.Stamp = string(rune('a' + n)) }), nil
	}
	for _, c := range []struct {
		name   string
		setup  func(*fakeBackend)
		before bool
		want   types.CloudReason
	}{
		{"check before", func(b *fakeBackend) { b.handlers["cloud.status"] = boom }, true, types.CloudReasonCheckFailed},
		{"pull", func(b *fakeBackend) { b.answer("cloud.status", pull); b.handlers["cloud.pull"] = boom }, true, types.CloudReasonPullFailed},
		{"check after", func(b *fakeBackend) { b.handlers["cloud.status"] = boom }, false, types.CloudReasonCheckFailed},
		{"files", func(b *fakeBackend) { b.handlers["cloud.status"] = changing }, false, types.CloudReasonFilesChanging},
		{"push", func(b *fakeBackend) { b.answer("cloud.status", push); b.handlers["cloud.push"] = boom }, false, types.CloudReasonUploadFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, fakeSettings{})
			c.setup(r.be)
			if c.before {
				if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); d.Reason != c.want {
					t.Fatalf("%+v", d)
				}
				return
			}
			r.o.Exited(game.ID, r.o.Launching(game, cctx), false)
			r.o.Wait()
			if ev := r.ev.find(types.CloudEvFailed); ev == nil || ev.Reason != c.want {
				t.Fatalf("%+v", ev)
			}
		})
	}
}

func TestUnsupportedGamesLaunchAsIsAndAreNotSynced(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStateUnsupported, types.CloudCounts{}, func(s *types.CloudStatus) { s.Message = "no Auto-Cloud rules" }))
	d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
	if !d.Proceed || d.Sync {
		t.Fatalf("%+v", d)
	}
}

func TestModeOffMakesNoCalls(t *testing.T) {
	for _, set := range []fakeSettings{{plugin: types.CloudOff}, {game: types.CloudOff, plugin: types.CloudAuto}} {
		r := newRig(t, set)
		d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
		if !d.Proceed || d.Sync {
			t.Fatalf("%+v", d)
		}
		jid := r.o.Launching(game, cctx)
		r.o.Exited(game.ID, jid, false)
		r.o.Shutdown(time.Second)
		if len(r.be.methods()) != 0 {
			t.Fatalf("off mode called the plugin: %v", r.be.methods())
		}
	}
}

func TestAGameOverrideBeatsThePluginDefault(t *testing.T) {
	r := newRig(t, fakeSettings{plugin: types.CloudOff, game: types.CloudAuto})
	if m := r.o.Mode(game); m != types.CloudAuto {
		t.Fatal(m)
	}
	r = newRig(t, fakeSettings{plugin: "nonsense"})
	if m := r.o.Mode(game); m != DefaultMode {
		t.Fatalf("an unusable saved mode should fall back to %s, got %s", DefaultMode, m)
	}
}

func TestWithoutTheCapabilityNothingIsCalled(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.offers = false
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); !d.Proceed || d.Sync {
		t.Fatalf("%+v", d)
	}
	if _, err := r.o.Check(context.Background(), game, cctx); err == nil {
		t.Fatal("Check succeeded for a plugin without cloud saves")
	}
	if _, err := r.o.Resolve(context.Background(), game, cctx, map[string]string{"a": "local"}); err == nil {
		t.Fatal("Resolve succeeded for a plugin without cloud saves")
	}
	jid := r.o.Launching(game, cctx)
	r.o.Exited(game.ID, jid, false)
	r.o.Shutdown(time.Second)
	if len(r.be.methods()) != 0 {
		t.Fatalf("the plugin was called: %v", r.be.methods())
	}
}

func TestTheOfficialClientRunningStopsTheSync(t *testing.T) {
	running := func(can bool) func(*types.CloudStatus) {
		return func(s *types.CloudStatus) {
			s.Client = &types.CloudClient{Running: true, Name: "Steam", CanLaunch: can}
		}
	}
	t.Run("can launch through the client", func(t *testing.T) {
		r := newRig(t, fakeSettings{})
		r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Download: 1}, running(true)))
		d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
		if d.Proceed || d.Prompt != types.CloudPromptClient {
			t.Fatalf("%+v", d)
		}
		if ev := r.ev.find(types.CloudEvPrompt); ev == nil || ev.Client != "Steam" {
			t.Fatalf("the prompt must name the client: %+v", ev)
		}
		if r.be.count("cloud.pull") != 0 {
			t.Fatal("pulled while the client runs")
		}
		if d := r.o.BeforeLaunch(context.Background(), game, cctx, true); !d.Proceed { // "launch without syncing"
			t.Fatalf("%+v", d)
		}
	})
	t.Run("cannot", func(t *testing.T) {
		r := newRig(t, fakeSettings{})
		r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Download: 1}, running(false)))
		d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
		if !d.Proceed || d.Sync {
			t.Fatalf("the game should launch unsynced with a banner: %+v", d)
		}
		ev := r.ev.find(types.CloudEvSkipped)
		if ev == nil || ev.Client != "Steam" || ev.Message == "" {
			t.Fatalf("no explanation: %v", r.ev.kinds())
		}
		if r.be.count("cloud.pull") != 0 {
			t.Fatal("pulled while the client runs")
		}
	})
	t.Run("after exit", func(t *testing.T) {
		r := newRig(t, fakeSettings{})
		r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 1}, running(true)))
		jid := r.o.Launching(game, cctx)
		r.o.Exited(game.ID, jid, false)
		r.o.Wait()
		if r.be.count("cloud.push") != 0 {
			t.Fatal("pushed while the client runs")
		}
		if r.ev.find(types.CloudEvSkipped) == nil || len(r.o.PendingPushes()) != 0 {
			t.Fatalf("%v %v", r.ev.kinds(), r.o.PendingPushes())
		}
	})
}

func TestPushHappensAfterExitOnceTheFilesAreStable(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 2, Same: 1}))
	r.be.answer("cloud.push", status(types.CloudStateSynced, types.CloudCounts{Same: 3}))

	jid := r.o.Launching(game, cctx)
	if p := r.o.PendingPushes(); len(p) != 1 || p[0].GameID != game.ID {
		t.Fatalf("no push recorded when the game launched: %+v", p)
	}
	r.o.Exited(game.ID, jid, false)
	r.o.Wait()

	if got := r.be.methods(); !slices.Equal(got, []string{"cloud.status", "cloud.status", "cloud.push"}) {
		t.Fatalf("calls %v, want two readings then the push", got)
	}
	if !slices.Equal(r.sleeps, []time.Duration{2 * time.Second}) {
		t.Fatalf("sleeps %v, want one 2 s pause between the two readings", r.sleeps)
	}
	ev := r.ev.find(types.CloudEvPushed)
	if ev == nil || ev.Message != "Saved 2 files to the cloud" || ev.Status == nil {
		t.Fatalf("no pushed event: %v %+v", r.ev.kinds(), ev)
	}
	if len(r.o.PendingPushes()) != 0 {
		t.Fatal("the push is still owed after it completed")
	}
}

// A push that uploads nothing (the plugin answers pending with the uploads
// still counted, like steam-standalone before its push phase) is a skip,
// not a save: the message says why.
func TestAPushThatUploadsNothingIsSkipped(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 2, Same: 1}))
	r.be.answer("cloud.push", status(types.CloudStatePending, types.CloudCounts{Upload: 2},
		func(s *types.CloudStatus) { s.Message = "Uploading saves isn't enabled yet." }))

	jid := r.o.Launching(game, cctx)
	r.o.Exited(game.ID, jid, false)
	r.o.Wait()

	if got := r.be.methods(); !slices.Equal(got, []string{"cloud.status", "cloud.status", "cloud.push"}) {
		t.Fatalf("calls %v, want two readings then the push", got)
	}
	ev := r.ev.find(types.CloudEvSkipped)
	if ev == nil || ev.Reason != types.CloudReasonNotUploaded || ev.Detail != "Uploading saves isn't enabled yet." || ev.Status == nil {
		t.Fatalf("no skipped event: %v %+v", r.ev.kinds(), ev)
	}
	if len(r.o.PendingPushes()) != 0 {
		t.Fatal("the push is still owed after it completed")
	}
}

func TestAGameThatKeepsWritingDelaysThePush(t *testing.T) {
	r := newRig(t, fakeSettings{})
	n := 0
	r.be.handlers["cloud.status"] = func(context.Context, map[string]any) (any, error) {
		n++
		stamp := "settled"
		if n <= 3 {
			stamp = string(rune('a' + n)) // the files change on each of the first three readings
		}
		return types.CloudStatus{State: types.CloudStatePending, Counts: types.CloudCounts{Upload: 1}, Stamp: stamp}, nil
	}
	r.be.answer("cloud.push", status(types.CloudStateSynced, types.CloudCounts{Same: 1}))
	jid := r.o.Launching(game, cctx)
	r.o.Exited(game.ID, jid, false)
	r.o.Wait()
	// Readings: a, b, c, settled, settled -> stable on the fifth.
	if r.be.count("cloud.status") != 5 || r.be.count("cloud.push") != 1 || len(r.sleeps) != 4 {
		t.Fatalf("status %d, push %d, sleeps %v", r.be.count("cloud.status"), r.be.count("cloud.push"), r.sleeps)
	}
}

func TestWithoutAStampTheCountsDecideStability(t *testing.T) {
	r := newRig(t, fakeSettings{})
	n := 0
	r.be.handlers["cloud.status"] = func(context.Context, map[string]any) (any, error) {
		n++
		return types.CloudStatus{State: types.CloudStatePending, Counts: types.CloudCounts{Upload: min(n, 2)}}, nil
	}
	r.be.answer("cloud.push", status(types.CloudStateSynced, types.CloudCounts{Same: 2}))
	jid := r.o.Launching(game, cctx)
	r.o.Exited(game.ID, jid, false)
	r.o.Wait()
	if r.be.count("cloud.status") != 3 || r.be.count("cloud.push") != 1 {
		t.Fatalf("status %d, push %d", r.be.count("cloud.status"), r.be.count("cloud.push"))
	}
}

func TestAFilesThatNeverSettleAreNotPushed(t *testing.T) {
	r := newRig(t, fakeSettings{})
	n := 0
	r.be.handlers["cloud.status"] = func(context.Context, map[string]any) (any, error) {
		n++
		return types.CloudStatus{State: types.CloudStatePending, Counts: types.CloudCounts{Upload: 1}, Stamp: string(rune('a' + n))}, nil
	}
	jid := r.o.Launching(game, cctx)
	r.o.Exited(game.ID, jid, false)
	r.o.Wait()
	if r.be.count("cloud.push") != 0 {
		t.Fatal("pushed files that were still changing")
	}
	if r.ev.find(types.CloudEvFailed) == nil || len(r.o.PendingPushes()) != 1 {
		t.Fatalf("the push should stay owed and tell the user: %v %v", r.ev.kinds(), r.o.PendingPushes())
	}
}

func TestNothingToUploadMeansNoPush(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStateSynced, types.CloudCounts{Same: 3}))
	jid := r.o.Launching(game, cctx)
	r.o.Exited(game.ID, jid, false)
	r.o.Wait()
	if r.be.count("cloud.push") != 0 || len(r.o.PendingPushes()) != 0 {
		t.Fatalf("%v %v", r.be.methods(), r.o.PendingPushes())
	}
}

func TestAConflictAfterExitIsReportedNotPushed(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", conflictStatus())
	jid := r.o.Launching(game, cctx)
	r.o.Exited(game.ID, jid, false)
	r.o.Wait()
	ev := r.ev.find(types.CloudEvFailed)
	if r.be.count("cloud.push") != 0 || ev == nil || ev.Status == nil || len(ev.Status.Conflicts) != 1 {
		t.Fatalf("%v %+v", r.be.methods(), ev)
	}
}

func TestAFailedLaunchPushesNothing(t *testing.T) {
	r := newRig(t, fakeSettings{})
	jid := r.o.Launching(game, cctx)
	r.o.Exited(game.ID, jid, true)
	r.o.Shutdown(time.Second)
	if len(r.be.methods()) != 0 || len(r.o.PendingPushes()) != 0 {
		t.Fatalf("%v %v", r.be.methods(), r.o.PendingPushes())
	}
}

func TestAnAbandonedLaunchOwesNothing(t *testing.T) {
	r := newRig(t, fakeSettings{})
	jid := r.o.Launching(game, cctx)
	r.o.Abandon(game.ID, jid)
	if len(r.o.PendingPushes()) != 0 {
		t.Fatal("still owed")
	}
}

func TestAPushInterruptedByPlatypusQuittingRunsAtTheNextStart(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 1}))
	jid := r.o.Launching(game, cctx)

	// Platypus quits while the game runs: the game's exit arrives during shutdown.
	r.o.Shutdown(time.Second)
	r.o.Exited(game.ID, jid, false)
	if len(r.be.methods()) != 0 {
		t.Fatalf("started a sync during shutdown: %v", r.be.methods())
	}
	owed := r.o.PendingPushes()
	if len(owed) != 1 {
		t.Fatalf("the push wasn't kept: %+v", owed)
	}

	// Next start.
	r.be.answer("cloud.push", status(types.CloudStateSynced, types.CloudCounts{Same: 1}))
	next := r.build(fakeSettings{})
	if got := next.PendingPushes(); len(got) != 1 || got[0].GameID != game.ID || got[0].Ctx.InstallDir != cctx.InstallDir {
		t.Fatalf("the owed push didn't survive a restart: %+v", got)
	}
	next.Resume()
	next.Wait()
	if r.be.count("cloud.push") != 1 {
		t.Fatalf("calls %v", r.be.methods())
	}
	if len(next.PendingPushes()) != 0 {
		t.Fatal("still owed after it ran")
	}
	var saved fileState
	data := mustRead(t, r.state)
	if err := json.Unmarshal(data, &saved); err != nil || len(saved.Pending) != 0 {
		t.Fatalf("state file %s: %v", data, err)
	}
}

func TestAnInterruptedPushIsResentWithTheSameJobIDButAFailedOneIsNot(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 1}))
	var pushes []string
	blocked := make(chan struct{})
	r.be.handlers["cloud.push"] = func(ctx context.Context, p map[string]any) (any, error) {
		pushes = append(pushes, p["jobId"].(string))
		if len(pushes) == 1 {
			close(blocked)
			<-ctx.Done() // Platypus quits mid-push
			return nil, ctx.Err()
		}
		return status(types.CloudStateOffline, types.CloudCounts{}, func(s *types.CloudStatus) { s.Message = "offline" }), nil
	}
	jid := r.o.Launching(game, cctx)
	r.o.Exited(game.ID, jid, false)
	<-blocked
	r.o.Shutdown(50 * time.Millisecond)

	next := r.build(fakeSettings{})
	next.Resume()
	next.Wait() // second push: offline -> still owed, with a new id
	if len(pushes) != 2 || pushes[0] != pushes[1] {
		t.Fatalf("an interrupted push must be resent under its job id: %v", pushes)
	}
	owed := next.PendingPushes()
	if len(owed) != 1 || owed[0].JobID == pushes[1] {
		t.Fatalf("a push that ended offline needs a fresh job id next time: %+v (used %v)", owed, pushes)
	}
}

func TestCancelStopsAPushAndKeepsItOwed(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 1}))
	started := make(chan string, 1)
	r.be.handlers["cloud.push"] = func(ctx context.Context, p map[string]any) (any, error) {
		started <- p["jobId"].(string)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	cancelled := make(chan string, 1)
	r.be.handlers["job.cancel"] = func(_ context.Context, p map[string]any) (any, error) {
		cancelled <- p["jobId"].(string)
		return map[string]any{}, nil
	}
	jid := r.o.Launching(game, cctx)
	r.o.Exited(game.ID, jid, false)
	id := <-started
	if info := r.o.Info(game); info.Busy != "push" {
		t.Fatalf("the game should be busy: %+v", info)
	}
	if !r.o.Cancel(game.ID) {
		t.Fatal("Cancel found no job")
	}
	select {
	case got := <-cancelled:
		if got != id {
			t.Fatalf("job.cancel for %q, want %q", got, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the plugin was never told job.cancel")
	}
	r.o.Wait()
	if r.ev.find(types.CloudEvCanceled) == nil {
		t.Fatalf("no canceled event: %v", r.ev.kinds())
	}
	if len(r.o.PendingPushes()) != 1 {
		t.Fatal("a canceled push should stay owed")
	}
	if r.o.Cancel(game.ID) {
		t.Fatal("Cancel found a job that had ended")
	}
}

func TestCancelDuringThePreLaunchPullBlocksTheLaunchWithAnExplanation(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Download: 1}))
	started := r.be.untilCanceled("cloud.pull")
	done := make(chan Decision, 1)
	go func() { done <- r.o.BeforeLaunch(context.Background(), game, cctx, false) }()
	<-started
	if !r.o.Cancel(game.ID) {
		t.Fatal("no job to cancel")
	}
	d := <-done
	if d.Proceed || d.Prompt != types.CloudPromptOffline || d.Message == "" {
		t.Fatalf("%+v", d)
	}
	if r.ev.find(types.CloudEvCanceled) == nil {
		t.Fatalf("%v", r.ev.kinds())
	}
}

func TestLaunchingAgainEndsAPostExitSyncStillWaiting(t *testing.T) {
	r := newRig(t, fakeSettings{})
	reading := make(chan struct{}, 1)
	r.be.handlers["cloud.status"] = func(ctx context.Context, p map[string]any) (any, error) {
		select {
		case reading <- struct{}{}:
		default:
		}
		return types.CloudStatus{State: types.CloudStatePending, Counts: types.CloudCounts{Upload: 1}, Stamp: time.Now().String()}, nil
	}
	r.be.answer("cloud.push", status(types.CloudStateSynced, types.CloudCounts{Same: 1}))
	r.be.answer("job.cancel", map[string]any{})
	r.o = New(Options{Backend: r.be, Settings: fakeSettings{}, Emit: r.ev.emit, StatePath: r.state,
		Sleep: func(ctx context.Context, d time.Duration) error { <-ctx.Done(); return ctx.Err() }}) // waits for the cancel
	jid := r.o.Launching(game, cctx)
	r.o.Exited(game.ID, jid, false)
	<-reading
	r.be.answer("cloud.status", status(types.CloudStateSynced, types.CloudCounts{Same: 1}))
	d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
	if !d.Proceed {
		t.Fatalf("relaunch while the old sync was waiting: %+v", d)
	}
	r.o.Wait()
	if r.be.count("cloud.push") != 0 {
		t.Fatal("the abandoned post-exit sync pushed")
	}
}

func TestProgressReachesTheUIOnlyForRunningJobs(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Download: 1}))
	var jobID string
	r.be.handlers["cloud.pull"] = func(ctx context.Context, p map[string]any) (any, error) {
		jobID = p["jobId"].(string)
		raw, _ := json.Marshal(types.CloudProgress{ID: "tiny", JobID: jobID, Phase: "download", Done: 1, Total: 4})
		r.o.Progress("echo", raw)
		other, _ := json.Marshal(types.CloudProgress{ID: "tiny", JobID: "not-mine", Phase: "download", Done: 1, Total: 4})
		r.o.Progress("echo", other)
		wrongPlugin, _ := json.Marshal(types.CloudProgress{ID: "tiny", JobID: jobID, Phase: "download", Done: 2, Total: 4})
		r.o.Progress("other-plugin", wrongPlugin)
		return status(types.CloudStateSynced, types.CloudCounts{Same: 1}), nil
	}
	r.o.BeforeLaunch(context.Background(), game, cctx, false)
	var progress []types.CloudEvent
	r.ev.mu.Lock()
	for _, e := range r.ev.list {
		if e.Kind == types.CloudEvProgress {
			progress = append(progress, e)
		}
	}
	r.ev.mu.Unlock()
	if len(progress) != 1 || progress[0].GameID != game.ID || progress[0].Phase != "download" || progress[0].Done != 1 || progress[0].Total != 4 {
		t.Fatalf("%+v", progress)
	}
}

func TestResolveRefusesChoicesTheLastStatusDidNotList(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", conflictStatus())
	if _, err := r.o.Check(context.Background(), game, cctx); err != nil {
		t.Fatal(err)
	}
	for name, ch := range map[string]map[string]string{
		"unknown path": {"other.dat": "local"},
		"bad value":    {"save.dat": "both"},
		"empty":        {},
	} {
		if _, err := r.o.Resolve(context.Background(), game, cctx, ch); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if r.be.count("cloud.resolve") != 0 {
		t.Fatal("a refused choice reached the plugin")
	}
}

func TestOnlyOneJobRunsPerGame(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", conflictStatus())
	r.o.Check(context.Background(), game, cctx)
	release := make(chan struct{})
	started := make(chan struct{})
	r.be.handlers["cloud.resolve"] = func(ctx context.Context, p map[string]any) (any, error) {
		close(started)
		<-release
		return status(types.CloudStateSynced, types.CloudCounts{Same: 1}), nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.o.Resolve(context.Background(), game, cctx, map[string]string{"save.dat": "local"})
		done <- err
	}()
	<-started
	if _, err := r.o.Resolve(context.Background(), game, cctx, map[string]string{"save.dat": "local"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second job ran: %v", err)
	}
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); d.Proceed {
		t.Fatalf("launched while a resolve was running: %+v", d)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestContextBuildsNativeAndWindowsLaunches(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	n := ContextFor("/home/u", false, "/g/tiny", "/ignored", "ignored")
	if n.OS != "linux" || n.Home != "/home/u" || n.XDGData != "/home/u/.local/share" || n.XDGConfig != "/cfg" || n.InstallDir != "/g/tiny" || n.PrefixDir != "" || n.WinUser != "" {
		t.Fatalf("native: %+v", n)
	}
	w := ContextFor("/home/u", true, "/g/tiny", "/p/pfx", "steamuser")
	if w.OS != "windows" || w.PrefixDir != "/p/pfx" || w.WinUser != "steamuser" {
		t.Fatalf("windows: %+v", w)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestShutdownEndsAJobNoMatterWhoStartedIt(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Download: 1}))
	r.be.answer("job.cancel", map[string]any{})
	started := make(chan struct{})
	r.be.handlers["cloud.pull"] = func(ctx context.Context, p map[string]any) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan Decision, 1)
	go func() { done <- r.o.BeforeLaunch(context.Background(), game, cctx, false) }()
	<-started
	begin := time.Now()
	r.o.Shutdown(50 * time.Millisecond)
	select {
	case d := <-done:
		if d.Proceed {
			t.Fatal("a pull cut off by shutdown still launched the game")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown left the pre-launch pull running")
	}
	if time.Since(begin) > 3*time.Second {
		t.Fatal("shutdown waited far longer than its grace")
	}
}

func TestLaunchAnywayIsForTheLaunchItWasGrantedFor(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.offers = false
	// A launch that never reaches the cloud step (the plugin is off) uses up
	// the permission...
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, true); !d.Proceed || d.Sync {
		t.Fatalf("%+v", d)
	}
	// ...so the next launch, with the store unreachable, still asks.
	r.be.offers = true
	r.be.answer("cloud.status", status(types.CloudStateOffline, types.CloudCounts{}, func(s *types.CloudStatus) { s.Message = "offline" }))
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); d.Proceed || d.Prompt != types.CloudPromptOffline {
		t.Fatalf("the permission outlived its launch: %+v", d)
	}
}

func TestLaunchAnywayWaitsForAPushStillHoldingTheGame(t *testing.T) {
	r := newRig(t, fakeSettings{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) }) // before Shutdown, which the rig registered first
	pushing := make(chan struct{}, 1)
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 1}))
	r.be.handlers["cloud.push"] = func(context.Context, map[string]any) (any, error) {
		pushing <- struct{}{}
		<-release // a push that doesn't stop when asked
		return status(types.CloudStateSynced, types.CloudCounts{Same: 1}), nil
	}
	r.be.answer("job.cancel", map[string]any{})
	r.o.Exited(game.ID, r.o.Launching(game, cctx), false)
	<-pushing

	d := r.o.BeforeLaunch(context.Background(), game, cctx, true)
	if d.Proceed || d.Prompt != types.CloudPromptOffline {
		t.Fatalf("launch anyway started over a push that still holds the game: %+v", d)
	}
}

func TestAnExitOrAbandonOnlyTouchesItsOwnLaunch(t *testing.T) {
	r := newRig(t, fakeSettings{})
	first := r.o.Launching(game, cctx)
	second := r.o.Launching(game, cctx) // a later launch of the same game took the record
	r.o.Abandon(game.ID, first)
	r.o.Exited(game.ID, first, true)
	owed := r.o.PendingPushes()
	if len(owed) != 1 || owed[0].JobID != second {
		t.Fatalf("the later launch's record was dropped: %+v", owed)
	}
	r.o.Exited(game.ID, first, false)
	r.o.Wait()
	if n := len(r.be.methods()); n != 0 {
		t.Fatalf("the earlier launch's exit made calls %v", r.be.methods())
	}
}

func TestACanceledResolveSaysSo(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", conflictStatus())
	r.o.Check(context.Background(), game, cctx)
	started := r.be.untilCanceled("cloud.resolve")
	done := make(chan error, 1)
	go func() {
		_, err := r.o.Resolve(context.Background(), game, cctx, map[string]string{"save.dat": "remote"})
		done <- err
	}()
	<-started
	if !r.o.Cancel(game.ID) {
		t.Fatal("no job to cancel")
	}
	if err := <-done; !errors.Is(err, ErrCanceled) {
		t.Fatalf("err = %v, want ErrCanceled", err)
	}
	if ev := r.ev.find(types.CloudEvCanceled); ev == nil || ev.GameID != game.ID {
		t.Fatalf("no canceled event for the panel to clear: %v", r.ev.kinds())
	}
}

func TestAPromptNamesTheGame(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", conflictStatus())
	r.o.BeforeLaunch(context.Background(), game, cctx, false)
	if ev := r.ev.find(types.CloudEvPrompt); ev == nil || ev.Title != game.Title {
		t.Fatalf("the prompt must carry the title: %+v", ev)
	}
}

func TestAJobReleasesItsShutdownWatch(t *testing.T) {
	r := newRig(t, fakeSettings{})
	_, j, err := r.o.begin(context.Background(), game, "pull", "")
	if err != nil {
		t.Fatal(err)
	}
	r.o.end(game, j)
	if j.stop() {
		t.Fatal("the shutdown watch of a finished job is still registered")
	}
}

// The launch limit is for the check: a pull that has started runs to its end.
func TestThePullIsNotBoundByTheLaunchLimit(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.o.o.LaunchTimeout = 50 * time.Millisecond
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Download: 1}))
	r.be.handlers["cloud.pull"] = func(ctx context.Context, _ map[string]any) (any, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
			return status(types.CloudStateSynced, types.CloudCounts{Same: 1}), nil
		}
	}
	d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
	if !d.Proceed || !d.Sync || d.Unchecked || d.Status.State != types.CloudStateSynced {
		t.Fatalf("%+v", d)
	}
	if n := r.be.count("job.cancel"); n != 0 {
		t.Fatal("a pull within its own limit was canceled")
	}
}

// The network never blocks a launch, and an unchecked one still owes its push,
// which finds a conflict instead of overwriting newer cloud saves.
func TestAnUncheckedLaunchAsksNothingAndStillOwesItsPush(t *testing.T) {
	offline := func() bool { return false }
	cases := map[string]func(r *rig){
		"slow check": func(r *rig) {
			r.o.o.LaunchTimeout = 30 * time.Millisecond
			r.be.handlers["cloud.status"] = func(ctx context.Context, _ map[string]any) (any, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}
		},
		"offline": func(r *rig) { r.o.o.Online = offline },
		"offline during the check": func(r *rig) {
			r.be.handlers["cloud.status"] = func(context.Context, map[string]any) (any, error) {
				r.o.o.Online = offline
				return status(types.CloudStateOffline, types.CloudCounts{}), nil
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fakeSettings{})
			setup(r)
			d := r.o.BeforeLaunch(context.Background(), game, cctx, false)
			if !d.Proceed || !d.Sync || !d.Unchecked {
				t.Fatalf("%+v", d)
			}
			if ev := r.ev.find(types.CloudEvPrompt); ev != nil {
				t.Fatalf("a dialog over the starting game: %+v", ev)
			}
			r.o.o.Online = func() bool { return true } // back by the time the game ends
			r.be.answer("cloud.status", conflictStatus())
			r.o.Exited(game.ID, r.o.Launching(game, cctx), false)
			r.o.Wait()
			if ev := r.ev.find(types.CloudEvFailed); ev == nil || ev.Status == nil || ev.Status.State != types.CloudStateConflict {
				t.Fatalf("the conflict wasn't reported: %v", r.ev.kinds())
			}
			if r.be.count("cloud.pull")+r.be.count("cloud.push") != 0 {
				t.Fatalf("saves moved: %v", r.be.methods())
			}
		})
	}
}

func TestCancelDuringTheCheckStopsTheLaunchAndSaysSo(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("job.cancel", map[string]any{})
	checking := make(chan struct{})
	r.be.handlers["cloud.status"] = func(ctx context.Context, _ map[string]any) (any, error) {
		close(checking)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan Decision, 1)
	go func() { done <- r.o.BeforeLaunch(context.Background(), game, cctx, false) }()
	<-checking
	r.o.Cancel(game.ID)
	if d := <-done; d.Proceed || d.Prompt != types.CloudPromptOffline {
		t.Fatalf("%+v", d)
	}
	if r.ev.find(types.CloudEvCanceled) == nil {
		t.Fatalf("no canceled event: %v", r.ev.kinds())
	}
}

// The game never starts while the plugin may still be writing its saves:
// giving up on a pull tells the plugin, and only its answer frees the game.
func TestNothingLaunchesWhileAPluginIsStillPulling(t *testing.T) {
	cases := map[string]func(r *rig){
		"canceled":       func(r *rig) { r.o.Cancel(game.ID) },
		"past its limit": func(*rig) {},
	}
	for name, giveUp := range cases {
		t.Run(name, func(t *testing.T) {
			// auto mode, confirmed: the user is no longer asked about an unreachable store.
			r := newRig(t, fakeSettings{plugin: types.CloudAuto})
			r.o.Confirm(game.ID)
			r.o.o.StopGrace = 30 * time.Millisecond
			if name == "past its limit" {
				r.o.o.JobTimeout = 30 * time.Millisecond
			}
			r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Download: 1}))
			r.be.answer("job.cancel", map[string]any{})
			pulling, stopped := make(chan struct{}), make(chan struct{})
			var once sync.Once
			free := func() { once.Do(func() { close(stopped) }) }
			t.Cleanup(free) // before Shutdown, which the rig registered first
			r.be.handlers["cloud.pull"] = func(ctx context.Context, _ map[string]any) (any, error) {
				close(pulling)
				select {
				case <-stopped: // slow to stop after job.cancel
					return nil, errors.New("canceled")
				case <-ctx.Done(): // the caller stops listening, the plugin goes on
					return nil, ctx.Err()
				}
			}
			done := make(chan Decision, 1)
			go func() { done <- r.o.BeforeLaunch(context.Background(), game, cctx, false) }()
			<-pulling
			giveUp(r)
			if d := <-done; d.Proceed || d.Prompt != types.CloudPromptOffline {
				t.Fatalf("%+v", d)
			}
			for i := 0; r.be.count("job.cancel") == 0 && i < 500; i++ {
				time.Sleep(10 * time.Millisecond)
			}
			if n := r.be.count("job.cancel"); n != 1 {
				t.Fatalf("job.cancel sent %d times, want once", n)
			}
			if d := r.o.BeforeLaunch(context.Background(), game, cctx, true); d.Proceed {
				t.Fatal("launch anyway started the game while the plugin writes its saves")
			}
			free()
			r.o.Wait()
			if d := r.o.BeforeLaunch(context.Background(), game, cctx, true); !d.Proceed {
				t.Fatalf("the plugin stopped, the game still can't launch: %+v", d)
			}
		})
	}
}

// A launch that never ran the game says nothing about the push an earlier
// session still owes.
func TestAFailedLaunchKeepsAnEarlierSessionsPush(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 1}))
	r.be.answer("cloud.push", status(types.CloudStateSynced, types.CloudCounts{Same: 1}))
	r.o.Launching(game, cctx) // played offline: its push is still owed
	r.o.Abandon(game.ID, r.o.Launching(game, cctx))
	if n := len(r.o.PendingPushes()); n != 1 {
		t.Fatalf("%d pushes owed after an abandoned launch, want 1", n)
	}
	r.o.Exited(game.ID, r.o.Launching(game, cctx), true)
	r.o.Wait()
	if r.be.count("cloud.push") != 1 || len(r.o.PendingPushes()) != 0 {
		t.Fatalf("the owed push didn't run: %v, owed %+v", r.be.methods(), r.o.PendingPushes())
	}
}

// Offline, the plugin isn't even asked (that may start it), and the push after
// the exit waits quietly for the network instead of failing.
func TestAnOfflineSessionPushesOnceTheNetworkIsBack(t *testing.T) {
	r := newRig(t, fakeSettings{})
	var online atomic.Bool
	r.o.o.Online = online.Load
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 1}))
	r.be.answer("cloud.push", status(types.CloudStateSynced, types.CloudCounts{}))
	asked := r.be.offered()
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); !d.Proceed || !d.Unchecked {
		t.Fatalf("%+v", d)
	}
	if n := r.be.offered() - asked; n != 0 {
		t.Fatalf("the plugin was asked %d times while offline", n)
	}
	jobID := r.o.Launching(game, cctx)
	// The network comes back for a moment while the game runs: its saves are
	// still in use.
	online.Store(true)
	r.o.Resume()
	r.o.Wait()
	if n := r.be.count("cloud.status") + r.be.count("cloud.push"); n != 0 {
		t.Fatalf("a running game's saves were touched: %v", r.be.methods())
	}
	online.Store(false)
	r.o.Exited(game.ID, jobID, false)
	r.o.Wait()
	if kinds := r.ev.kinds(); len(kinds) != 0 {
		t.Fatalf("an offline exit said something: %v", kinds)
	}
	online.Store(true)
	r.o.Resume()
	r.o.Wait()
	if r.be.count("cloud.push") != 1 || r.ev.find(types.CloudEvPushed) == nil {
		t.Fatalf("not pushed once online: %v, %v", r.be.methods(), r.ev.kinds())
	}
}

// Owed pushes run one after another. A game launched meanwhile, or just about
// to start, is left alone: its exit pushes it.
func TestResumeSkipsAGameLaunchedMeanwhile(t *testing.T) {
	r := newRig(t, fakeSettings{})
	var online atomic.Bool
	r.o.o.Online = online.Load
	other := Game{ID: "p.echo.big", PluginID: "echo", StoreID: "big", Title: "Echo Big"}
	for _, g := range []Game{game, other} {
		if d := r.o.BeforeLaunch(context.Background(), g, cctx, false); !d.Proceed {
			t.Fatalf("%+v", d)
		}
		r.o.Exited(g.ID, r.o.Launching(g, cctx), false)
	}
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 1}))
	started, release := make(chan struct{}), make(chan struct{})
	var others atomic.Int32
	r.be.handlers["cloud.push"] = func(_ context.Context, p map[string]any) (any, error) {
		if p["id"] == other.StoreID {
			others.Add(1)
		} else {
			close(started)
			<-release
		}
		return status(types.CloudStateSynced, types.CloudCounts{}), nil
	}
	online.Store(true)
	r.o.Resume()
	<-started
	if d := r.o.BeforeLaunch(context.Background(), other, cctx, false); !d.Proceed || !d.Sync {
		t.Fatalf("%+v", d)
	}
	r.o.Resume() // between the check and the start of the game
	close(release)
	r.o.Wait()
	jobID := r.o.Launching(other, cctx)
	if n := others.Load(); n != 0 {
		t.Fatalf("the launched game's saves were pushed %d times", n)
	}
	r.o.Exited(other.ID, jobID, false)
	r.o.Wait()
	if n := others.Load(); n != 1 {
		t.Fatalf("pushes after the exit = %d, want 1", n)
	}
}

// A relaunch can overlap the end of the session before it. Whatever the order,
// no push starts while the game is about to start, and a launch that stops at a
// question doesn't leave the game marked as running.
func TestARelaunchOverlappingTheLastExit(t *testing.T) {
	r := newRig(t, fakeSettings{})
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 1}))
	r.be.answer("cloud.push", status(types.CloudStateSynced, types.CloudCounts{}))
	first := r.o.Launching(game, cctx)
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); !d.Proceed || !d.Sync {
		t.Fatalf("%+v", d)
	}
	r.o.Exited(game.ID, first, false) // the old session's exit hook, late
	r.o.Wait()
	if n := r.be.count("cloud.push"); n != 0 {
		t.Fatalf("pushed %d times while the game was about to start", n)
	}

	second := r.o.Launching(game, cctx)
	r.be.handlers["cloud.status"] = func(context.Context, map[string]any) (any, error) {
		r.o.Exited(game.ID, second, false) // during the check of a relaunch
		return conflictStatus(), nil
	}
	if d := r.o.BeforeLaunch(context.Background(), game, cctx, false); d.Proceed {
		t.Fatalf("%+v", d)
	}
	r.be.answer("cloud.status", status(types.CloudStatePending, types.CloudCounts{Upload: 1}))
	r.o.Resume()
	r.o.Wait()
	if n := r.be.count("cloud.push"); n != 1 {
		t.Fatalf("the owed push ran %d times once no game ran, want 1", n)
	}
}
