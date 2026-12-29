package types

import "fmt"

// MaxLaunchChoiceID bounds a launch entry's id: it comes from a plugin, and
// ends up in settings.json and in later launch requests.
const MaxLaunchChoiceID = 256

// LaunchChoice is one of a game's launch entries (protocol 1.28).
type LaunchChoice struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
}

// The kinds of LaunchPick.
const (
	LaunchPickAsk     = "ask"     // Play asks which entry to start
	LaunchPickDefault = "default" // the store's default, without asking
	LaunchPickEntry   = "entry"   // the entry ID names
)

// LaunchPick is what Play does with a game that has several launch entries.
// The kind keeps the store's default apart from any id a store may use.
type LaunchPick struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"` // LaunchPickEntry only
}

// Validate says why a pick isn't one: only an entry has an id, and it needs one.
func (p LaunchPick) Validate() error {
	switch p.Kind {
	case LaunchPickAsk, LaunchPickDefault:
		if p.ID == "" {
			return nil
		}
	case LaunchPickEntry:
		if p.ID != "" && len(p.ID) <= MaxLaunchChoiceID {
			return nil
		}
	}
	return fmt.Errorf("a launch pick is %q, %q, or %q with an id of at most %d characters; got %q with an id of %d",
		LaunchPickAsk, LaunchPickDefault, LaunchPickEntry, MaxLaunchChoiceID, p.Kind, len(p.ID))
}

// LaunchJoin is a game invite's raw join fragment (protocol 1.24): Kind
// "connect" (a +connect/+invite command line) or "lobby" (a Steam lobby id).
type LaunchJoin struct {
	Kind    string `json:"kind"`
	Connect string `json:"connect,omitempty"`
	LobbyID string `json:"lobbyId,omitempty"`
}

// LaunchChoices are the launch entries the user can pick from. A game with
// zero or one entry has none: nothing to ask.
type LaunchChoices struct {
	Choices []LaunchChoice `json:"choices"`
	// Default is the entry a launch without a choice starts, listed first; ""
	// when it starts none of them.
	Default string `json:"default,omitempty"`
	// Pick is what Play does now. A saved entry the store no longer lists reads
	// as the store's default, which is what then starts.
	Pick LaunchPick `json:"pick"`
}
