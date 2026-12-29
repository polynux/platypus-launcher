package types

import "encoding/json"

type StoreType string

const (
	StoreSteam   StoreType = "steam"
	StoreEpic    StoreType = "epic"
	StoreGOG     StoreType = "gog"
	StoreUbisoft StoreType = "ubisoft"
	StoreCustom  StoreType = "custom"
)

type ProtonVersion struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsSystem  bool   `json:"is_system"`
	IsCustom  bool   `json:"is_custom"`
	IsDefault bool   `json:"is_default"`
	// SizeBytes is the runner's size on disk, 0 when unknown (issue #142).
	SizeBytes int64 `json:"size_bytes,omitempty"`
}

// AvailableRunner is one installable GE-Proton release (issue #142).
type AvailableRunner struct {
	Tag         string `json:"tag"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	ChecksumURL string `json:"checksum_url,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
}

// RunnerRemoveCheck is what CheckRemoveRunner answers (issue #142): the
// runner's size and the games still using it.
type RunnerRemoveCheck struct {
	ID        string   `json:"id"`
	SizeBytes int64    `json:"size_bytes,omitempty"`
	UsedBy    []string `json:"used_by,omitempty"`
	Removable bool     `json:"removable"`
}

type GameSettings struct {
	RunnerID        string            `json:"runner_id"`        // e.g. "Proton - Experimental", "wine-system"
	WinePrefix      string            `json:"wine_prefix"`      // Custom wine prefix path
	LaunchArguments string            `json:"launch_arguments"` // -novid -fullscreen
	EnvVars         map[string]string `json:"env_vars"`         // e.g. PROTON_ENABLE_NVAPI=1
	UseGameMode     bool              `json:"use_gamemode"`     // gamemoderun
	UseMangoHud     bool              `json:"use_mangohud"`     // mangohud
	UseGamescope    bool              `json:"use_gamescope"`    // gamescope wrapper
	GamescopeW      int               `json:"gamescope_w"`      // gamescope width
	GamescopeH      int               `json:"gamescope_h"`      // gamescope height
	GamescopeR      int               `json:"gamescope_r"`      // gamescope refresh rate
	GamescopeArgs   string            `json:"gamescope_args"`   // e.g. -f --adaptive-sync
	EACRuntime      bool              `json:"eac_runtime"`      // EasyAntiCheat runtime binding
	BattlEyeRuntime bool              `json:"battleye_runtime"` // BattlEye runtime binding
	WorkingDir      string            `json:"working_dir"`
	// RunMode is how a sideloaded game runs (issue #47): "" or "auto" means
	// the detected value (ELF/shebang/AppImage = native, MZ/.msi/.bat/.lnk =
	// Wine), "native" forces a Linux run, "wine" forces Wine/Proton.
	RunMode string `json:"run_mode,omitempty"`
}

type GameFixInfo struct {
	Source       string            `json:"source"`        // "lutris", "protondb", "community"
	Tier         string            `json:"tier"`          // "platinum", "gold", "silver", "bronze", "borked"
	Description  string            `json:"description"`   // Brief note
	Winetricks   []string          `json:"winetricks"`    // e.g. ["vcrun2019", "corefonts"]
	DLLOverrides map[string]string `json:"dll_overrides"` // e.g. {"dxgi": "n,b"}
	LaunchArgs   string            `json:"launch_args"`   // Recommended launch options
}

// Sources that aren't store plugins. Any other Game.Source is a plugin id.
const (
	SourceSteam  = "steam"
	SourceCustom = "custom"
)

// DetectResult is how a sideloaded executable would run by default
// (issue #47): content detection, before the per-game run_mode override.
type DetectResult struct {
	Native bool   `json:"native"`
	Kind   string `json:"kind"`
}

type Game struct {
	ID string `json:"id"`
	// Source is where the game comes from: "steam", "custom" or a store
	// plugin id. Store is the storefront for display, and several sources may
	// share one (a plugin can serve Steam games too).
	Source      string       `json:"source"`
	Store       StoreType    `json:"store"`
	StoreAppID  string       `json:"store_app_id"`
	Title       string       `json:"title"`
	CoverURL    string       `json:"cover_url"`
	BannerURL   string       `json:"banner_url"`
	HeroURL     string       `json:"hero_url"`
	InstallDir  string       `json:"install_dir"`
	Executable  string       `json:"executable"`
	IsInstalled bool         `json:"is_installed"`
	Settings    GameSettings `json:"settings"`
	// ReleaseYear is the year the game came out, 0 when unknown. Sideloaded
	// games carry what the user set; store games only what the library
	// already knows without extra lookups.
	ReleaseYear int `json:"release_year,omitempty"`
	// SettingsExtra carries saved per-game settings keys the backend
	// doesn't model (UI-only controls like sync_mode), so
	// sideloaded games don't lose them in the emitted library (CORE-9).
	SettingsExtra map[string]any `json:"settings_extra,omitempty"`
	FixInfo       *GameFixInfo   `json:"fix_info,omitempty"`
	CompatBadges  []CompatBadge  `json:"compat_badges,omitempty"`
	LastPlayed    int64          `json:"last_played_at,omitempty"` // unix seconds
	// AddedAt is when the game first appeared in the library (issue #151):
	// unix ms, 0 when unknown (a library from before it was recorded).
	AddedAt int64 `json:"added_at,omitempty"`
	// PlaytimeMin is the playtime shown and sorted by: max(local, store) for
	// a plugin game with a playtime report (playtime capability, protocol 1.7),
	// else the local value. The two parts ride along for the tooltip.
	PlaytimeMin int `json:"playtime_minutes,omitempty"`
	// PlaytimeLocalMin is nil when Platypus has no local record (plugin games);
	// PlaytimeStoreMin is nil without a store report, and 0 is a real report.
	PlaytimeLocalMin *int   `json:"playtime_local_minutes,omitempty"`
	PlaytimeStoreMin *int   `json:"playtime_store_minutes,omitempty"`
	SizeBytes        int64  `json:"size_bytes,omitempty"` // installed size, if known
	Version          string `json:"version,omitempty"`
	// Plugin games only.
	UpdateAvailable bool   `json:"update_available,omitempty"`
	Installable     bool   `json:"installable,omitempty"`    // Platypus can install it through the plugin
	Note            string `json:"note,omitempty"`           // e.g. "Needs the EA app"
	OutsideFolder   bool   `json:"outside_folder,omitempty"` // installed outside the folders Platypus lets the plugin launch from
	// CanAllowFolder says the core would let the user allow this game's
	// folder (issue #173): set only on outside-folder games AllowFolder
	// would accept. The UI offers "Allow this folder" off this flag instead
	// of duplicating the core's folder guards.
	CanAllowFolder bool `json:"can_allow_folder,omitempty"`
	// CanAllowFolderReason is why the folder can never be allowed (issue
	// #173): "root", "home" or "system". Empty when CanAllowFolder is set or
	// the game needs no allow.
	CanAllowFolderReason string `json:"can_allow_folder_reason,omitempty"`
	// Native marks plugin games with a Linux build: they run without Proton,
	// so the runner pick and Proton-only settings don't apply to them.
	Native bool `json:"native,omitempty"`
	// StoreMissing marks games whose store was uninstalled (issue #161): the
	// files stay on disk and installed games stay launchable where possible.
	StoreMissing bool `json:"store_missing,omitempty"`
	// ClientLaunch says the store client must launch the game and owns its compatibility data.
	ClientLaunch bool `json:"client_launch,omitempty"`
	// Offline says whether the game launches without a network (protocol
	// 1.15, issue #44): "ok", "network" or "unknown" ("" means unknown,
	// the pre-1.15 default). The core never disables Play because of it.
	Offline string `json:"offline,omitempty"`
	// HasSaveConflict says the cloud layer knows saves changed on both sides
	// for this game (issue #144): the Needs attention list shows it until it
	// is resolved. Set when the library is assembled, from this session's
	// last cloud status; old snapshots load with it unset.
	HasSaveConflict bool `json:"has_save_conflict,omitempty"`
	// PrefixDamaged says the game's Wine prefix looks broken (issue #144): an
	// existing prefix without a Windows side (a failed creation or a failed
	// winetricks run left it so), or a missing prefix for a game that ran
	// before. Set when the library is assembled; old snapshots load unset.
	PrefixDamaged bool `json:"prefix_damaged,omitempty"`
	// CloudSync says the store itself syncs this game's saves (protocol
	// 1.15, issue #44). gameHasCloudSync uses it for plugin games.
	CloudSync bool `json:"cloud_sync,omitempty"`
	// Features are the plugin capabilities on offer for this game (names from
	// the plugin capability registry): the plugin's per-game list, or every
	// capability the plugin offers when it gave none. Never omitted for plugin
	// games, so an empty list ("nothing") differs from null (Steam, sideloaded:
	// not capability-driven).
	Features []string `json:"features"`
	// LaunchPick is what this one launch goes by among the game's launch
	// entries (protocol 1.28): Play sets it on the game it launches. Nil means
	// the saved pick.
	LaunchPick *LaunchPick `json:"launch_pick,omitempty"`
	// Join is the invite this one launch joins. The core sets it from the
	// launch call; it is another user's data, so no plugin is sent it.
	Join *LaunchJoin `json:"-"`
	// Pinned is the version the user holds the game at (the `versions`
	// capability): its update prompt is off and updates install this.
	Pinned *VersionPin `json:"pinned,omitempty"`
	// Status is where the user stands with the game (issue #51): "backlog",
	// "playing", "finished" or "abandoned", "" for none. It is the user's
	// own, never the store's.
	Status string `json:"status,omitempty"`
	// UserNotes are the user's own notes on the game, plain text. They are
	// not Note: that is the store's install note ("Needs the EA app").
	UserNotes string `json:"user_notes,omitempty"`
	// StoreStatus/StoreNotes are the store's status and notes suggestions
	// (protocol 1.16, issue #51), carried to applyGameStatus and kept off
	// the wire: the UI sees the merged Status/UserNotes above.
	StoreStatus string `json:"-"`
	StoreNotes  string `json:"-"`
	// SharedBy is the family member who lends the game (the `family`
	// capability). Nil for the user's own games.
	SharedBy *SharedBy `json:"shared_by,omitempty"`
	// Copies are the family copies of a borrowed game, when they differ
	// (protocol 1.8). PreferredCopy is the owner id the user chose, "" for
	// the store's default (SharedBy).
	Copies        []GameCopy `json:"copies,omitempty"`
	PreferredCopy string     `json:"preferred_copy,omitempty"`
	// CopyCompare sets the borrowed game's copies against the baseline copy
	// (nil with fewer than two copies). Computed by core, see stores/copydiff.go.
	CopyCompare *CopyComparison `json:"copy_compare,omitempty"`
	// What the user changed about the game's look (Platypus's own customization,
	// never the plugin's): StoreTitle is the title the store gave when Title is
	// the user's, SortTitle orders the library, the *URL fields are the user's
	// images and Customized names every part that is theirs (title, sort_title
	// and the kinds of art). Plugins only ever see StoreTitle.
	StoreTitle    string   `json:"store_title,omitempty"`
	SortTitle     string   `json:"sort_title,omitempty"`
	LogoURL       string   `json:"logo_url,omitempty"`
	IconURL       string   `json:"icon_url,omitempty"`
	BackgroundURL string   `json:"background_url,omitempty"`
	Customized    []string `json:"customized,omitempty"`
}

// OriginalTitle is the title the store gave the game: what a plugin is sent
// and what the user's own title replaces.
func (g Game) OriginalTitle() string {
	if g.StoreTitle != "" {
		return g.StoreTitle
	}
	return g.Title
}

// Customization is the user's look for one game, as the editor shows it: the
// title and sort title they set, and the address of each image they set.
type Customization struct {
	Title     string            `json:"title"`
	SortTitle string            `json:"sort_title"`
	Art       map[string]string `json:"art"`
	// ArtSource remembers where the art came from when Platypus found it
	// online (issues #36, art fallbacks), e.g. "steam:12345", "gog:1308320804"
	// or "lutris:rivage", with ArtSourceName the store name for the
	// attribution line. Empty when the art is the store's own or picked by
	// hand.
	ArtSource     string `json:"art_source,omitempty"`
	ArtSourceName string `json:"art_source_name,omitempty"`
}

// ArtCandidate is one online art search hit (issues #36, art fallbacks):
// art the user can apply to a sideloaded game. Source names where the art
// comes from: "steam", "gog" or "lutris" (Lutris mirrors IGDB covers). ID is
// the source's id: the Steam app id as a string, the GOG product id, or the
// Lutris slug. AppID keeps the Steam app id for backward compatibility (0
// for non-Steam hits). Year is the release year when known.
type ArtCandidate struct {
	Source   string `json:"source"`
	ID       string `json:"id"`
	AppID    int    `json:"app_id"`
	Name     string `json:"name"`
	Year     int    `json:"year,omitempty"`
	ThumbURL string `json:"thumb_url"`
}

// Library is the merged library. A source that fails to list (a plugin that
// is logged out or crashed) adds a warning instead of failing the scan.
type Library struct {
	Games    []Game          `json:"games"`
	Warnings []SourceWarning `json:"warnings"`
}

type SourceWarning struct {
	Source    string `json:"source"`
	Message   string `json:"message"`
	NeedsAuth bool   `json:"needs_auth,omitempty"`
	// Unavailable marks a source that answered "unavailable right now"
	// (plugin error -32002): not a login problem, worth trying again later.
	Unavailable bool `json:"unavailable,omitempty"`
	// Stale marks games served from the last good listing or the on-disk
	// snapshot while the source failed (issue #44): the library survives
	// an offline restart.
	Stale bool `json:"stale,omitempty"`
	// Refreshing says the source's client is reading its library right now
	// (protocol 1.27): no failure, the games follow.
	Refreshing bool `json:"refreshing,omitempty"`
	// Notice is Message in a translatable form, when the core wrote it.
	Notice *Notice `json:"notice,omitempty"`
}

// StorePlugin is a discovered plugin as the Plugins view shows it. Kind is
// "store" (a program, needs approval) or "data" (JSON only, always on).
type StorePlugin struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	Version     string              `json:"version"`
	Author      string              `json:"author"`
	Description string              `json:"description"`
	Store       string              `json:"store"`
	Kind        string              `json:"kind,omitempty"`
	Status      string              `json:"status"` // see plugins.Status
	Problem     string              `json:"problem,omitempty"`
	Missing     []PluginRequirement `json:"missing"`
	Requires    []PluginRequirement `json:"requires"`
	// Capabilities is what the plugin offers right now: its last
	// initialize's answer, or the declared list until it has run. UI
	// surfaces test this, through the UI's capability helper.
	Capabilities []string `json:"capabilities"`
	// Declared is the manifest's list: the promise the user approved.
	Declared []string `json:"declared"`
	// Offers lists every declared capability with its state and depth flags,
	// for the Plugins view.
	Offers []PluginCapability `json:"offers"`
	// Needs are the capabilities Platypus must know for the plugin to run.
	Needs []string `json:"needs"`
	// Warnings are things that don't stop the plugin, e.g. capabilities this
	// Platypus ignores because it doesn't know them.
	Warnings []string `json:"warnings"`
	// Initialized is true once the plugin has answered initialize in this
	// session; Protocol is the negotiated version ("1.1").
	Initialized bool   `json:"initialized"`
	Protocol    string `json:"protocol,omitempty"`
	// ProtocolVersions and Transport are what the manifest declares.
	ProtocolVersions string   `json:"protocol_versions,omitempty"`
	Transport        string   `json:"transport,omitempty"`
	Dir              string   `json:"dir"`
	Exec             string   `json:"exec"`
	Hash             string   `json:"hash"`
	Network          []string `json:"network"`
	Read             []string `json:"read"`
	Write            []string `json:"write"`
	Running          bool     `json:"running"`
	// GaveUp is true when the plugin crashed MaxCrashes times in a row: it
	// fails fast until retried. The Plugins view offers a Retry action.
	GaveUp bool `json:"gave_up,omitempty"`
	// Bundled marks a first-party plugin (see plugins.BundledPluginIDs): it
	// can't be uninstalled or replaced from a zip, only disabled.
	Bundled bool `json:"bundled,omitempty"`
	// Where its games install: the Games folder subfolder, or the user's override.
	InstallFolder        string   `json:"install_folder"`
	DefaultInstallFolder string   `json:"default_install_folder"`
	ExtraFolders         []string `json:"extra_folders"` // other folders the user allowed launching from
	// IconURL is the address the UI draws the plugin's logo from ("" when it
	// has none): a locally served file from the plugin folder, never the
	// network. The sidebar Sources and the Plugins view show it, with a
	// monogram tile as fallback.
	IconURL string `json:"icon_url,omitempty"`
	// StorefrontURL is the store's official website the launcher embeds
	// (issue #17), "" when the plugin declares none. StorefrontDomains are
	// the plain hostnames it belongs to (checkout may wander outside them).
	StorefrontURL     string   `json:"storefront_url,omitempty"`
	StorefrontDomains []string `json:"storefront_domains,omitempty"`
}

// ClientState is what the plugin card shows for a wine-client store
// (protocol 1.25): whether its client is set up and what holds it. The UI
// calls App.ClientState per store plugin; the setup job rides along so the
// card shows its progress without reading the whole queue.
type ClientState struct {
	Supported     bool `json:"supported"`
	SetUp         bool `json:"setUp"`
	Running       bool `json:"running"`
	SetupJob      *Job `json:"setupJob"`
	ClientRunBusy bool `json:"clientRunBusy"`
	// CanRefresh: the plugin reads its library through runs of the client,
	// and RefreshClientLibrary starts one (protocol 1.27). Refreshing says
	// one runs; Refresh is that, or why the last one failed.
	CanRefresh bool    `json:"canRefresh"`
	Refreshing bool    `json:"refreshing"`
	Refresh    *Notice `json:"refresh"`
}

// PluginCapability is one declared capability as the Plugins view shows it.
type PluginCapability struct {
	Name string `json:"name"`
	// On: the plugin offers it right now (see StorePlugin.Capabilities).
	On bool `json:"on"`
	// Known: this Platypus has it in its registry; unknown names are ignored.
	Known bool `json:"known"`
	// Orchestrated: core has code that uses it. Known but not orchestrated
	// capabilities are recognised and not used yet.
	Orchestrated bool `json:"orchestrated"`
	// Features are the plugin's depth flags for the capability.
	Features map[string]bool `json:"features"`
}

type PluginRequirement struct {
	Bin  string `json:"bin"`
	Hint string `json:"hint"`
}

// PluginInstallResult is what InstallPluginZip answers (issues #147): the
// installed plugin, or a replace question when the id is already installed.
// NeedsConfirm means nothing was written: the UI asks ("replace vX with vY?")
// and calls again with confirmReplace.
type PluginInstallResult struct {
	ID             string `json:"id"`
	Version        string `json:"version"`
	Replaced       bool   `json:"replaced,omitempty"`
	NeedsConfirm   bool   `json:"needsConfirm,omitempty"`
	CurrentVersion string `json:"currentVersion,omitempty"`
	NewVersion     string `json:"newVersion,omitempty"`
}

// AuthStatus is a plugin's login state.
type AuthStatus struct {
	LoggedIn bool   `json:"loggedIn"`
	User     string `json:"user,omitempty"`
	// QR carries the current QR login code as block-art text while a QR
	// login is pending, so the dialog can redraw it when Steam refreshes it.
	QR string `json:"qr,omitempty"`
}

// AuthEvent reports a plugin's login state after a background refresh found
// it changed (issue #28): the Plugins view asked once, shows the cached
// state, and updates when this arrives on the "auth" event.
type AuthEvent struct {
	Plugin string     `json:"plugin"`
	Status AuthStatus `json:"status"`
}

// AuthPrompt is what the login dialog shows: a page to open, if any, a QR
// code to scan, if any, then the fields to fill in. QR holds the code as
// block-art text ("\u2588" = dark module, two chars per module, one row per
// module) for the dialog to draw as square modules.
type AuthPrompt struct {
	URL          string      `json:"url,omitempty"`
	Instructions string      `json:"instructions,omitempty"`
	QR           string      `json:"qr,omitempty"` // QR code as block-art text
	Fields       []AuthField `json:"fields"`
}

type AuthField struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Secret      bool   `json:"secret,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
}

// LauncherSettings are Platypus-wide settings, persisted in settings.json.
type LauncherSettings struct {
	GamesFolder        string `json:"games_folder"` // store plugins install into <GamesFolder>/<plugin>
	DefaultGamesFolder string `json:"default_games_folder"`
	// CancelCleanupDays is how long a canceled download's partial data is
	// kept before Platypus deletes it; 0 deletes it right away.
	CancelCleanupDays int `json:"cancel_cleanup_days"`
	// DownloadLimit is the global download speed cap in bytes per second
	// (issue #207); 0 means unlimited.
	DownloadLimit int64 `json:"download_limit"`
	// UpdateWindow is the daily window when queued updates may start (issue
	// #207). The times are local HH:MM; an end before the start crosses
	// midnight. Manual installs always start right away.
	UpdateWindowEnabled bool   `json:"update_window_enabled"`
	UpdateWindowStart   string `json:"update_window_start"`
	UpdateWindowEnd     string `json:"update_window_end"`
	// AutoUpdate is the "Automatic updates" switch (issue #209): update
	// installed games in the background, inside the window above. On until
	// the user switches it off.
	AutoUpdate bool `json:"auto_update"`
	// RatingsOnline is the "Fetch ratings online" switch (see compat.go).
	RatingsOnline bool `json:"ratings_online"`
	// ProtectionOnline is the "Fetch protection data online" switch (issue
	// #150): PCGamingWiki and AreWeAntiCheatYet, apart from ProtonDB ratings.
	ProtectionOnline bool `json:"protection_online"`
	// ClientNotices is the "Store client notices" switch (issue #149): what a
	// store's client is doing while it starts a game.
	ClientNotices bool `json:"client_notices"`
	// ArtworkOnline is the "Find artwork online" switch for sideloaded games
	// (issue #36): the background lookup after an add and on-demand search.
	ArtworkOnline bool `json:"artwork_online"`
	// GameInfoOnline is the "Find game info online" switch for sideloaded
	// games (issue #38): the on-demand description and details lookup.
	GameInfoOnline bool `json:"game_info_online"`
	// ChatDesktopNotify is the "Desktop notifications for chat" switch (issue
	// #12): a system notification for a new chat message when the window
	// isn't focused. In-app toasts are unaffected.
	ChatDesktopNotify bool `json:"chat_desktop_notify"`
	// PrefixesFolder is where Wine prefixes are created, one folder per
	// game (see runner.PrefixPath). Empty means the default below.
	PrefixesFolder string `json:"prefixes_folder"`
	// DefaultPrefixesFolder is <data>/prefixes, used when PrefixesFolder
	// is empty.
	DefaultPrefixesFolder string `json:"default_prefixes_folder"`
	// Language is the UI language the user picked (issue #39): "" means
	// System, resolved in the shell from the OS languages.
	Language string `json:"language"`
	// MinimizeToTray is the "Minimize to tray while a game runs" switch
	// (issue #49), off by default. The shell reads it and hides the window
	// to the tray while a game session runs.
	MinimizeToTray bool `json:"minimize_to_tray"`
	// Theme is the picked theme's id (issue #93): "" is the built-in default.
	Theme string `json:"theme"`
	// DefaultRunnerID is the runner "auto" resolves to (issue #146): "" means
	// the automatic pick, and so does one that is no longer installed.
	DefaultRunnerID string `json:"default_runner_id"`
	// GameTone is the game colour choice (issue #123, #134): "off", "accent"
	// or "whole". "" means accent. The theme's color.game-tone axis decides
	// how far it applies.
	GameTone string `json:"game_tone"`
	// ColorScheme is the colour scheme (issue #134): "dark", "light" or
	// "black". "" means dark. Only themes that declare [schemes.light] or
	// [schemes.black] offer another; the rest are dark only.
	ColorScheme string `json:"color_scheme"`
	// DefaultAccent is the custom default accent; empty follows the theme.
	DefaultAccent string `json:"default_accent"`
}

// ThemeInfo is one theme in the Settings picker (issue #93). Status is "ok"
// (can be picked), "newer" (needs a newer Platypus) or "invalid" (its
// theme.toml can't be used). Warnings list what was ignored or fell back.
// Source is the data plugin that carries the theme (issue #105); empty for
// the built-in themes.
type ThemeInfo struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Schema   int      `json:"schema"`
	Supports []string `json:"supports"`
	Status   string   `json:"status"`
	Warnings []string `json:"warnings"`
	Source   string   `json:"source,omitempty"`
}

// ThemeTokens is a theme's resolved tokens (issue #93): every token has a
// value, the built-in one where the theme's is missing or invalid. The UI sets
// them as CSS custom properties. Fonts maps a shipped family to its art URL
// (issue #105); empty for the built-ins, whose families come from @fontsource.
// Schemes holds the scheme token overrides (issue #134): "light" and "black"
// tables from theme.toml, validated like [tokens]; the dark scheme is Tokens.
type ThemeTokens struct {
	ID       string                       `json:"id"`
	Tokens   map[string]string            `json:"tokens"`
	Wash     []WashLayer                  `json:"wash"`
	Variants map[string]string            `json:"variants"`
	Fonts    map[string]string            `json:"fonts,omitempty"`
	Schemes  map[string]map[string]string `json:"schemes,omitempty"`
}

type ThemeCatalogEntry struct {
	Entry string             `json:"entry"`
	Since string             `json:"since"`
	Axes  []ThemeCatalogAxis `json:"axes"`
	// Kind is "block" or "region" for layout entries (issue #96); older
	// component and container entries leave it empty.
	Kind string `json:"kind,omitempty"`
	// Required marks a block the layout can't hide: a layout that leaves it
	// out still gets it, in Region, with a warning.
	Required bool   `json:"required,omitempty"`
	Region   string `json:"region,omitempty"`
	// Attrs lists the per-block layout attributes the catalog declares (e.g.
	// "limit" on the activity feed). Anything else is ignored with a warning.
	// Each attr is typed: "int" with a Min (and optional Max) or "enum"
	// with Values. The XSD and the core check both come from here (issue
	// #110).
	Attrs []ThemeCatalogAttr `json:"attrs,omitempty"`
}

// ThemeCatalogAttr is one declared block attribute (issue #110): an integer
// with a minimum (and optional maximum, 0 means no maximum) or an enum of
// allowed values.
type ThemeCatalogAttr struct {
	Name string `json:"name"`
	// Type is "int" or "enum".
	Type string `json:"type"`
	// Min is the minimum for int attributes.
	Min int `json:"min,omitempty"`
	// Max caps int attributes; 0 means no maximum.
	Max int `json:"max,omitempty"`
	// Values lists the allowed values for enum attributes.
	Values []string `json:"values,omitempty"`
}

// UnmarshalJSON accepts the current object shape and the pre-#110 string
// shape ("limit"), so the catalog guard can still read the old snapshot when
// checking compatibility. The catalog is unreleased (still 1.0), so the shape
// change needs no major bump: a bare name keeps its historic meaning (limit
// 1..50) only for reading old snapshots, never for new catalog entries.
func (a *ThemeCatalogAttr) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err == nil {
		a.Name = name
		if name == "limit" {
			a.Type = "int"
			a.Min = 1
			a.Max = 50
			return nil
		}
		a.Type = "int"
		return nil
	}
	type raw ThemeCatalogAttr
	var v raw
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*a = ThemeCatalogAttr(v)
	return nil
}

type ThemeCatalogAxis struct {
	Name    string   `json:"name"`
	Values  []string `json:"values"`
	Default string   `json:"default"`
	Since   string   `json:"since"`
	// Inherits names a broader axis ("dialog.presentation") whose value this
	// use-site axis takes when the theme doesn't set it, if it's one of Values.
	Inherits string `json:"inherits,omitempty"`
}

// WashLayer is one radial gradient of the background wash: where it sits,
// how big it is, its colour, and where it fades out. Image is an optional
// theme asset (issue #105): the art URL of a png, webp or svg inside the
// theme folder, drawn under the gradient. Empty for the built-ins.
type WashLayer struct {
	At    string `json:"at"`
	Size  string `json:"size"`
	Color string `json:"color"`
	Fade  string `json:"fade"`
	Image string `json:"image,omitempty"`
}

// ThemeLayout is a view's validated block layout (issue #96): the regions in
// the order the theme lists them, each with its blocks and rows. The UI maps
// the names onto the view's block components; the core resolves the built-in
// arrangement (issue #108) when the theme ships none, so a view with blocks
// always gets a layout and nil only means an unknown view.
type ThemeLayout struct {
	View    string              `json:"view"`
	Regions []ThemeLayoutRegion `json:"regions"`
}

// ThemeLayoutRegion is one named place in a view (e.g. "main", "side").
type ThemeLayoutRegion struct {
	Name  string            `json:"name"`
	Nodes []ThemeLayoutNode `json:"nodes"`
}

// ThemeLayoutNode is one block in a region, or one row grouping blocks
// side by side. Exactly one of Block and Row is set.
type ThemeLayoutNode struct {
	Block string            `json:"block,omitempty"`
	Attrs map[string]string `json:"attrs,omitempty"`
	Row   []ThemeLayoutNode `json:"row,omitempty"`
}

// Achievement is one Steam achievement. Unlocked/UnlockedAt are only known when
// the Steam client has cached the user's progress locally.
type Achievement struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Description   string  `json:"description"`
	Icon          string  `json:"icon"`
	Unlocked      bool    `json:"unlocked"`
	UnlockedAt    int64   `json:"unlocked_at"`    // unix seconds, 0 if locked/unknown
	GlobalPercent float64 `json:"global_percent"` // share of all players who have it
}

type Achievements struct {
	Total    int           `json:"total"`
	Unlocked int           `json:"unlocked"` // -1 when progress is unknown
	List     []Achievement `json:"list"`     // may be a subset of Total
}

// GameDetails is the on-demand data shown on the game page.
type GameDetails struct {
	Summary      string        `json:"summary"`
	Screenshots  []string      `json:"screenshots"`
	Genres       []string      `json:"genres"`
	Developers   []string      `json:"developers"`
	Publishers   []string      `json:"publishers"`
	ReleaseDate  string        `json:"release_date"`
	HeroURL      string        `json:"hero_url,omitempty"` // wide art, when the store has better than the library entry's
	Achievements *Achievements `json:"achievements"`
	// Compat facts from the plugin (protocol 1.10): the Steam AppID hint, the
	// store's platforms and DRM. Nil when the plugin says nothing.
	SteamAppID string   `json:"steam_app_id,omitempty"`
	Platforms  []string `json:"platforms,omitempty"`
	DRM        *DRM     `json:"drm,omitempty"`
	// Media and richer facts (protocol 1.12): sanitized HTML for the
	// description and requirements, links, languages, controller support,
	// age rating, tags and videos. The UI renders DescriptionHTML and
	// Requirements as markup; core sanitizes them (internal/sanitize) so
	// only the allowlist reaches the page.
	DescriptionHTML string `json:"description_html,omitempty"`
	Website         string `json:"website,omitempty"`
	StoreURL        string `json:"store_url,omitempty"`
	// InfoSource is the online source of a sideloaded game's details
	// (issue #38): "steam", "gog" or "lutris". Empty for store games and
	// for sideloaded games with no linked info. InfoSourceName is the
	// store name for the attribution line ("Steam", "GOG", "Lutris / IGDB").
	InfoSource     string `json:"info_source,omitempty"`
	InfoSourceName string `json:"info_source_name,omitempty"`
	// InfoStale marks details served from the cache while offline
	// (issue #44): the fetch was skipped, so the info may be out of date.
	InfoStale    bool              `json:"info_stale,omitempty"`
	Languages    []string          `json:"languages,omitempty"`
	Controller   string            `json:"controller,omitempty"` // "full" | "partial" | ""
	Requirements *GameRequirements `json:"requirements,omitempty"`
	AgeRating    string            `json:"age_rating,omitempty"`
	Tags         []string          `json:"tags,omitempty"`
	Videos       []GameVideo       `json:"videos,omitempty"`
	// News links (protocol 1.19): the game's own announcements, https only.
	News []GameNews `json:"news,omitempty"`
}

// GameNews is one of the game page's news links: the store's title for it and
// the https URL it opens.
type GameNews struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Date  int64  `json:"date,omitempty"` // unix seconds, 0 when the store has none
}

// GameRequirements are the store's system requirements, sanitized HTML or
// plain text, as the game page's min/recommended tabs show them.
type GameRequirements struct {
	Minimum     string `json:"minimum,omitempty"`
	Recommended string `json:"recommended,omitempty"`
}

// GameVideo is one trailer or clip of the game page's media strip.
type GameVideo struct {
	URL       string `json:"url"`
	Thumbnail string `json:"thumbnail,omitempty"`
	Title     string `json:"title,omitempty"`
	MIME      string `json:"mime,omitempty"`
}

// DRM is the store's protection facts for a game (see plugins.DRM).
type DRM struct {
	DRMFree        *bool  `json:"drm_free,omitempty"`
	OnlineRequired *bool  `json:"online_required,omitempty"`
	Launcher       string `json:"launcher,omitempty"`
	DenuvoLikely   *bool  `json:"denuvo_likely,omitempty"`
	Notes          string `json:"notes,omitempty"`
}

// Tweak is a launch setting Platypus suggests for every game, based on the
// detected hardware and session, independent of the ProtonDB tier.
type Tweak struct {
	ID       string            `json:"id"`
	Title    string            `json:"title"`
	Reason   string            `json:"reason"`
	Kind     string            `json:"kind"` // "recommended" | "troubleshoot"
	Env      map[string]string `json:"env"`
	Wrappers []string          `json:"wrappers,omitempty"` // "gamemode", "mangohud"
}

// SessionEvent is emitted on the "session" core event when a launched game
// changes state.
type SessionEvent struct {
	GameID       string        `json:"game_id"`
	State        string        `json:"state"` // "starting" | "running" | "stopping" | "stopped" | "failed"
	PID          int           `json:"pid,omitempty"`
	Message      string        `json:"message,omitempty"`
	ClientStatus *ClientStatus `json:"client_status,omitempty"`
	// Code and Params translate a Message the core wrote (see Notice);
	// empty for a plugin's or client's own words.
	Code   string            `json:"code,omitempty"`
	Params map[string]string `json:"params,omitempty"`
	// CanForce, while "stopping", offers a forced stop: the polite one takes
	// its time and the game is still there. The game gone, it is withdrawn.
	CanForce bool `json:"can_force,omitempty"`
}

// Notice is a sentence the core tells the user that isn't an error, in a
// translatable form like internal/apperr's errors: Message is the English
// text (logs, older shells), Code names it in the UI's errors catalog and
// Params carries its values. Make a coded one with NewNotice.
type Notice struct {
	Message string            `json:"message"`
	Code    string            `json:"code,omitempty"`
	Params  map[string]string `json:"params,omitempty"`
	// Then is a second sentence said with this one; Message holds both in
	// English already.
	Then *Notice `json:"then,omitempty"`
}

// NewNotice makes a coded notice. The code is written out here, at the call:
// "bun run i18n:check" reads it, and fails when a catalog lacks it.
func NewNotice(code, message string, params map[string]string) Notice {
	return Notice{Message: message, Code: code, Params: params}
}

// With says then after n, or n alone when then is empty.
func (n Notice) With(then Notice) Notice {
	if then.Message == "" {
		return n
	}
	n.Message += " · " + then.Message
	n.Then = &then
	return n
}

// ClientStatus describes work performed by a store client before the game starts.
type ClientStatus struct {
	State    string   `json:"state"`
	Label    string   `json:"label,omitempty"`
	Progress *float64 `json:"progress,omitempty"`
	Bytes    int64    `json:"bytes,omitempty"`
	Total    int64    `json:"total,omitempty"`
}

// NetState is what GetNetState returns (issue #44): whether the machine
// looks online, and when the current state began (unix seconds, 0 when the
// state never changed). The UI shows a small "Offline" indicator in the
// library toolbar while offline.
type NetState struct {
	Online bool  `json:"online"`
	Since  int64 `json:"since"`
}

// WorkshopItem is one subscribed Workshop item of a game (protocol 1.22):
// what the game page lists and what a sync writes to disk.
type WorkshopItem struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	PreviewURL string `json:"preview_url,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
	UpdatedAt  int64  `json:"updated_at,omitempty"` // unix seconds
	Installed  bool   `json:"installed"`
	// NeedsUpdate is the plugin's knowledge: an update was published after
	// the content it wrote. Never a guess.
	NeedsUpdate bool `json:"needs_update"`
	// PlacementKind and PlacementPath say where the plugin puts this game's
	// content (optional, protocol 1.22, issue #214). Empty for games with no
	// placement rule; the UI then shows its generic Workshop folder note.
	PlacementKind string `json:"placement_kind,omitempty"`
	PlacementPath string `json:"placement_path,omitempty"`
}

// Job is an install, update or uninstall run by a store plugin.
type Job struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"` // "install" | "update" | "uninstall"
	Source      string  `json:"source"`
	GameID      string  `json:"game_id"`       // Platypus's game id
	StoreGameID string  `json:"store_game_id"` // the plugin's game id
	Title       string  `json:"title"`
	State       string  `json:"state"` // "queued" | "running" | "paused" | "done" | "failed" | "canceled"
	InstallDir  string  `json:"install_dir,omitempty"`
	Phase       string  `json:"phase,omitempty"`
	Bytes       int64   `json:"bytes"`
	Total       int64   `json:"total"`
	Speed       float64 `json:"speed"`   // bytes per second
	Percent     float64 `json:"percent"` // 0-100, -1 when unknown
	Error       string  `json:"error,omitempty"`
	Attempts    int     `json:"attempts"`
	CreatedAt   int64   `json:"created_at"` // unix ms
	UpdatedAt   int64   `json:"updated_at"`
	// ErrorCode and ErrorParams translate an Error the core wrote
	// (internal/apperr); empty for a plugin's own message.
	ErrorCode   string            `json:"error_code,omitempty"`
	ErrorParams map[string]string `json:"error_params,omitempty"`
	// Starts counts the job's starts since Platypus started. Unlike
	// Attempts, a Retry or Resume never resets it: it tells one start of
	// the job from a later one.
	Starts int `json:"-"`
	// CanceledAt is when the user canceled the job (unix ms). Its partial
	// download is deleted CleanupAfter later; until then it can be resumed.
	CanceledAt int64 `json:"canceled_at,omitempty"`
	// CleanedAt is when the canceled job's leftovers were deleted, or
	// forgotten when the plugin can't delete them (unix ms; 0 = not yet).
	CleanedAt int64 `json:"cleaned_at,omitempty"`
	// Leftover says what may remain on disk after a cleanup the plugin
	// couldn't perform, or why the last cleanup attempt failed.
	Leftover string `json:"leftover,omitempty"`
	// LeftoverCode and LeftoverParams translate Leftover, like ErrorCode.
	LeftoverCode   string            `json:"leftover_code,omitempty"`
	LeftoverParams map[string]string `json:"leftover_params,omitempty"`
	// Target is the version the install or update asked for (the `versions`
	// capability). It names a channel or build and never carries a password.
	Target *VersionTarget `json:"target,omitempty"`
	// Repair says a verify job restores the damaged files it finds (the
	// second run, after the user agreed to it).
	Repair bool `json:"repair,omitempty"`
	// Destination is where a move takes the game (InstallDir is where it is).
	Destination string `json:"destination,omitempty"`
	// DeletePrefix and DeleteFiles say what a remove job deletes: the
	// sideloaded game's Wine prefix and/or its game files (issue #43). At
	// least one is set. AllowNoSaves lets the save gate pass when no known
	// save paths apply (a remove, or an uninstall after the user checked
	// "delete without a save backup", issue #42).
	DeletePrefix bool `json:"delete_prefix,omitempty"`
	DeleteFiles  bool `json:"delete_files,omitempty"`
	AllowNoSaves bool `json:"allow_no_saves,omitempty"`
	// Verify is what a verify job found, once it is done.
	Verify *VerifyReport `json:"verify,omitempty"`
	// Options are the install-option choices the install or update sends
	// (the `install-options` capability), kept with the job like Target.
	Options InstallOptions `json:"options,omitempty"`
	// Auto marks an update Platypus started by itself, not one the user
	// started. Only auto updates respect the update window (issue #207):
	// anything the user asked for starts right away. Automatic updates
	// (#209) queue these when the library reports one.
	Auto bool `json:"auto,omitempty"`
	// Confirmed says the user accepted the client.setup download prompt (the
	// `confirm` text of the installer's spec, protocol 1.20): only a
	// confirmed setup job runs its installer.
	Confirmed bool `json:"confirmed,omitempty"`
	// Terms is the licence the running job waits on (protocol 1.26
	// job.terms) until the user answers it (AnswerJobTerms).
	Terms []JobTerm `json:"terms,omitempty"`
	// Waiting is what a queued job waits for beside its turn, such as its
	// store's client reading the library (protocol 1.27). The queue sets it
	// on the lists it hands out; it is never saved.
	Waiting *Notice `json:"waiting,omitempty"`
}

// VerifyReport is what a game's files check found. Checked counts the files
// looked at; Damaged and Missing are the ones that were wrong or absent (in a
// repair run, what is still wrong afterwards); Repaired is what a repair run
// restored.
type VerifyReport struct {
	Checked  int `json:"checked"`
	Damaged  int `json:"damaged"`
	Missing  int `json:"missing"`
	Repaired int `json:"repaired"`
}

// MoveCheck is what a move would do, before it is queued: where the game ends
// up, what it needs and what the destination has free. PluginMoves says the
// plugin does the move itself (game.move) rather than Platypus.
type MoveCheck struct {
	To          string `json:"to"`
	NeedBytes   int64  `json:"need_bytes"`
	FreeBytes   int64  `json:"free_bytes"`
	PluginMoves bool   `json:"plugin_moves"`
}

// RemoveOptions are what a sideloaded game's removal deletes (issue #43):
// its Wine prefix and/or its game files. Neither means library only (no
// job). AllowNoSaves answers the save gate when no known save paths apply;
// CheckRemove ignores it.
type RemoveOptions struct {
	DeletePrefix bool `json:"delete_prefix"`
	DeleteFiles  bool `json:"delete_files"`
	AllowNoSaves bool `json:"allow_no_saves"`
}

// RemoveTarget is one folder a removal would delete: its kind ("prefix" or
// "files"), path and size, whether it is there, and whether it may go (with
// the reason when it may not). ReasonCode is the apperr code behind Reason,
// so the UI renders errors:<code>; ReasonParams carries its values.
type RemoveTarget struct {
	Kind         string            `json:"kind"`
	Path         string            `json:"path"`
	Bytes        int64             `json:"bytes"`
	Exists       bool              `json:"exists"`
	Allowed      bool              `json:"allowed"`
	Reason       string            `json:"reason,omitempty"`
	ReasonCode   string            `json:"reason_code,omitempty"`
	ReasonParams map[string]string `json:"reason_params,omitempty"`
}

// RemoveCheck is what removing a sideloaded game would do, before it is
// queued. Saves previews the save gate (issue #42): with no known save
// paths the UI asks for an explicit confirmation.
type RemoveCheck struct {
	Targets []RemoveTarget `json:"targets"`
	Saves   SaveGate       `json:"saves"`
}

// PrefixGame is one game using a Wine prefix (issue #52): its id and title.
type PrefixGame struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// PrefixShare is one Wine prefix and the games using it (issue #52): the
// picker lists these, and the remove dialog names the sharers.
type PrefixShare struct {
	Path  string       `json:"path"`
	Games []PrefixGame `json:"games"`
}

// PrefixPreset is a named template for a Wine prefix (issue #52): DLL
// overrides, winetricks verbs, environment variables, a Windows version and
// launch arguments. Applying one merges the env and DLL overrides into the
// game's settings (the game's own values always win) and records the rest
// as ordinary per-game settings; winetricks verbs and the Windows version
// are stored and shown, never executed.
type PrefixPreset struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Builtin marks the hardcoded read-only presets: they live in the
	// backend, not in settings.json, and can't be saved over or deleted.
	Builtin        bool              `json:"builtin"`
	DLLOverrides   map[string]string `json:"dll_overrides,omitempty"`   // e.g. {"xaudio2_7": "n,b"}
	Winetricks     []string          `json:"winetricks,omitempty"`      // e.g. ["d3dx9", "corefonts"]
	Env            map[string]string `json:"env,omitempty"`             // e.g. {"PROTON_ENABLE_NVAPI": "1"}
	WindowsVersion string            `json:"windows_version,omitempty"` // win7/win8/win81/win10/win11, "" means win10
	LaunchArgs     string            `json:"launch_args,omitempty"`     // e.g. "-novid"
}

// PrefixApplyResult is what applying a preset did (issue #52): the merged
// env vars and DLL overrides, the preset env keys the game's own values
// kept, and the recorded pending winetricks verbs and Windows version.
type PrefixApplyResult struct {
	Env            map[string]string `json:"env"`
	Overrides      string            `json:"overrides"`
	Skipped        []string          `json:"skipped"`
	Verbs          []string          `json:"verbs"`
	WindowsVersion string            `json:"windows_version"`
}

// PrefixResetResult is what resetting a Wine prefix did (issue #144): the
// fresh prefix path and, when something was there, where the old one was kept.
type PrefixResetResult struct {
	Prefix string `json:"prefix"`
	// Backup is where the old prefix was kept, "" when there was nothing there.
	Backup string `json:"backup,omitempty"`
}

// PrefixBackup is one prefix ResetPrefix kept next to the fresh one: the
// folder, the space it takes, and when it was moved aside (unix seconds, read
// from the folder's name).
type PrefixBackup struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	At    int64  `json:"at"`
}

// Relocation says core moved a game's folder: the folder the plugin reports
// (From) and where the game is now (To). It is kept until the plugin reports
// the new folder itself (game.relocated) or the game is moved again.
type Relocation struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// InstallLocation is a place the install dialog offers: Folder is the install
// folder the plugin is sent (games land in a folder of their own inside it).
// Kind is "default" (the store's install folder), "library" (inside one of the
// user's game folders; Root names it), "recent" (a folder picked by hand
// before) or "client" (no Folder: the store's client picks the place).
// FreeBytes is -1 when the disk can't be read.
type InstallLocation struct {
	Folder    string `json:"folder"`
	Kind      string `json:"kind"`
	Root      string `json:"root,omitempty"`
	FreeBytes int64  `json:"free_bytes"`
	Exists    bool   `json:"exists"`
}

// InstallFolderCheck is what Platypus found out about a folder the user picked
// to install into, before anything is queued.
type InstallFolderCheck struct {
	Folder    string `json:"folder"`
	FreeBytes int64  `json:"free_bytes"`
	Exists    bool   `json:"exists"`
}

// GameFolder is one of the user's library folders (Settings → Game folders).
type GameFolder struct {
	Path      string `json:"path"`
	IsDefault bool   `json:"is_default"`
	Exists    bool   `json:"exists"`
	FreeBytes int64  `json:"free_bytes"` // -1 when the disk can't be read
}

// DiskUsage is the snapshot behind the Storage view (issue #50): one entry
// per drive holding game folders, and every installed game by size. Scanning
// says a background pass is still measuring; GeneratedAt is unix seconds.
type DiskUsage struct {
	Drives      []DriveUsage `json:"drives"`
	Games       []GameSize   `json:"games"`
	Scanning    bool         `json:"scanning"`
	GeneratedAt int64        `json:"generated_at"`
}

// DriveUsage is one drive's share: what Platypus games use (GamesBytes, from
// the game files and prefixes measured separately), what else is on it
// (OtherBytes, derived from the filesystem totals, never scanned) and what
// is free. FsType and DeviceKind say what the drive is (issue #148); Label is
// the filesystem's own label, "" when it has none.
type DriveUsage struct {
	ID         string   `json:"id"`
	Mount      string   `json:"mount"`
	Folders    []string `json:"folders"`
	FsType     string   `json:"fs_type"`     // ext4, btrfs, nfs, "" when unknown
	DeviceKind string   `json:"device_kind"` // nvme, ssd, hdd, removable, network, "" when unknown
	Label      string   `json:"label,omitempty"`
	TotalBytes int64    `json:"total_bytes"` // -1 when the disk can't be read
	FreeBytes  int64    `json:"free_bytes"`  // -1 when the disk can't be read
	GamesBytes int64    `json:"games_bytes"`
	OtherBytes int64    `json:"other_bytes"`
}

// GameSize is one installed game's disk share. FromPlugin means the figure
// is what the store reported (no walk); Measured means Platypus walked the
// disk, which outranks the store. PrefixBytes is the Wine prefix measured
// separately (0 for native games).
type GameSize struct {
	GameID      string    `json:"game_id"`
	Title       string    `json:"title"`
	Source      string    `json:"source"`
	Store       StoreType `json:"store"`
	InstallDir  string    `json:"install_dir"`
	SizeBytes   int64     `json:"size_bytes"`
	PrefixBytes int64     `json:"prefix_bytes"`
	FromPlugin  bool      `json:"from_plugin"`
	Measured    bool      `json:"measured"`
}

// ActivityEvent is one row of the persisted activity feed (issues #145, #151):
// a finished session, a finished job, a cloud sync result, an achievement
// unlock or a library add. The UI renders TextKey with Args in the user's
// language; GameID links back to the library ("" when there is no game).
type ActivityEvent struct {
	ID      int64             `json:"id"`
	TS      int64             `json:"ts"`   // unix ms
	Kind    string            `json:"kind"` // session|install|update|uninstall|verify|move|cloud|achievement|add
	GameID  string            `json:"game_id,omitempty"`
	TextKey string            `json:"text_key"`
	Args    map[string]string `json:"args,omitempty"`
}
