// Settings layouts (issue #117): the built-in arrangement parses clean in
// the Atlas category order, and a layout that leaves a section out gets it
// back in the main region, with a warning.
package themes

import (
	"strings"
	"testing"
)

// Every settings section is required: leaving one out warns and restores it
// in the main region, so every section stays reachable.
func TestParseSettingsLayoutRestoresSection(t *testing.T) {
	src := `
<layout view="settings" catalog="1.2">
  <region name="main">
    <block name="language" />
  </region>
</layout>`
	layout, warnings := parseLayout("settings", []byte(src))
	restored := false
	for _, w := range warnings {
		if strings.Contains(w, "notices") && strings.Contains(w, "required") {
			restored = true
		}
	}
	if !restored {
		t.Fatalf("warnings = %v, want the required-block warning for notices", warnings)
	}
	if layout == nil {
		t.Fatal("layout is nil, want the notices block restored")
	}
	found := false
	for _, region := range layout.Regions {
		if region.Name != "main" {
			continue
		}
		for _, node := range region.Nodes {
			if node.Block == "notices" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("layout = %+v, want the notices block restored in main", layout)
	}
}
