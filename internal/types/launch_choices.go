package types

// MaxLaunchChoiceID bounds a launch entry's id: it comes from a plugin, and
// ends up in settings.json and in later launch requests.
const MaxLaunchChoiceID = 256

// LaunchChoice is one of a game's launch entries (protocol 1.28).
type LaunchChoice struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
}

// LaunchChoices are the launch entries the user can pick from, the store's
// default first. A game with zero or one entry has none: nothing to ask.
type LaunchChoices struct {
	Choices []LaunchChoice `json:"choices"`
	Default string         `json:"default,omitempty"`
	// Picked is the remembered entry, "" when there is none or when the store
	// no longer lists it (the store's default then applies).
	Picked string `json:"picked,omitempty"`
	// Ask says Play asks first: there is a choice, and nothing is remembered.
	Ask bool `json:"ask,omitempty"`
}
