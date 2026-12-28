package main

import (
	"reflect"
	"testing"

	"platypus/internal/steam"
)

func TestLaunchEntries(t *testing.T) {
	kv, err := steam.ParseKV(`"config" { "installdir" "Game" "launch" {
		"10" { "executable" "editor.exe" "type" "editor" }
		"2" { "executable" "bin\\game.exe" "arguments" "-dx12 +name \"a b\"" "workingdir" "bin" "description" "Play (DX12)" "type" "option1"
			"config" { "oslist" "windows" "osarch" "64" "betakey" "beta" "ownsdlc" "100" } }
		"0" { "executable" "game.exe" }
		"1" { "description" "no executable" }
		"junk" { "executable" "x.exe" }
	} }`)
	if err != nil {
		t.Fatal(err)
	}
	want := []launchEntry{
		{ID: "0", Executable: "game.exe"},
		{ID: "2", Executable: `bin\game.exe`, Arguments: `-dx12 +name "a b"`, WorkingDir: "bin", Description: "Play (DX12)",
			Type: "option1", OSList: "windows", OSArch: "64", BetaKey: "beta", OwnsDLC: "100"},
		{ID: "10", Executable: "editor.exe", Type: "editor"},
	}
	if got := launchEntries(kv); !reflect.DeepEqual(got, want) {
		t.Fatalf("launchEntries = %+v\nwant %+v", got, want)
	}
	if got := launchEntries(&steam.KV{}); got == nil || len(got) != 0 {
		t.Fatalf("an app without entries: %#v, want an empty list", got)
	}
}
