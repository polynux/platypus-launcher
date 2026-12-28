package main

import "testing"

func TestLaunchChoicesAllFilteredOut(t *testing.T) {
	t.Setenv("ECHO_CHOICES", "none")
	got, err := launchChoices(params{ID: "renderers"})
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[string]any)
	if list, ok := m["choices"].([]launchChoice); !ok || len(list) != 0 {
		t.Fatalf("choices %#v, want an empty list", m["choices"])
	}
	if _, ok := m["default"]; ok {
		t.Fatalf("default %v, want none", m["default"])
	}
}
