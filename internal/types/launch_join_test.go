package types

import (
	"encoding/json"
	"strings"
	"testing"
)

// A launch's join is another user's data: it never leaves the core in the
// game's JSON, which plugins are sent (runner.wrap, crash hints, …).
func TestGameJSONLeavesTheJoinOut(t *testing.T) {
	g := Game{ID: "g", Title: "Game", Join: &LaunchJoin{Kind: "connect", Connect: "+connect 192.0.2.1:27015", LobbyID: "1099511627776"}}
	data, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"192.0.2.1", "1099511627776", "join"} {
		if strings.Contains(string(data), leak) {
			t.Errorf("game JSON %s carries %q", data, leak)
		}
	}
}
