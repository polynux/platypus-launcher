package main

import (
	"sort"
	"strconv"

	"platypus/internal/steam"
)

// launchEntry is one of the app's launch entries, as PICS app info lists them
// under config/launch/<id>. All of them go to the plugin as they are: which
// ones apply depends on what is installed.
type launchEntry struct {
	ID          string `json:"id"`
	Executable  string `json:"executable"`
	Arguments   string `json:"arguments,omitempty"`
	WorkingDir  string `json:"workingdir,omitempty"`
	Description string `json:"description,omitempty"`
	Type        string `json:"type,omitempty"`
	OSList      string `json:"oslist,omitempty"`
	OSArch      string `json:"osarch,omitempty"`
	BetaKey     string `json:"betakey,omitempty"`
	OwnsDLC     string `json:"ownsdlc,omitempty"`
}

// launchEntries reads the app's launch entries in Steam's order, the number
// each is listed under. An app without any answers an empty list.
func launchEntries(kv *steam.KV) []launchEntry {
	out := []launchEntry{}
	list := kv.Get("config", "launch")
	if list == nil {
		return out
	}
	num := map[string]int{}
	for id, e := range list.Children {
		n, err := strconv.Atoi(id)
		if err != nil || e.String("executable") == "" {
			continue
		}
		num[id] = n
		out = append(out, launchEntry{ID: id, Executable: e.String("executable"), Arguments: e.String("arguments"),
			WorkingDir: e.String("workingdir"), Description: e.String("description"), Type: e.String("type"),
			OSList: e.String("config", "oslist"), OSArch: e.String("config", "osarch"),
			BetaKey: e.String("config", "betakey"), OwnsDLC: e.String("config", "ownsdlc")})
	}
	sort.Slice(out, func(i, j int) bool { return num[out[i].ID] < num[out[j].ID] })
	return out
}
