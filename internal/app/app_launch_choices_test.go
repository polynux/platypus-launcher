package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"platypus/internal/types"
)

// Launch choices (protocol 1.28) around echo's "renderers", which has three
// launch entries and shows the one it was started with as --renderer=<id>.

var (
	pickAsk     = types.LaunchPick{Kind: types.LaunchPickAsk}
	pickDefault = types.LaunchPick{Kind: types.LaunchPickDefault}
)

func pickEntry(id string) types.LaunchPick {
	return types.LaunchPick{Kind: types.LaunchPickEntry, ID: id}
}

func choicesManifest(protocols string) string {
	return strings.Replace(fixturesManifest, `"1.16"`, `"1.16",`+protocols, 1)
}

func choicesEnv(t *testing.T, env map[string]string) *fixturesEnv {
	t.Helper()
	return fixturesAppWith(t, env, choicesManifest(`"1.27","1.28"`), false)
}

func preview(t *testing.T, e *fixturesEnv, g types.Game) string {
	t.Helper()
	cmd, err := e.a.PreviewLaunchCommand(g)
	if err != nil {
		t.Fatal(err)
	}
	return cmd
}

// play launches the game, waits for its end and returns what it printed.
func play(t *testing.T, e *fixturesEnv, g types.Game) string {
	t.Helper()
	if _, err := e.a.LaunchGame(g); err != nil {
		t.Fatalf("LaunchGame: %v", err)
	}
	deadline := time.After(20 * time.Second)
	for {
		select {
		case ev := <-e.events:
			if ev.GameID != g.ID || (ev.State != "stopped" && ev.State != "failed") {
				continue
			}
			var out string
			_ = filepath.WalkDir(filepath.Join(e.root, "logs"), func(p string, _ os.DirEntry, _ error) error {
				if data, err := os.ReadFile(p); err == nil && !strings.Contains(filepath.Base(p), "plugin-") {
					out += string(data)
				}
				return nil
			})
			return out
		case <-deadline:
			t.Fatal("the game never ended")
		}
	}
}

func TestLaunchChoiceAskedRememberedAndSent(t *testing.T) {
	e := choicesEnv(t, map[string]string{"ECHO_GAME_SECONDS": "0"})
	g := e.install(t, "renderers", "Echo Renderers")
	c := e.a.GetLaunchChoices(g)
	if len(c.Choices) != 3 || c.Default != "dx11" || c.Pick != pickAsk {
		t.Fatalf("nothing saved: %+v, want three entries to ask about", c)
	}
	if cmd := preview(t, e, g); strings.Contains(cmd, "--renderer") {
		t.Fatalf("without a choice: %s, want the store's default", cmd)
	}

	// Picked for one launch: sent, and not remembered.
	once := g
	vulkan := pickEntry("vulkan")
	once.LaunchPick = &vulkan
	if out := play(t, e, once); !strings.Contains(out, "--renderer=vulkan") {
		t.Fatalf("the game didn't start with the entry picked for this launch:\n%s", out)
	}
	if c := e.a.GetLaunchChoices(g); c.Pick != pickAsk {
		t.Fatalf("a pick for one launch was remembered: %+v", c)
	}

	// Remembered: nothing to ask, and every launch gets it.
	if err := e.a.SetLaunchPick(g.ID, pickEntry("dx12")); err != nil {
		t.Fatal(err)
	}
	if c := e.a.GetLaunchChoices(g); c.Pick != pickEntry("dx12") {
		t.Fatalf("remembered: %+v", c)
	}
	if out := play(t, e, g); !strings.Contains(out, "--renderer=dx12") {
		t.Fatalf("the game didn't start with the remembered entry:\n%s", out)
	}
	// The one picked for this launch wins over it.
	if cmd := preview(t, e, once); !strings.Contains(cmd, "--renderer=vulkan") {
		t.Fatalf("picked over the remembered one: %s", cmd)
	}
	// The store's default is a pick of its own: nothing to ask, nothing sent.
	if err := e.a.SetLaunchPick(g.ID, pickDefault); err != nil {
		t.Fatal(err)
	}
	if c := e.a.GetLaunchChoices(g); c.Pick != pickDefault {
		t.Fatalf("the store's default: %+v", c)
	}
	if cmd := preview(t, e, g); strings.Contains(cmd, "--renderer") {
		t.Fatalf("the store's default sent a choice: %s", cmd)
	}
	if err := e.a.SetLaunchPick(g.ID, pickAsk); err != nil {
		t.Fatal(err)
	}
	if c := e.a.GetLaunchChoices(g); c.Pick != pickAsk {
		t.Fatalf("asking again: %+v", c)
	}
	if err := e.a.SetLaunchPick(g.ID, types.LaunchPick{Kind: "dx12"}); err == nil {
		t.Fatal("a pick of no known kind was saved")
	}
}

// An entry the store no longer lists is ignored, not rewritten, and Play
// doesn't ask because of it.
func TestLaunchChoiceTheStoreDroppedIsIgnored(t *testing.T) {
	e := choicesEnv(t, nil)
	g := e.install(t, "renderers", "Echo Renderers")
	if err := e.a.SetLaunchPick(g.ID, pickEntry("dx9")); err != nil {
		t.Fatal(err)
	}
	if c := e.a.GetLaunchChoices(g); c.Pick != pickDefault || len(c.Choices) != 3 {
		t.Fatalf("a dropped entry: %+v, want the store's default", c)
	}
	if got := e.a.launchPick(g); *got != pickDefault {
		t.Fatalf("a launch would go by %+v", *got)
	}
	if got := e.a.settings.LaunchPick(g.ID); got != pickEntry("dx9") {
		t.Fatalf("the saved pick became %+v", got)
	}
}

func TestLaunchChoiceNothingToAsk(t *testing.T) {
	one := choicesEnv(t, nil)
	tiny := one.install(t, "tiny", "Echo Tiny")
	// A core that speaks 1.28 with a plugin that settled on 1.27.
	old := fixturesAppWith(t, nil, choicesManifest(`"1.27"`), false)
	renderers := old.install(t, "renderers", "Echo Renderers")
	for name, tc := range map[string]struct {
		e *fixturesEnv
		g types.Game
	}{"one entry": {one, tiny}, "a 1.27 plugin": {old, renderers}} {
		if err := tc.e.a.SetLaunchPick(tc.g.ID, pickEntry("dx12")); err != nil {
			t.Fatal(err)
		}
		if c := tc.e.a.GetLaunchChoices(tc.g); c.Choices == nil || len(c.Choices) != 0 {
			t.Errorf("%s: %+v, want nothing to ask", name, c)
		}
		dx12 := pickEntry("dx12")
		tc.g.LaunchPick = &dx12
		if cmd := preview(t, tc.e, tc.g); strings.Contains(cmd, "--renderer") {
			t.Errorf("%s: a choice was sent: %s", name, cmd)
		}
	}
	if calls := echoCalls(t, old.a); calls["game.launchSpec"] == 0 || calls["game.launchChoices"] != 0 {
		t.Errorf("a 1.27 plugin was sent %v", calls)
	}
}

// The saved entry is started as long as the store lists it, even when it is the
// only one left and there is nothing to ask any more.
func TestLaunchChoiceTheLastEntryLeft(t *testing.T) {
	for left, want := range map[string]types.LaunchPick{"dx12": pickEntry("dx12"), "vulkan": pickDefault} {
		e := choicesEnv(t, map[string]string{"ECHO_CHOICES": left})
		g := e.install(t, "renderers", "Echo Renderers")
		if err := e.a.SetLaunchPick(g.ID, pickEntry("dx12")); err != nil {
			t.Fatal(err)
		}
		if c := e.a.GetLaunchChoices(g); len(c.Choices) != 0 || c.Pick != want {
			t.Errorf("only %s left: %+v, want nothing to ask and %+v", left, c, want)
		}
		if cmd := preview(t, e, g); strings.Contains(cmd, "--renderer=dx12") != (left == "dx12") {
			t.Errorf("only %s left: %s", left, cmd)
		}
	}
}

// Play asks the store once: the launch, and a preview, go by the pick they are
// handed. Only a launch without one (an invite's Join) reads the list itself.
func TestLaunchChoicesAskedOncePerPlay(t *testing.T) {
	e := choicesEnv(t, map[string]string{"ECHO_GAME_SECONDS": "0"})
	g := e.install(t, "renderers", "Echo Renderers")
	if err := e.a.SetLaunchPick(g.ID, pickEntry("dx12")); err != nil {
		t.Fatal(err)
	}
	c := e.a.GetLaunchChoices(g)
	picked := g
	picked.LaunchPick = &c.Pick
	if out := play(t, e, picked); !strings.Contains(out, "--renderer=dx12") {
		t.Fatalf("the game didn't start with the saved entry:\n%s", out)
	}
	preview(t, e, picked)
	if n := echoCalls(t, e.a)["game.launchChoices"]; n != 1 {
		t.Errorf("Play and a preview asked the store %d times, want once", n)
	}
	preview(t, e, g)
	if n := echoCalls(t, e.a)["game.launchChoices"]; n != 2 {
		t.Errorf("a launch without a pick of its own: %d calls, want one more", n)
	}
}

// A store that stalls holds Play up for the limit, once, and the saved entry is
// started all the same.
func TestLaunchChoicesStalledStore(t *testing.T) {
	limit := launchChoicesTimeout
	launchChoicesTimeout = 150 * time.Millisecond
	t.Cleanup(func() { launchChoicesTimeout = limit })
	e := choicesEnv(t, map[string]string{"ECHO_CHOICES_DELAY_MS": "5000"})
	g := e.install(t, "renderers", "Echo Renderers")
	if err := e.a.SetLaunchPick(g.ID, pickEntry("dx12")); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	c := e.a.GetLaunchChoices(g)
	g.LaunchPick = &c.Pick
	cmd := preview(t, e, g)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Play waited %s for a stalled store", took)
	}
	if len(c.Choices) != 0 || !strings.Contains(cmd, "--renderer=dx12") {
		t.Errorf("%+v, %s; want nothing to ask and the saved entry", c, cmd)
	}
}

// A store that can't list its entries right now doesn't keep the game from
// starting, and the remembered pick still counts.
func TestLaunchChoicesUnavailable(t *testing.T) {
	e := choicesEnv(t, map[string]string{"ECHO_UNAVAILABLE": "game.launchChoices"})
	g := e.install(t, "renderers", "Echo Renderers")
	if c := e.a.GetLaunchChoices(g); len(c.Choices) != 0 {
		t.Fatalf("unavailable: %+v", c)
	}
	if err := e.a.SetLaunchPick(g.ID, pickEntry("dx12")); err != nil {
		t.Fatal(err)
	}
	if cmd := preview(t, e, g); !strings.Contains(cmd, "--renderer=dx12") {
		t.Fatalf("the remembered pick was dropped: %s", cmd)
	}
}

// During a library refresh Play is refused (client.readingLibrary): the store
// isn't asked for its entries and nothing is asked of the user first, so no
// pick is chosen, or saved, for a launch that won't start. The saved pick
// stays as it is.
func TestLaunchChoicesDuringARefresh(t *testing.T) {
	e := choicesEnv(t, nil)
	g := e.install(t, "renderers", "Echo Renderers")
	if err := e.a.SetLaunchPick(g.ID, pickEntry("dx12")); err != nil {
		t.Fatal(err)
	}
	e.a.clientRunMu.Lock()
	if e.a.clientRunSource == nil {
		e.a.clientRunSource = map[string]clientRunTarget{}
	}
	e.a.clientRunSource["refresh"] = clientRunTarget{source: g.Source, kind: kindRefresh}
	e.a.clientRunMu.Unlock()
	if c := e.a.GetLaunchChoices(g); len(c.Choices) != 0 || c.Pick != pickEntry("dx12") {
		t.Fatalf("during a refresh: %+v, want nothing to ask and the saved pick", c)
	}
	if n := echoCalls(t, e.a)["game.launchChoices"]; n != 0 {
		t.Errorf("the store was asked %d times during a refresh", n)
	}
}
