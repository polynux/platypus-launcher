package main

import "testing"

const clientDir = `C:\Program Files (x86)\Ubisoft\Ubisoft Game Launcher\`

func TestIsClient(t *testing.T) {
	for path, want := range map[string]bool{
		clientDir + "upc.exe":                true,
		clientDir + "UPC.EXE":                true,
		"C:/Ubisoft/upc.exe":                 true,
		"upc.exe":                            true,
		clientDir + "UplayWebCore.exe":       false,
		clientDir + `games\Game\Game.exe`:    false,
		clientDir + `games\upc.exe\Game.exe`: false,
		clientDir + "notupc.exe":             false,
		`C:\windows\system32\explorer.exe`:   false,
		"":                                   false, // a process that can't be read
		// Games keep their windows, wherever they are installed.
		clientDir + `games\upc\Launcher.exe`: false,
		`D:\Games\Prince of Persia\POP.EXE`:  false,
	} {
		if got := isClient(path); got != want {
			t.Errorf("isClient(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestIsClientLeftover(t *testing.T) {
	const self = clientDir + "platypus-hide.exe"
	for path, want := range map[string]bool{
		clientDir + "upc.exe":            true, // restarted itself
		clientDir + "UbisoftConnect.exe": true,
		`C:\ProgramData\Ubisoft\Ubisoft Game Launcher\patch\13459\patcher.exe`: true,
		clientDir + "UplayWebCore.exe":                                         false,
		clientDir + "UplayService.exe":                                         false,
		clientDir + "Platypus-Hide.exe":                                        false, // another run of the helper
		clientDir + `games\Game\Game.exe`:                                      false,
		`C:\windows\system32\services.exe`:                                     false,
		"":                                                                     false,
	} {
		if got := isClientLeftover(path, self); got != want {
			t.Errorf("isClientLeftover(%q) = %v, want %v", path, got, want)
		}
	}
}
