package plugins

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Version is a protocol version, major.minor. A minor bump is additive only
// (new methods, optional fields, capabilities, error codes); a major bump may
// break. See "Versioning and compatibility" in docs/plugins/protocol.md.
type Version struct{ Major, Minor int }

// ParseVersion reads "major.minor".
func ParseVersion(s string) (Version, error) {
	maj, min, ok := strings.Cut(s, ".")
	a, errA := strconv.ParseUint(maj, 10, 16)
	b, errB := strconv.ParseUint(min, 10, 16)
	if !ok || errA != nil || errB != nil || strconv.FormatUint(a, 10) != maj || strconv.FormatUint(b, 10) != min {
		return Version{}, fmt.Errorf("version %q must look like 1.0 (major.minor)", s)
	}
	return Version{int(a), int(b)}, nil
}

func (v Version) String() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

// Less orders by major, then minor.
func (v Version) Less(o Version) bool {
	return v.Major < o.Major || (v.Major == o.Major && v.Minor < o.Minor)
}

// VersionSet is the protocol versions a plugin speaks: an explicit list
// (["1.0", "1.2"]) or an inclusive range ({"min": "1.0", "max": "1.3"}; a
// missing max is open-ended).
type VersionSet struct {
	List     []Version
	Min, Max *Version
}

// Contains reports whether the plugin speaks v.
func (s VersionSet) Contains(v Version) bool {
	if s.Min == nil && s.Max == nil {
		for _, x := range s.List {
			if x == v {
				return true
			}
		}
		return false
	}
	// A half-open range stays inside its bound's major: {"min":"1.0"} means
	// "1.0 and later 1.x", never a breaking 2.0.
	if s.Max == nil && v.Major != s.Min.Major {
		return false
	}
	if s.Min == nil && v.Major != s.Max.Major {
		return false
	}
	return (s.Min == nil || !v.Less(*s.Min)) && (s.Max == nil || !s.Max.Less(v))
}

func (s VersionSet) empty() bool { return s.Min == nil && s.Max == nil && len(s.List) == 0 }

// Highest is the newest version the set names, and false when a range has no
// upper bound.
func (s VersionSet) Highest() (Version, bool) {
	if s.Min != nil || s.Max != nil {
		if s.Max == nil {
			return Version{}, false
		}
		return *s.Max, true
	}
	var top Version
	for _, x := range s.List {
		if top.Less(x) {
			top = x
		}
	}
	return top, len(s.List) > 0
}

func (s VersionSet) String() string {
	switch {
	case s.Min != nil || s.Max != nil:
		lo, hi := "any", "any"
		if s.Min != nil {
			lo = s.Min.String()
		}
		if s.Max != nil {
			hi = s.Max.String()
		}
		return lo + "–" + hi
	default:
		parts := make([]string, len(s.List))
		for i, x := range s.List {
			parts[i] = x.String()
		}
		return strings.Join(parts, ", ")
	}
}

func (s *VersionSet) UnmarshalJSON(data []byte) error {
	*s = VersionSet{}
	var list []string
	if err := json.Unmarshal(data, &list); err == nil {
		if len(list) == 0 {
			return errors.New("versions is empty")
		}
		for _, str := range list {
			v, err := ParseVersion(str)
			if err != nil {
				return err
			}
			s.List = append(s.List, v)
		}
		return nil
	}
	var rng struct {
		Min string `json:"min"`
		Max string `json:"max"`
	}
	if err := json.Unmarshal(data, &rng); err != nil {
		return errors.New(`versions must be a list like ["1.0", "1.1"] or a range like {"min": "1.0", "max": "1.3"}`)
	}
	if rng.Min == "" && rng.Max == "" {
		return errors.New("a versions range needs min, max or both")
	}
	if rng.Min != "" {
		v, err := ParseVersion(rng.Min)
		if err != nil {
			return err
		}
		s.Min = &v
	}
	if rng.Max != "" {
		v, err := ParseVersion(rng.Max)
		if err != nil {
			return err
		}
		s.Max = &v
	}
	if s.Min != nil && s.Max != nil && s.Max.Less(*s.Min) {
		return fmt.Errorf("versions range %s–%s is empty", s.Min, s.Max)
	}
	return nil
}

// SupportedProtocols are the protocol versions this Platypus speaks, oldest
// first. The first entry is the oldest major kept alive; Platypus keeps
// supporting the previous major for a deprecation period after a new one.
//
// 1.2 adds cloud saves; 1.3 adds versions; 1.4 adds verify and move (and
// game.relocated); 1.5 adds install options and DLC; 1.6 adds social
// (friends and own status); 1.7 adds achievements, playtime and redeem; 1.8
// adds family and plugin settings; 1.9 adds chat with friends (needs social);
// 1.10 adds the compat fields of game.details (Steam AppID hint, platforms,
// DRM facts); 1.11 adds terms to accept before an install, and the DLC kinds
// 1.11 adds terms to accept before an install, and the DLC kinds
// and copy exclusions of family copies; 1.12 adds the media and richer facts
// of game.details (sanitized description HTML, website/store URLs, languages,
// controller support, requirements, age rating, tags, videos); 1.13 adds the
// unread snapshot of chat (chat.unreadCounts); 1.14 adds the user's locale
// (initialize {locale}, the locale.changed notification); 1.15 adds offline
// launches (LibraryGame.offline/cloudSync, the local-art capability,
// gameIdPrefix, the executable param of game.launchSpec, optional requires).
// 1.16 adds a store's per-game status and notes hints (LibraryGame.status/
// userNotes, a suggestion the user's own value always wins); 1.17 adds
// batched compatibility facts, runner and save-context capabilities, and
// LibraryGame.clientLaunch; 1.18 adds game.clientStatus and the split ratings
// and protection state of compat.lookup; 1.19 adds the game's news links to
// game.details; 1.20 adds the wine-client launch delegate (a store client in
// a Platypus-managed Wine prefix) and the client.setup job that installs it;
// 1.21 adds the optional downloadLimit param of game.install and game.update
// (issue #207); 1.22 adds the workshop capability (workshop.list,
// workshop.sync); 1.23 adds the clientRun answer of game.install, game.update
// and game.uninstall (the core runs a client command in the pinned prefix as
// part of the plugin's job); 1.24 adds game invites (the social.invite
// notification, the join fields of Friend.game, and the invites of
// social.state); 1.25 adds the client.openSpec method (open a wine-client
// client by itself, so the user can sign in from the plugin card); 1.26 adds
// isolated client runs (the isolation of a wine-client launch, clientRun or
// client.openSpec: a private user and network namespace) and the page bridge
// over the client's DevTools (the client.bridge* notifications); 1.27 adds
// library refreshes through the store's client (the client.refreshSpec method,
// library.list's refreshedAt, the clientRefresh feature of library); 1.28 adds
// launch choices (the game.launchChoices method, the choice param of
// game.launchSpec); 1.29 adds the clientRun answer of game.verify, and sends
// the job.cancel of a clientRun job before the core stops the client.
var SupportedProtocols = []Version{{1, 0}, {1, 1}, {1, 2}, {1, 3}, {1, 4}, {1, 5}, {1, 6}, {1, 7}, {1, 8}, {1, 9}, {1, 10}, {1, 11}, {1, 12}, {1, 13}, {1, 14}, {1, 15}, {1, 16}, {1, 17}, {1, 18}, {1, 19}, {1, 20}, {1, 21}, {1, 22}, {1, 23}, {1, 24}, {1, 25}, {1, 26}, {1, 27}, {1, 28}, {1, 29}}

// InviteVersion is the first protocol revision with game invites: a plugin
// below it sends no social.invite and no join fields.
var InviteVersion = Version{1, 24}

var ClientStatusVersion = Version{1, 18}

// WineClientVersion is the first protocol revision with the wine-client
// launch delegate and the client.setup job (a store client in a
// Platypus-managed Wine prefix, issue #191). Platypus sends neither to a
// plugin that settled on an older revision.
var WineClientVersion = Version{1, 20}

// DownloadLimitVersion is the first protocol revision whose game.install and
// game.update accept downloadLimit, the global speed cap in bytes per second
// (issue #207). A plugin below it downloads at its own pace.
var DownloadLimitVersion = Version{1, 21}

// ClientRunVersion is the first protocol revision whose game.install,
// game.update and game.uninstall may answer a clientRun command for the core
// to run in the pinned client prefix (issue #212). An older plugin's
// clientRun answer is rejected.
var ClientRunVersion = Version{1, 23}

// SigninVersion is the first protocol revision with the signin clientStatus
// state (the client is up and waits for the user, issue #213).
var SigninVersion = Version{1, 23}

// ClientOpenVersion is the first protocol revision with the client.openSpec
// method (open a wine-client store by itself, so the user can sign in from
// the plugin card). An older plugin has no standalone client to open.
var ClientOpenVersion = Version{1, 25}

// IsolationVersion is the first protocol revision whose client specs (the
// wine-client launch, clientRun and client.openSpec) may ask for an isolated
// run, and whose plugins drive the client's page bridge (issue #217). An
// older plugin's isolation is refused: the client never runs on the host
// network with a spec the plugin didn't negotiate.
var IsolationVersion = Version{1, 26}

// RefreshVersion is the first protocol revision with library refreshes: a
// plugin whose library only its store's client can read asks for a run of it
// (client.refreshSpec). An older plugin is never sent it.
var RefreshVersion = Version{1, 27}

// LaunchChoicesVersion is the first protocol revision with launch choices: a
// plugin lists a game's launch entries (game.launchChoices) and
// game.launchSpec names the one the user picked (choice). An older plugin is
// sent neither and starts the store's default.
var LaunchChoicesVersion = Version{1, 28}

// ClientVerifyVersion is the first protocol revision whose game.verify may
// answer a clientRun command, like game.install (issue #10). An older
// plugin's is refused.
var ClientVerifyVersion = Version{1, 29}

// CancelFirstVersion is the first protocol revision whose job.cancel reaches
// the plugin before the core stops the job's clientRun command, so the plugin
// can pause the client's work and quit it (issue #10). An older plugin hears
// of it once the command is stopped.
var CancelFirstVersion = Version{1, 29}

// Negotiate picks the highest version both sides speak.
func Negotiate(offered VersionSet, supported []Version) (Version, bool) {
	var best Version
	found := false
	for _, v := range supported {
		if offered.Contains(v) && (!found || best.Less(v)) {
			best, found = v, true
		}
	}
	return best, found
}
