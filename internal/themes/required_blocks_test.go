package themes

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"platypus/internal/types"
)

// The required blocks of every view, straight from the catalog. Flipping a
// block back to hideable must fail here, not just in the generated docs.
func TestRequiredBlocksPerView(t *testing.T) {
	got := map[string][]string{}
	for _, e := range Catalog {
		if view, name, ok := splitBlockEntry(e.Entry); ok && e.Kind == "block" && e.Required {
			got[view] = append(got[view], name)
		}
	}
	want := map[string][]string{
		"downloads":      {"finished", "header", "queue"},
		"fixes":          {"cards"},
		"game":           {"actions", "back", "outside"},
		"library":        {"warnings"},
		"library-header": {"warnings"},
		"plugins":        {"store"},
		"runners":        {"available", "default", "installed"},
		"settings":       {"appearance", "artwork", "backups", "chat", "cleanup", "cloud", "folders", "gameinfo", "language", "notices", "prefixes", "ratings", "theme", "tray"},
	}
	for view := range layoutViews() {
		slices.Sort(got[view])
		if !slices.Equal(got[view], want[view]) {
			t.Errorf("view %s: required = %v, want %v", view, got[view], want[view])
		}
	}
}

// A layout that leaves a required block out still gets it, in its built-in
// region, with a warning: what it holds stays reachable in every theme.
func TestEveryRequiredBlockIsRestored(t *testing.T) {
	for _, e := range Catalog {
		if e.Kind != "block" || !e.Required {
			continue
		}
		view, name, _ := splitBlockEntry(e.Entry)
		for _, regions := range []string{"", fmt.Sprintf(`<region name=%q></region>`, e.Region)} {
			layout, warnings := parseLayout(view, []byte(fmt.Sprintf(`<layout view=%q>%s</layout>`, view, regions)))
			if !strings.Contains(strings.Join(warnings, "\n"), fmt.Sprintf("leaves out required block %q", name)) {
				t.Errorf("%s: warnings = %v, want the required-block warning", e.Entry, warnings)
			}
			if layout == nil || !slices.ContainsFunc(layout.Regions, func(r types.ThemeLayoutRegion) bool {
				return r.Name == e.Region && slices.ContainsFunc(r.Nodes, func(n types.ThemeLayoutNode) bool { return n.Block == name })
			}) {
				t.Errorf("%s: layout = %+v, want the block in %s", e.Entry, layout, e.Region)
			}
		}
	}
}
