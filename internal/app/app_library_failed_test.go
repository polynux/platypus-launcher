package app

import (
	"errors"
	"testing"

	"platypus/internal/apperr"
	"platypus/internal/types"
)

// A library that can't be read says so in the UI's language, and one that
// says itself what to do (approve the plugin again) keeps that sentence.
func TestAnUnreadLibraryKeepsItsOwnReason(t *testing.T) {
	e := backupsEnv(t)
	game := types.Game{ID: "p.echo.tiny", Source: "echo", Store: "echo", StoreAppID: "tiny", Title: "Tiny"}
	for _, c := range []struct {
		err  error
		want string
	}{
		{errors.New("connection reset"), "versions.libraryFailed"},
		{apperr.New("plugin.changed", "plugin echo changed", map[string]string{"id": "echo"}), "plugin.changed"},
	} {
		e.a.library.set("echo", nil, c.err)
		if _, err := e.a.currentFolder(game); apperr.CodeOf(err) != c.want {
			t.Errorf("folder of the game: %v, want %s", err, c.want)
		}
		if _, err := e.a.libraryCopy(game); apperr.CodeOf(err) != c.want {
			t.Errorf("copy of the game: %v, want %s", err, c.want)
		}
		// The library's own warning says a coded reason in the UI's language too.
		w := sourceWarning("echo", c.err)
		if coded := apperr.CodeOf(c.err); (w.Notice != nil) != (coded != "") || coded != "" && (w.Notice.Code != coded || w.Notice.Params["id"] != "echo") {
			t.Errorf("warning for %v: notice %+v", c.err, w.Notice)
		}
	}
}
