package main

import (
	"fmt"
	"slices"
)

// Launch choices (protocol 1.28): "renderers" has three launch entries, the
// first of them echo's default, and every other game one. A chosen entry shows
// in the launch as --renderer=<id>, which the game's script prints; without a
// choice, or with one echo doesn't list, the launch is what it always was.

type launchChoice struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
}

var rendererChoices = []launchChoice{
	{ID: "dx11", Label: "Echo Renderers", Detail: "DirectX 11"},
	{ID: "dx12", Label: "Echo Renderers (DX12)", Detail: "DirectX 12"},
	{ID: "vulkan", Label: "Echo Renderers (Vulkan)", Detail: "Vulkan"},
}

func choicesOf(id string) []launchChoice {
	if id == "renderers" {
		return rendererChoices
	}
	return []launchChoice{{ID: "default", Label: games[id].title}}
}

func launchChoices(p params) (any, error) {
	if p.ID == "" {
		return nil, &rpcError{Code: -32602, Message: "invalid params: id is required"}
	}
	if _, ok := games[p.ID]; !ok {
		return nil, fmt.Errorf("unknown game %q", p.ID)
	}
	list := choicesOf(p.ID)
	return map[string]any{"choices": list, "default": list[0].ID}, nil
}

// choiceArg is the argument that starts the chosen entry, "" for the default
// launch.
func choiceArg(p params) string {
	list := choicesOf(p.ID)
	if len(list) < 2 || !slices.ContainsFunc(list, func(c launchChoice) bool { return c.ID == p.Choice }) {
		return ""
	}
	return "--renderer=" + p.Choice
}
