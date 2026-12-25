package themes

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"platypus/internal/types"
)

// The required blocks of every view and the region each comes back in,
// straight from the catalog. Flipping a block back to hideable, or moving it,
// must fail here, not just in the generated docs.
func TestRequiredBlocksPerView(t *testing.T) {
	got := map[string][]string{}
	for _, e := range Catalog {
		if view, name, ok := splitBlockEntry(e.Entry); ok && e.Kind == "block" && e.Required {
			got[view] = append(got[view], name+" in "+e.Region)
			slices.Sort(got[view])
		}
	}
	want := map[string][]string{
		"downloads":      {"finished in main", "header in top", "queue in main"},
		"fixes":          {"cards in main"},
		"game":           {"actions in hero", "back in hero", "outside in hero"},
		"library":        {"warnings in top"},
		"library-header": {"warnings in sub"},
		"plugins":        {"store in main"},
		"runners":        {"available in main", "default in main", "installed in main"},
		"settings":       {"appearance in main", "artwork in main", "backups in main", "chat in main", "cleanup in main", "cloud in main", "folders in main", "gameinfo in main", "language in main", "notices in main", "prefixes in main", "ratings in main", "theme in main", "tray in main"},
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("required blocks = %v, want %v", got, want)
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
