package main

import "strings"

// baseName is a Windows path's file name, in lower case.
func baseName(path string) string { return strings.ToLower(path[strings.LastIndexAny(path, `\/`)+1:]) }

// isClient says whether a program is the client itself, the one whose main
// window stays hidden: its web process has windows of the same class.
func isClient(path string) bool { return baseName(path) == "upc.exe" }

// isClientLeftover says whether a program still running once the client exited
// may open the client's window again (its updater, itself again): one from
// Ubisoft's folders that is neither a game, nor the client's web or service
// process, nor this helper (self), which is installed next to the client.
func isClientLeftover(path, self string) bool {
	path = strings.ToLower(path)
	if !strings.Contains(path, `\ubisoft\`) || strings.Contains(path, `\games\`) {
		return false
	}
	switch baseName(path) {
	case baseName(self), "uplaywebcore.exe", "uplayservice.exe":
		return false
	}
	return true
}
