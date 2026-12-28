package stores

import (
	"fmt"
	"reflect"
	"testing"

	"platypus/internal/plugins"
	"platypus/internal/types"
)

func TestNormalizeChoices(t *testing.T) {
	a, b := plugins.LaunchChoice{ID: "a", Label: "A", Detail: "64-bit"}, plugins.LaunchChoice{ID: "b", Label: " B "}
	outA, outB := types.LaunchChoice{ID: "a", Label: "A", Detail: "64-bit"}, types.LaunchChoice{ID: "b", Label: "B"}
	for name, tc := range map[string]struct {
		in   plugins.LaunchChoices
		want types.LaunchChoices
	}{
		"none":            {plugins.LaunchChoices{}, types.LaunchChoices{}},
		"one":             {plugins.LaunchChoices{Choices: []plugins.LaunchChoice{a}, Default: "a"}, types.LaunchChoices{Choices: []types.LaunchChoice{outA}, Default: "a"}},
		"one, twice":      {plugins.LaunchChoices{Choices: []plugins.LaunchChoice{a, a, {Label: "no id"}}}, types.LaunchChoices{Choices: []types.LaunchChoice{outA}}},
		"default first":   {plugins.LaunchChoices{Choices: []plugins.LaunchChoice{a, b}, Default: "b"}, types.LaunchChoices{Choices: []types.LaunchChoice{outB, outA}, Default: "b"}},
		"no default":      {plugins.LaunchChoices{Choices: []plugins.LaunchChoice{a, b}}, types.LaunchChoices{Choices: []types.LaunchChoice{outA, outB}}},
		"unknown default": {plugins.LaunchChoices{Choices: []plugins.LaunchChoice{a, b}, Default: "z"}, types.LaunchChoices{Choices: []types.LaunchChoice{outA, outB}}},
		"no label": {plugins.LaunchChoices{Choices: []plugins.LaunchChoice{a, {ID: "c"}}},
			types.LaunchChoices{Choices: []types.LaunchChoice{outA, {ID: "c", Label: "c"}}}},
	} {
		if got := normalizeChoices(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
	var many plugins.LaunchChoices
	for i := range 200 {
		many.Choices = append(many.Choices, plugins.LaunchChoice{ID: fmt.Sprint(i)})
	}
	if got := normalizeChoices(many); len(got.Choices) != maxLaunchChoices {
		t.Errorf("200 entries became %d", len(got.Choices))
	}
}

func TestEchoLaunchChoices(t *testing.T) {
	e := newEchoEnv(t)
	e.login(t)
	g := e.game(t, "renderers")
	c, err := e.store.LaunchChoices(e.ctx(t), g)
	if err != nil || len(c.Choices) != 3 || c.Default != "dx11" || c.Choices[1] != (types.LaunchChoice{ID: "dx12", Label: "Echo Renderers (DX12)", Detail: "DirectX 12"}) {
		t.Fatalf("renderers: %+v, %v", c, err)
	}
	g.Executable = "/usr/bin/true"
	if c, err := e.store.LaunchChoices(e.ctx(t), g); err != nil || len(c.Choices) != 0 {
		t.Errorf("a game with the user's own executable offers %+v, %v", c, err)
	}
	if c, err := e.store.LaunchChoices(e.ctx(t), e.game(t, "tiny")); err != nil || len(c.Choices) != 1 {
		t.Errorf("a game with one entry lists %+v, %v", c, err)
	}
}
