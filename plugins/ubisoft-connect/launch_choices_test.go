package main_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"platypus/internal/plugins"
	"platypus/internal/plugtest"
)

// Launch choices (protocol 1.28): the client's own launch entries of a game
// (myExecutableList), kept with its library.

func choices(t *testing.T, sess *plugtest.Session, app string) plugins.LaunchChoices {
	t.Helper()
	var c plugins.LaunchChoices
	call(t, sess, "game.launchChoices", map[string]any{"id": app}, &c)
	return c
}

// plantKept writes the library kept for prefix, as the plugin would.
func plantKept(t *testing.T, sess *plugtest.Session, prefix, games string) {
	t.Helper()
	if err := os.WriteFile(keptFile(sess), []byte(`{"prefix":`+mustJSON(t, prefix)+`,"refreshedAt":1,"games":[`+games+`]}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A run keeps the entries' names, the plugin lists them by index, and a
// launch sends the picked one; one the client doesn't list starts the first.
func TestStage1LaunchChoice(t *testing.T) {
	for _, tc := range []struct {
		choice string
		want   float64
	}{{"3", 3}, {"9", 2}, {"", 2}} {
		t.Run("choice "+tc.choice, func(t *testing.T) {
			sess, fc, prefix := stage1Start(t, nil)
			fc.manual()
			encryptCaches(t, sess, prefix)
			fc.login("r1", "")
			fc.waitSend("QueryGetConnectGameStateInfo")
			fc.event("r1", "QueryResultGetConnectGameStateInfo", gameStates)
			fc.waitSend("MessageShutdown")
			fc.state("r1", "closed", "")

			got := choices(t, sess, "111")
			if want := []plugins.LaunchChoice{{ID: "2", Label: "Prince of Persia Sands of Time"}, {ID: "3", Label: "Safe mode"}}; !slices.Equal(got.Choices, want) || got.Default != "2" {
				t.Fatalf("game.launchChoices = %+v, want %+v and the first as the default, which the hidden client starts", got, want)
			}
			if got := choices(t, sess, "635"); got.Choices == nil || len(got.Choices) != 0 {
				t.Errorf("a game with no executables listed: %+v", got)
			}

			params := map[string]any{"id": "111", "preview": false}
			if tc.choice != "" {
				params["choice"] = tc.choice
			}
			call(t, sess, "game.launchSpec", params, nil)
			fc.login("r2", "")
			if play := fc.waitSend("MessagePlayGame"); play.Payload["myExeIndex"] != tc.want {
				t.Errorf("MessagePlayGame myExeIndex = %v, want %v", play.Payload["myExeIndex"], tc.want)
			}
			fc.state("r2", "closed", "")
		})
	}
}

// A library kept before 0.7.0 has indexes without names: it still reads, and
// lists nothing to pick from.
func TestKeptLibraryWithoutNames(t *testing.T) {
	sess, fc, prefix := stage1Start(t, nil)
	encryptCaches(t, sess, prefix)
	plantKept(t, sess, prefix, `{"id":"111","title":"PoP","state":3,"installDir":"C:\\Games\\PoP","exeIndexes":[2,3]}`)
	if got := choices(t, sess, "111"); len(got.Choices) != 0 {
		t.Fatalf("game.launchChoices = %+v, want none without names", got)
	}
	call(t, sess, "game.launchSpec", map[string]any{"id": "111", "preview": false}, nil)
	fc.login("r1", "")
	if play := fc.waitSend("MessagePlayGame"); play.Payload["myExeIndex"] != 2.0 {
		t.Errorf("MessagePlayGame myExeIndex = %v, want the old file's first index, 2", play.Payload["myExeIndex"])
	}
	fc.state("r1", "closed", "")
}

// The visible client gets the picked entry in its launch URL, and the game is
// found by that entry's executable.
func TestVisibleLaunchChoice(t *testing.T) {
	sess := suite(nil).Start(t)
	prefix := filepath.Join(t.TempDir(), "client")
	yaml := "version: 2.0\nroot:\n  name: \"Black Flag\"\n" +
		"  start_game:\n    online:\n      executables:\n" +
		"        - path:\n            relative: \"AC4BFSP.exe\"\n          working_directory:\n            append: bin\n" +
		"        - path:\n            relative: bin\\AC4BFMP.exe\n" +
		"        - path:\n            relative: upc.exe\n" +
		"    offline:\n      executables:\n" +
		"        - path:\n            relative: \"Offline.exe\"\n"
	plantCaches(t, prefix, [][]byte{configRecord(565, 0, yaml)}, 565)
	plantInstalls(t, prefix, map[string]string{"565": `C:\Ubisoft\AC4`})
	call(t, sess, "client.setup", map[string]any{"prefix": prefix, "jobId": ""}, nil)
	const blackFlag = `{"id":"565","title":"Black Flag","state":3,"exes":[{"index":0,"name":"Singleplayer"},{"index":1,"name":"Multiplayer"},{"index":2},{"index":3,"name":"Benchmark"}]}`
	plantKept(t, sess, prefix, blackFlag)
	if got := choices(t, sess, "565"); len(got.Choices) != 4 || got.Choices[2].Label != "Black Flag" || got.Default != "0" {
		t.Errorf("game.launchChoices = %+v, want four, the nameless one under the game's title, and the first as the default", got)
	}
	// The visible client starts index 0 without a pick, wherever it is listed.
	plantKept(t, sess, prefix, `{"id":"1","title":"A","state":3,"exes":[{"index":3,"name":"Benchmark"},{"index":0,"name":"Game"}]},`+
		`{"id":"2","title":"B","state":3,"exes":[{"index":2,"name":"Game"},{"index":3,"name":"Safe mode"}]}`)
	if a, b := choices(t, sess, "1"), choices(t, sess, "2"); a.Default != "0" || b.Default != "" || len(b.Choices) != 2 {
		t.Errorf("defaults %q and %q (%+v), want index 0, and none where it isn't listed", a.Default, b.Default, b)
	}
	plantKept(t, sess, prefix, blackFlag)
	for choice, want := range map[string][2]string{
		"":  {"uplay://launch/565/0", "AC4BFSP.exe"},
		"0": {"uplay://launch/565/0", "AC4BFSP.exe"},
		"1": {"uplay://launch/565/1", "AC4BFMP.exe"},
		"3": {"uplay://launch/565/3", "AC4BFSP.exe"}, // the catalogue names no fourth one
		"7": {"uplay://launch/565/0", "AC4BFSP.exe"},
	} {
		var spec plugins.LaunchSpec
		call(t, sess, "game.launchSpec", map[string]any{"id": "565", "prefix": prefix, "preview": true, "choice": choice}, &spec)
		if !slices.Equal(spec.Args, []string{want[0]}) || spec.Find == nil || !slices.Equal(spec.Find.Cmdline, []string{want[1]}) {
			t.Errorf("choice %q: %+v (find %+v), want %v", choice, spec.Args, spec.Find, want)
		}
	}
	// Never the client itself: stopping the game would stop it.
	wantCode(t, sess, "game.launchSpec", map[string]any{"id": "565", "prefix": prefix, "choice": "2"}, -32000)
}
