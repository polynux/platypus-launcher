package settings

import (
	"path/filepath"
	"strings"
	"testing"

	"platypus/internal/types"
)

func TestLaunchChoiceIsRememberedPerGame(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetLaunchChoice("p.echo.renderers", "dx12"); err != nil {
		t.Fatal(err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.LaunchChoice("p.echo.renderers"); got != "dx12" {
		t.Fatalf("after a restart: %q, want dx12", got)
	}
	if got := again.LaunchChoice("p.echo.tiny"); got != "" {
		t.Fatalf("another game has %q", got)
	}
	if err := again.SetLaunchChoice("p.echo.renderers", ""); err != nil {
		t.Fatal(err)
	}
	if got := again.LaunchChoice("p.echo.renderers"); got != "" {
		t.Fatalf("after forgetting it: %q", got)
	}
	if err := again.SetLaunchChoice("", "dx12"); err == nil {
		t.Error("a choice for no game was saved")
	}
	if err := again.SetLaunchChoice("p.echo.renderers", strings.Repeat("x", types.MaxLaunchChoiceID+1)); err == nil {
		t.Error("an endless id was saved")
	}
}
