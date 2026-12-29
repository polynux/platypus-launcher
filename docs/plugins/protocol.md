# Store plugin protocol (1.29, draft)

A store plugin is a folder in `~/.local/share/platypus/plugins/<id>/` with a
`plugin.json` and an executable. Platypus starts the executable on demand and talks
JSON-RPC 2.0 over its stdin/stdout, one JSON object per line. Anything the plugin
writes to stderr goes to `~/.local/share/platypus/logs/plugin-<id>.log`.

The protocol is a draft: it can still change. Working examples: `plugins/echo` (Go, a
fake store) and `plugins/epic-legendary` (Python, wraps legendary).

Plugins with no executable — fix recipes and tweak packs — use the same folder
layout with `"kind": "data"` and need no approval; see
[data-plugins.md](data-plugins.md).

## Manifest

```json
{
  "id": "epic-legendary",
  "name": "Epic Games (legendary)",
  "version": "0.1.0",
  "author": "you",
  "description": "One sentence for the Plugins view.",
  "manifestVersion": 1,
  "protocol": { "versions": ["1.0"], "transport": "jsonrpc-stdio" },
  "store": "epic",
  "exec": "bin/platypus-epic",
  "capabilities": ["library", "install", "launch", "auth", "discard"],
  "needs": [],
  "requires": [{ "bin": "legendary", "hint": "uv tool install legendary-gl" }],
  "install_dir": "epic",
  "permissions": { "network": ["*.epicgames.com"], "read": ["~/.config/legendary"], "write": ["~/.config/legendary"] }
}
```

- `id` must match the folder name; `steam` and `custom` are reserved.
- `manifestVersion` is the schema of this file (absent means 1). Platypus lists a
  manifest with a newer schema as "needs a newer Platypus" without reading the rest.
  Unknown fields in a manifest of a known schema are ignored.
- `protocol` says which protocol versions the plugin speaks and over which
  transport; see [Versioning and compatibility](#versioning-and-compatibility).
  `versions` is a list (`["1.0", "1.1"]`) or an inclusive range
  (`{ "min": "1.0", "max": "1.3" }`; a range without `max` covers the later minors of
  its own major only, never the next major); `transport` defaults to `jsonrpc-stdio`.
  The legacy `"api": 1` still works and means protocol `1.0` over
  `jsonrpc-stdio`.
- `store` is required when the plugin declares store capabilities (`library`, `install`, `launch`, etc.). It may be omitted by a plugin that provides no store capabilities, such as a compatibility facts provider.
- `capabilities` lists what the plugin can do, as names from the
  [capability registry](#capabilities). It is the promise the user approves;
  `initialize` says what is really on (see below). `needs` lists the capabilities
  Platypus must know for the plugin to be worth running; it must be a subset of
  `capabilities`. Other unknown names are ignored with a warning.
- `exec` is relative and must stay inside the folder (symlinks included).
- `gameIdPrefix` (1.15, optional) is the prefix of this plugin's game ids.
  The default is `p.<plugin id>.`. It must match `^[A-Za-z0-9._-]{1,32}$` and
  must not start with `p.`, and only bundled/first-party plugins (an allowlist
  in the core: `steam`) may set it, so a third-party plugin can't take over
  other ids. See [Offline launches](#offline-launches-115).
- `requires` lists command-line tools looked up on `PATH`. A missing one keeps the
  plugin from starting; the Plugins view shows the hint. A requirement with
  `"optional": true` (1.15) is a launch helper (`steam`, `flatpak`, `xdg-open`)
  that isn't reported as missing: the plugin starts without it. A launch spec
  that uses a helper still needs it declared and on `PATH` (see [Launching](#launching)).
- `permissions` are shown to the user before approval. They aren't enforced yet
  (the bubblewrap sandbox isn't built).
- `storefront` declares the store's official website for the embedded store
  view (issue #17): `{ "url": "https://store.example/", "domains":
  ["store.example", "www.example"] }`. `url` must be https and its host inside
  `domains`, which are plain hostnames (no wildcards, paths, ports or IPs).
  Navigation in the view (links, server redirects, popups, `window.open`,
  form posts) stays inside `domains` (exact or subdomain match): leaving them
  never loads, and the toolbar offers to open the address in the user's
  browser instead (never auto-opened). Third-party payment providers are NOT
  listed there: paying through one shows that offer. The address strip's
  outside tint is only a fallback for a page that somehow committed outside.
  List every one of the store's own hosts checkout may need (e.g. Valve's own
  checkout hosts for Steam); don't add third-party processors. Omit
  `storefront` when the store has no website to embed (no store section entry).

Platypus runs nothing until the user approves the plugin, which pins the SHA-256 of
the whole plugin folder: `plugin.json` plus every regular file under it, in
sorted path order (symlinks count by their target). `__pycache__/` and `*.pyc`
are skipped, and Platypus starts plugins with `PYTHONDONTWRITEBYTECODE=1` so an
interpreter doesn't dirty the folder. If anything else changes (the executable,
a helper module it imports, the manifest), the plugin is disabled until the user
approves it again. To update a plugin, replace the files (write a new one and
rename it over the old one); Linux refuses to overwrite a running executable
in place.

## Process

- Environment: `PLATYPUS_PLUGIN_API=1` (the major protocol version), and `PLATYPUS_PLUGIN_DATA`, a private folder
  for the plugin's own state. Every environment variable of the protocol is prefixed `PLATYPUS_`; the
  protocol is unreleased, so there are no aliases for earlier names, and a plugin built against them must be
  updated and reinstalled.
- Exit when stdin closes. Platypus kills the plugin's process group a couple of
  seconds later, and also when Platypus itself dies.
- Answer requests concurrently if they can take a while: Platypus may send
  `job.cancel` while a `library.list` is running.
- A crash is fine: Platypus restarts the plugin on the next request, with an
  increasing delay, and gives up after 5 quick crashes in a row.

## Requests (Platypus → plugin)

Errors are JSON-RPC errors. Their `message` is shown to the user as is, so write it
for people. Codes:

| Code | Use |
|---|---|
| `-32001` | the user has to log in first (`library.list`, `game.installSize`, `game.install`…) |
| `-32002` | unavailable right now: a borrowed game in use, a region lock, the store's service down. Not a login problem; the `message` says why and asking again later may work. Platypus shows it as is and never asks the user to log in |
| `-32602` | missing or invalid params |
| `-32601` | unknown method: "not offered". Platypus treats it as "not implemented" for the optional methods (`game.details`, …) and remembers it for the rest of the plugin run |
| `-32000` | anything else the user should read |

Match `-32001` on the tool's real logged-out signal, not on a substring that
other errors can contain.

| Method | Params | Result |
|---|---|---|
| `initialize` | `{ api, protocols, locale }` | `{ name, version, protocol, capabilities, features, missing }` |
| `auth.status` | | `{ loggedIn, user?, qr? }` |
| `auth.begin` | | `{ url?, instructions?, qr?, fields: [{ id, label, secret?, placeholder? }] }` |
| `auth.complete` | `{ fields: { <id>: value } }` | `{ loggedIn, user? }` |
| `auth.logout` | | `{ loggedIn }` |
| `library.list` | | `{ games: [LibraryGame], refreshedAt? }` (`refreshedAt` 1.27, [Library refreshes](#library-refreshes-127)) |
| `game.details` | `{ id, terms? }` | `GameDetails` (with `terms` from 1.11, media from 1.12, news from 1.19) |
| `game.saveContext` | `{ id }` | `{ roots?, storeUserId?, prefix?, windows?, proton?, winUser? }` |
| `game.installSize` | `{ id, target?, options? }` | `{ downloadBytes, diskBytes }` |
| `game.install` | `{ id, installDir, jobId, title?, target?, options?, downloadLimit? }` | `{}` once started, or `{ clientRun, clientOwnsLocation?, size? }` for the core to run (1.23, [Client-run commands](#client-run-commands-123)) (`downloadLimit` 1.21, [Download limit](#download-limit-121)) |
| `game.update` | `{ id, installDir, jobId, title?, target?, options?, downloadLimit? }` | `{}` once started, or `{ clientRun, clientOwnsLocation?, size? }` for the core to run (1.23, [Client-run commands](#client-run-commands-123)) (`downloadLimit` 1.21, [Download limit](#download-limit-121)) |
| `game.uninstall` | `{ id, jobId }` | `{}` once started, or `{ clientRun, clientOwnsLocation?, size? }` for the core to run (1.23, [Client-run commands](#client-run-commands-123)) |
| `game.verify` | `{ id, installDir, jobId, repair }` | `{}` once started (1.4, [Verify and move](#verify-and-move-14)), or `{ clientRun, clientOwnsLocation? }` for the core to run (1.29, [Client-run checks](#client-run-checks-and-cancels-129)) |
| `game.move` | `{ id, from, to, jobId }` | `{}` once started (1.4, [Verify and move](#verify-and-move-14)) |
| `game.relocated` | `{ id, from, to }` | `{}` (optional, 1.4, [Verify and move](#verify-and-move-14)) |
| `job.cancel` | `{ jobId }` | `{}` (before a `clientRun` command is stopped from 1.29, [Client-run cancels](#client-run-checks-and-cancels-129)) |
| `job.discard` | `{ jobId, id, installDir }` | `{}` |
| `client.setup` | `{ jobId, prefix }` | `{ exe, args?, env?, redact?, size?, confirm? }` (1.20, [Wine clients](#wine-clients-120)) |
| `client.openSpec` | `{ prefix }` | `{ exe, args?, cwd?, redact?, isolation? }` (1.25, [Wine clients](#wine-clients-120); `isolation` 1.26, [Isolated clients](#isolated-clients-126)) |
| `client.refreshSpec` | `{ prefix, jobId }` | a client command, like `clientRun`: `{ exe, args?, env?, redact?, isolation? }` (1.27, [Library refreshes](#library-refreshes-127)) |
| `game.launchSpec` | `{ id, preview, via?, executable?, prefix?, choice? }` | `LaunchSpec` (`executable` 1.15, [Offline launches](#offline-launches-115); `prefix` 1.20, [Wine clients](#wine-clients-120); `choice` 1.28, [Launch choices](#launch-choices-128)) |
| `game.launchChoices` | `{ id }` | `{ choices: [{ id, label, detail? }], default? }` (optional, 1.28, [Launch choices](#launch-choices-128)) |
| `game.clientStatus` | `{ id, since }` (`since` is launch time, Unix seconds) | `{ state, label?, progress?, bytes?, total? }` (`signin` 1.23, [Client-run commands](#client-run-commands-123); 1.18, [Client launch status](#client-launch-status-118)) |
| `cloud.status` | `{ id, ctx }` | `CloudStatus` (1.2, [Cloud saves](#cloud-saves-12)) |
| `cloud.pull` | `{ id, ctx, jobId }` | `CloudStatus` |
| `cloud.push` | `{ id, ctx, jobId }` | `CloudStatus` |
| `cloud.resolve` | `{ id, ctx, jobId, choices }` | `CloudStatus` |
| `versions.list` | `{ id, ledger?, pinned? }` | `VersionList` (1.3, `versions` capability) |
| `versions.unlock` | `{ id, channel, password }` | `{ unlocked }` (optional) |
| `family.members` | `{}` | `[Member]` (1.8, [Family](#family-18)) |
| `family.setPreferredCopy` | `{ id, ownerId }` | `{}` (1.8, optional, [Family](#family-18)) |
| `settings.schema` | `{}` | `{ groups: [Group] }` (1.8, [Plugin settings](#plugin-settings-18)) |
| `settings.apply` | `{ values, gameId? }` | `{}` (1.8, [Plugin settings](#plugin-settings-18)) |
| `workshop.list` | `{ id }` | `[WorkshopItem]` (1.22, [Workshop](#workshop-122)) |
| `workshop.sync` | `{ id, installDir, jobId }` | `{}` once started (1.22, [Workshop](#workshop-122)) |

`qr` (on `auth.begin`, and on `auth.status` while a QR login is pending) is a QR
code as block-art text: `"\u2588"` is a dark module, two characters per module,
one row per module. The dialog draws it as square modules and redraws it when
`auth.status` returns a new one (the store refreshes the code as it expires).
The user can scan it or fill the fields. When the QR login completes,
`auth.status` turns `loggedIn`; the dialog closes by itself. Steam uses this.

Two overlapping `auth.begin` calls (a double-submit, two windows) must not break
each other: the second reuses the first's login attempt, or invalidates it with a
clear error.

`auth.begin` with a `url`: Platypus shows a button that opens it in the user's
browser (http and https only), then the fields. Without a URL it's a plain form.
Credentials stay with the plugin or the tool it wraps; Platypus never stores them.

`LibraryGame` (`sharedBy`, `copies` and `preferredCopy`, 1.8: a game borrowed from a family member, see [Family](#family-18)):

```json
{
  "id": "Goose", "title": "Untitled Goose Game",
  "installed": true, "installPath": "/home/u/Games/epic/UntitledGooseGame",
  "installable": true, "note": "shown on the game page, e.g. why it can't be installed",
  "version": "1.0", "updateAvailable": false, "sizeBytes": 12582912,
  "native": false, "features": ["install", "launch"],
  "coverUrl": "https://…", "heroUrl": "https://…", "bannerUrl": "https://…"
}
```

Set `native` when the game ships a Linux build: Platypus then launches it
directly, with no Proton runner and without the Proton-only settings (DX layer,
sync mode, Proton flags), on its game page too. `native` belongs on library
entries only; a launch spec says the same through `needsWine`.

Art: the Library's portrait cards show `coverUrl`, falling back to
`bannerUrl` then `heroUrl` (cropped) when the portrait 404s, and Platypus
remembers misses for a while instead of requesting them on every render —
so always send the landscape images even for games with no portrait art.
With the `local-art` capability (1.15) the art URLs may be `file:///abs/path`
(see [Offline launches](#offline-launches-115)); otherwise only http(s) URLs
are kept.

Send only the keys listed here. Platypus ignores unknown keys, but new plugins copy
what the bundled ones send, so the conformance suite (`internal/plugtest`)
rejects extras on `library.list`, `game.details` and `game.launchSpec`. To add a
key, document it here and in the suite first.

`features` narrows the capabilities on offer for this game (names from the
registry, see [Capabilities](#capabilities)). Leave it out and every capability
the plugin offers applies to the game; `[]` means none. Platypus drops names the
plugin doesn't offer at runtime.

Platypus keys plugin games as `p.<plugin id>.<game id>` (or the manifest's
`gameIdPrefix`, 1.15). List every owned game; the
Library shows the uninstalled ones under "owned".

`GameDetails` is the game page's metadata, fetched on demand. Stores without a
metadata source just don't implement the method; Platypus then shows the library
entry's art and title only.

```json
{
  "summary": "A troublesome goose.",
  "screenshots": ["https://…"], "genres": ["Comedy"],
  "developers": ["House House"], "publishers": ["Panic"],
  "releaseDate": "2019-09-20", "heroUrl": "https://…",
  "achievements": { "total": 12, "list": [{ "id": "prank", "name": "First prank", "icon": "https://…", "globalPercent": 84.1 }] },
  "descriptionHtml": "<p>A troublesome goose.</p>",
  "website": "https://…", "storeUrl": "https://…",
  "languages": ["English", "French"], "controller": "full",
  "requirements": { "minimum": "<p>…</p>", "recommended": "<p>…</p>" },
  "ageRating": "12+", "tags": ["Comedy", "Puzzle"],
  "videos": [{ "url": "https://…/trailer.mp4", "thumbnail": "https://…", "title": "Trailer", "mime": "video/mp4" }],
  "news": [{ "title": "Patch 1.2", "url": "https://…", "date": 1700000000 }]
}
```

The media and richer facts (`descriptionHtml` to `videos`) are described in
[Media](#media-112), the news links in [News](#news-119).

For an id the store doesn't know, `game.details` fails with an error; a game the
store knows but has no metadata for gets `{}`. (Steam's store answers
`success: false` for delisted games and unknown ids alike, so it returns `{}` for
both.)

Every URL must be http(s); Platypus drops others. Lists are bounded
(screenshots 30, videos 20, languages/tags 100). `achievements` describes what
the store shows about the game — if the plugin can't see the user's progress,
leave it out rather than guess. Keep `list` short (a highlight, say 10) and let
`total` carry the real count; Platypus notes the truncation. `storeUrl` is the
game's page on the store's website (an https link; anything else is dropped):
the game page offers it as "Open in store", which deep-links into the embedded
store view when the plugin declares a `storefront`.

## Runner (1.17)

The bundled `runner` capability owns Wine, Proton, umu, the native launch
wrappers (GameMode, gamescope, MangoHud), prefix actions, winetricks and
Wine/Proton crash hints. It is restricted to bundled/first-party plugin ids.
Runner environment keys (`WINE*`, `PROTON_*`, `STEAM_COMPAT_*`) are reserved to
this capability.

The core sends one `runner.wrap` request per launch Platypus starts itself or
settings preview, native games included. Store-client launches aren't wrapped:
the store-client command (its `command`, see [Launching](#launching)) runs as it
is, so no wrapper goes around the client, and the runner isn't asked. With no runner plugin installed, the store's direct spec runs as
it is. With one installed but not ready (changed on disk, or crashed past its
restart limit), a launch stops with `runner.unavailable` before any process starts.

```json
runner.list {} -> { "runners": [{ "id": "auto", "name": "Automatic", "kind": "proton", "version": "", "default": true }] }
runner.options {} -> { "groups": [{ "id": "runner", "label": "Runner", "fields": [{ "id": "runner_id", "kind": "select", "label": "Runner", "scope": "game", "default": "auto", "options": [{ "id": "auto", "label": "Automatic" }] }] }] }
runner.detectExecutable { "path": "/home/u/Games/goose.exe" } -> { "native": false, "kind": "windows-exe" }
runner.wrap { "spec": { "command": ["/games/a"], "env": {}, "cwd": "/games", "needsWine": true }, "game": {}, "runnerId": "auto", "options": {}, "tweaks": [], "prefixesFolder": "/data/prefixes", "preview": false } -> { "command": ["/usr/bin/wine", "/games/a"], "env": { "WINEPREFIX": "/data/prefixes/g" }, "cwd": "/games", "runner": { "id": "system:wine", "name": "System Wine (/usr/bin/wine)", "kind": "system", "path": "/usr/bin/wine", "system": true } }
runner.prefix { "game": {}, "runnerId": "auto", "prefixesFolder": "/data/prefixes" } -> { "dir": "/data/prefixes/g", "user": "" }
runner.actions { "game": {}, "runnerId": "auto", "prefixesFolder": "/data/prefixes" } -> { "actions": [{ "id": "open-prefix", "label": "Open prefix" }, { "id": "winetricks", "label": "Run winetricks" }] }
runner.runAction { "id": "winetricks", "verb": "vcrun2022", "game": {}, "runnerId": "auto", "prefixesFolder": "/data/prefixes" } -> {}
runner.runAction { "id": "stop", "force": false, "launch": { "env": {}, "runner": {} } } -> {}
runner.crashHints { "game": {}, "runnerId": "auto", "log": "…" } -> [{ "rule": "vcredist", "param": "vcruntime140_1.dll", "verb": "vcrun2022" }]
runner.available {} -> { "available": [{ "tag": "GE-Proton10-4", "name": "GE-Proton10-4", "url": "https://…/GE-Proton10-4.tar.gz", "checksum_url": "https://…/GE-Proton10-4.sha512sum" }] }
runner.remove { "id": "compat:GE-Proton10-4" } -> {}
```

All eleven methods are required when `runner` is enabled (`runner.detectExecutable`
is called for every sideloaded file, `runner.prefix` for every backup and cloud gate,
`runner.migrateSettings` once per saved game at startup). Every call that hands
the plugin a game also carries `defaultRunnerId`: the launcher's default runner
(issue #146). That runner is what `auto` resolves to while it is installed;
without it, or when it is gone, the automatic pick answers, and `runner.list`
marks whichever one `auto` runs. An automatic game whose default is a Wine
build runs directly rather than through umu, which can only run a Proton build.
Errors use `-32602` for a bad request and `-32003` for a runner failure, with a
message. A failure the UI translates carries `error.data` as `{ "code": "<apperr
code>", "params": { … } }`, and the core shows its own translated text for it:

| `code` | When | `params` |
|---|---|---|
| `game.noRunner` | a Wine or Proton game and no runner is installed (`runner.wrap`) | none |
| `game.runnerMissing` | the game's runner isn't installed (`runner.wrap`, `winetricks`) | `id` |
| `crash.badVerb` | `winetricks` names a verb the runner doesn't know (`-32602`) | `verb` |
| `crash.noWinetricks` | winetricks isn't installed | none |
| `crash.noPrefix` | the game has no prefix yet | `title` |
| `crash.umuUnsupported` | umu's Proton build isn't there to run winetricks with | `title` |
| `crash.noProtonWine` | the Proton build has no Wine binaries winetricks can use | `title` |
| `runner.noLocalBuild` | `spec.wine` is `"plain"` and no Proton or Wine build on this machine can run it (`runner.wrap`) | `title` |
| `runner.notRemovable` | a remove names a runner that isn't a user-installed build | `id` |
| `runner.badChecksum` | a runner download failed its release checksum | `tag` |
| `runner.unknownVersion` | an install names a version the release list doesn't have | `tag` |

The core accepts only these codes. Any other failure, or one without `data`,
shows the message under the call's generic code: `runner.wrapFailed` for a launch,
`crash.winetricksFailed` for a winetricks run.

- **`runner.list`**: each runner has `id`, `name`, `kind` (`proton`, `umu`,
  `wine`, `custom` or `system`), `version`, `default`, `size_bytes` (0 when
  unknown), and optionally `path`, `system` and `custom`.
- **`runner.options`**: the same group and field schema as `settings.schema`
  (1.8), every field with `"scope": "game"`, labels and descriptions in the
  language the core sent at `initialize` (`locale`, or `locale.changed`; English
  when the runner has no catalogue for it). The choices are the runner's own
  saved keys, not core settings: the core stores each value under its name, as
  the game's settings, and hands it back in `options`. The keys are:
  `dx_layer`, `upscaler`,
  `shader_cache`, `mangohud_preset`, `sync_mode`, the eight `proton_*` switches
  (`proton_enable_nvapi`, `proton_hide_nvidia_gpu`, `proton_enable_wayland`,
  `proton_no_d3d11`, `proton_no_d3d12`, `proton_force_large_address_aware`,
  `proton_old_gl_string`, `proton_log`), `gamescope_resolution` and
  `gamescope_rate` (selects with common values), `gamescope_filter`, the gamescope
  switches (`gamescope_fullscreen`, `gamescope_borderless`, `gamescope_grab_cursor`,
  `gamescope_hdr`, `gamescope_vrr`, `gamescope_wayland`). The core's own settings
  stay where they were: `runner_id`, `use_gamemode`, `use_gamescope`, `gamescope_args`
  (other gamescope arguments), `eac_runtime` and `battleye_runtime` are offered
  here too; the wine prefix is a core section, not offered. The schema's
  defaults are the values an absent key takes.
- **Choices become env and arguments in the runner.** `runner.wrap` and
  `runner.env` turn the choices into the env vars the old settings UI used to
  write (`PROTON_*`, `MANGOHUD_CONFIG`, `WINE_FULLSCREEN_FSR`, `DXVK_STATE_CACHE`)
  and the gamescope arguments (switches, then `-F`, then `gamescope_args`). The
  user's own `env_vars` win over a derived value. The core doesn't build them.
- **`runner.migrateSettings`**: `{ "games": { "<game id>": {} } }` -> `{ "changed": { "<game id>": {} } }`.
  Settings saved by the old UI folded these choices into `env_vars` and
  `gamescope_args`, and kept `proton_flags` and the gamescope sizes as they were.
  The method moves them to the keys above: a value moves only when it is exactly
  what the old UI wrote for the choice it reads back, so a value the user typed
  by hand stays where it was. The answer holds only the games that changed, with
  their migrated settings; a game nothing changed in is left out. The core sends
  every saved game in one request at startup, while the runner is ready, and
  saves the games it gets back. Running it again changes nothing. Without the
  runner, the core doesn't ask, and nothing is migrated.
- **`runner.env`**: `{ "game": {}, "options": {} }` -> `{ "env": { "PROTON_LOG": "1" }, "wrappers": ["gamemode", "mangohud"] }`.
  The env (the choices plus `env_vars`) and the wrappers a launch would add. The
  game page uses it for the Steam launch options, since Steam starts Steam games
  itself and Platypus can't pass them.
- **`runner.detectExecutable`**: `kind` is `elf`, `appimage`, `script`,
  `windows-exe`, `windows-installer`, `windows-script`, `windows-shortcut` or
  `unknown`; `native` is true for the Linux kinds. The core uses it for the
  default of "Run with" and for launch decisions.
- **`runner.wrap`**: `spec` is the store's direct spec (`command`, `env`, `cwd`,
  `needsWine`, and `wine: "plain"` for an [isolated client](#isolated-clients-126)
  that asked for plain Wine: the runner then runs the command with its build's
  own `wine` binary, a Proton build's `files/bin/wine` with `WINESERVER` its
  `wineserver`, `WINEPREFIX` the prefix's Wine folder (`pfx/` when the prefix
  has one), and no umu, Proton script or `STEAM_COMPAT_*` variables; `runner`
  is then that wine binary, so the stop hook finds its `wineserver`. With umu
  and no local Proton build the wrap fails); `game` is the game as the core
  knows it, with its settings;
  `options` holds all of the game's saved settings, as a flat map: the core's own
  keys and the runner's choices, read as the UI holds them; `tweaks` holds the enabled
  data-plugin tweaks, which the bundled runner doesn't apply yet; `prefixesFolder`
  is the effective data folder. The result has `command`, `env`, optional `cwd`,
  and for a Wine or Proton launch `runner`, the runner picked. A native game's
  result has only `command`, `env` and `cwd`.
- **`runner.prefix`**: the Windows side of the game's prefix, for the runner it
  would launch with: `dir` is the folder its saves are read from (for Proton, the
  `pfx` folder; for umu, the effective umu prefix), and `user` the login inside it
  (`steamuser` for Proton and umu, empty for system Wine or no runner). It is
  pure: it reads the game, its settings, the runner list and the disk, and never
  asks the store or starts a process, so backups and cloud saves don't depend on
  the store being reachable. A native game's result is empty (`{}`), and so is a
  result with no `dir`. With no installed runner, a `pfx` folder in the prefix
  still means Proton's layout. Cloud saves and backups call it once per gate.
- **`runner.actions`**: `open-prefix` when the prefix exists, and `winetricks`
  when winetricks is installed and the prefix exists.
- **`runner.runAction`**: `winetricks` runs `verb`, which the runner validates
  against its catalogue (`-32602` when unknown); the verb runs with the game's
  prefix in the background, and its output goes to the plugin's data folder.
  `open-prefix` opens the prefix. `stop` is sent by the core when a launch ends
  or is force-stopped: `launch` is that launch's `runner.wrap` result, which the
  core doesn't read (it hands it back unchanged), and the runner finds the
  wineserver from its `runner` and `env`.
- **`runner.clientCrash`**: `{ "game": {}, "since": "2026-10-17T10:00:00Z" }` ->
  `{ "log": "/home/u/steam-620.log", "hints": [...] }`. Asked for a game a store
  client started that ended within a minute of being seen running (the crash
  signal the client gives: Steam owns the process, so no exit code is known).
  The Proton log is `steam-<appid>.log` in `PROTON_LOG_DIR` (else the home
  folder), written when `PROTON_LOG=1` is in the game's launch options. A log
  written since `since` gives the usual hints. Without one, the single hint
  `{ "rule": "protonLog", "param": "<the log path>" }` tells the player to turn
  the log on, and the game page shows the launch option to paste.
- **`runner.crashHints`**: returns `CrashHint` entries (`rule`, and `param`,
  `verb` or `action` when the rule has them). The core adds the log path and
  whether winetricks is available.
- **`runner.available`** (optional): `{ "releasesUrl": "…" }` -> `{ "available": […] }`.
  Lists installable GE-Proton releases through the existing downloader. The
  URL overrides the GitHub endpoint in tests; empty uses the default. The
  core lists releases itself when it runs an install job and never calls
  this; it exists for tooling.
- **`runner.remove`** (optional): `{ "id": "compat:GE-Proton10-4" }` -> `{}`. Deletes a
  user-installed build only; system Wine and Steam-managed Proton are refused.
  The core removes builds itself and never calls this; it exists for tooling.

## Jobs

Platypus creates the `jobId` and checks free space against `game.installSize`
before calling `game.install`. `title` is the game's title as Platypus lists it;
use it for your own records instead of a second lookup, and treat it as
cosmetic: never a path component.

What `installDir` names depends on the job. For `game.install` it is the folder
to install under — the user's Games folder plus the plugin's `install_dir`, or
the user's override: install into it, never anywhere else, and give each game
its own subfolder of it (Steam uses `<name>_<appid>`, GOG the store's folder
name), so two games never share a directory. For a job on a game that is
already installed (`game.update`, `game.verify`, `game.move`) it is the game's
own folder instead, the one `library.list` reports as `installPath`: update it
in place, and don't add a second level to it. Either way, a folder recorded by
an earlier version of the plugin keeps working from its recorded path.

`game.update` brings the installed game up to date in place; it is not a fresh
`game.install`. `installSize.downloadBytes` is what `job.progress.total` counts.
Report progress with notifications:

| Notification | Params |
|---|---|
| `job.progress` | `{ jobId, phase?, bytes?, total?, speed?, percent? }` (`speed` in bytes/s; send it whenever the tool reports one) |
| `job.done` | `{ jobId, installed?, verify? }` (`installed` only with the `versions` capability, see [Versions](#versions); `verify` only for a `game.verify` job, see [Verify and move](#verify-and-move-14)) |
| `job.failed` | `{ jobId, error, code? }` (`code` only for a library refresh, see [Library refreshes](#library-refreshes-127)) |
| `job.terms` | `{ jobId, terms: [{ id, title, version, text }] }` (1.26: a licence the job waits on, see [Job terms](#job-terms-126)) |
| `log` | `{ level, message }` (goes to the plugin's log file) |

Platypus runs one job at a time and saves the queue. An update waits while the
user's update window is closed (Settings → Downloads): Platypus holds queued
`game.update` jobs until the window opens, and a later install still starts at
once. The plugin is not told about the schedule; it only sees the job when it
starts. If Platypus or the plugin dies
mid-install, Platypus calls `game.install` again with the same `jobId`, so installs
must be resumable or at least idempotent: a `jobId` that is already running starts
no second copy and ends with one `job.done`. A paused job is the same thing: Platypus
stops it like a cancel, then calls `game.install`/`game.update` again with the
same `jobId`, so keep everything on disk during a pause — a paused download is
resumed later from what it already fetched, never fetched again. After
`job.cancel`, stop the work (an uninstall too: don't delete anything after the
cancel) and send neither `job.done` nor `job.failed`; Platypus has already marked
the job canceled and ignores later notifications for it. State that has to
outlive the process (what is installed, where) goes under `PLATYPUS_PLUGIN_DATA`,
not in memory.

### Discarding a canceled job's data

A canceled install usually leaves data behind: staging chunks, a tool's resume
files, a partially written install folder. The user can discard it with an
explicit action, and Platypus does it later of its own accord after a grace
period (it doesn't run for paused jobs). Platypus sends:

```
{ "method": "job.discard", "params": { "jobId": "…", "id": "…", "installDir": "/…" } }
```

The method is optional; declare the `discard` capability only if you can
honor it. Delete exactly what the job left: the staging area of that `jobId`
and, for an install that never finished, the game's own (partial) subfolder of
`installDir` — and the tool's resume files for that game. Never delete an
installed game's folder: a canceled *update* keeps the game installed, and
`id`/`installDir` identify the game and folder Platypus started the job with, so
recheck both against what is really installed. Stay inside `installDir` and
`PLATYPUS_PLUGIN_DATA` (symlinks resolved); answer with `-32602` for anything
unexpected. Discarding a job Platypus has already restarted yours (or forgotten)
is not an error: answer `{}`. A discard for a still-running job means the same
as `job.cancel` on it: stop and wait for your work to wind down first.

Plugins that don't implement the method: don't list the capability. Platypus then
only forgets the job and tells the user what may remain on disk.

## Launching

The core owns session tracking and process start/stop. When a bundled runner
plugin is available, it wraps each launch spec Platypus starts itself (including
native launches) and returns the command; without one, Platypus runs the store's
direct spec as-is. Store-client launches aren't wrapped: their `command` runs as
it is, so no wrapper goes around the store's client.
A plugin returns a spec; it never starts the game itself.

Direct launch:

```json
{
  "exe": "/home/u/Games/epic/Goose/Goose.exe",
  "args": ["-AUTH_PASSWORD=…"], "cwd": "/home/u/Games/epic/Goose",
  "env": { "DXVK_HUD": "fps" }, "needsWine": true,
  "redact": ["-AUTH_PASSWORD="]
}
```

Platypus refuses the spec when:

- `exe` or `cwd` isn't inside the plugin's install folder, or inside a folder the user
  explicitly allowed for this plugin (symlinks are resolved first). System folders
  and the home folder itself can't be allowed;
- `env` sets a key on the denylist: `PATH`, `HOME`, `LD_*`, `WINE*` (prefix and DLL
  overrides are Platypus's), `PROTON_*`, `STEAM_COMPAT_*`, `VK_*`, interpreter paths and
  similar. See `internal/stores/launchspec.go`.

A direct spec has exactly these keys: `exe`, `args`, `cwd`, `env`, `needsWine` and
`redact`. Whether the game is a Linux build shows only through `needsWine`.

Arguments starting with a `redact` prefix are shown as `prefix***` in the command
preview and the launch log. With `preview: true`, return the command without
fetching tokens or checking for updates: the settings dialog asks for a preview on
every change.

Store-client launch, for games the store's own client has to start:

```json
{
  "delegate": "store-client", "client": "Steam",
  "command": ["steam", "-applaunch", "620"],
  "find": { "cmdline": ["SteamLaunch", "AppId=620"] },
  "startTimeout": 180
}
```

`command[0]` must be one of the manifest's `requires`. Platypus runs the command,
then follows the game through `find`: the game is running while some process's
`/proc/<pid>/cmdline` (arguments separated by NUL) contains every string in
`cmdline`. Each string must be at least 3 characters.

`via` (optional, 1.2) asks for a particular launch mode. Platypus sends `"via": "client"`
only when the plugin's `CloudStatus.client.canLaunch` said it can: the user chose
"Launch through <client>" because the store's client is running. Answer with a
store-client spec for the game; a plugin that has none answers `-32000` with a message.

`executable` (optional, 1.15) is the user's per-game executable override. Platypus
sends it when the user set one, instead of bypassing the plugin: answer with a
direct spec for that file.

`choice` (optional, 1.28) is the launch entry the user picked, one of
`game.launchChoices`: see [Launch choices](#launch-choices-128).

## Wine clients (1.20)

For games a store's own Windows client has to start (Ubisoft Connect runs its
games from its own prefix), a plugin answers a wine-client launch: the client
executable and its arguments, the client prefix, and how to recognise the game.
Platypus runs the client under the runner in that prefix like a normal Wine
launch, then follows the game through `find` like a store-client launch (same
`startTimeout` failure). Stopping the game signals only the found game pid and
its descendants: the client (and any other game in the prefix) keeps running,
and the runner's stop action never runs for a wine-client game.

```json
{
  "delegate": "wine-client", "client": "Ubisoft Connect",
  "exe": "C:\\Program Files\\Ubisoft\\Ubisoft Game Launcher\\UbisoftConnect.exe",
  "args": ["uplay://launch/635/0"], "prefix": "client",
  "find": { "cmdline": ["Game.exe"] }, "startTimeout": 180
}
```

`"prefix": "client"` is the only key: the Platypus-managed prefix keyed per
plugin (`prefixes/p.<plugin>.client`), which counts as an allowed folder for
the plugin. `exe` is an absolute Linux path inside that prefix (or inside a
folder the user allowed), or a Windows path (`C:\...`, resolved against the
prefix's `drive_c`, or `pfx/drive_c` under Proton). The same `env` denylist as
direct launches applies (login webview flags like
`WEBKIT_DISABLE_DMABUF_RENDERER` are allowed); `args` carries the client's own
launch request (a `uplay://` URL). Platypus sends `prefix` (the client's
prefix dir) with every `game.launchSpec` to a plugin that speaks 1.20 or
later, so the plugin can name its executables without remembering the
prefix from setup.

`find` must match the game, not the client command itself: the tracked pid is
what stopping signals. An [isolated client](#isolated-clients-126) with a
`bridge` may leave `find` out (protocol 1.26): it hears its game over the
bridge, so the game counts as running while the client run lasts and
`game.clientStatus` answers `running`, at the run's pid. With
`isolation.wine: "plain"`, Stop closes the game and leaves the client up:
Platypus asks the windows of the programs that run from the game's
`installPath` to close (Wine's `taskkill`, inside the run), kills the ones
still there after a few seconds, and leaves the plugin to report the end and
to quit the client, as after any game. When `game.clientStatus` still says
`running` 30 seconds after that, or 4 seconds after a Stop that finds no
process of the game's, Stop ends the whole run (its namespace takes the game
down), and so does a forced stop. A
Stop before the game started ends the run too, and a run that exits before
the game started fails the launch at once, with the last `idle` status
`label` as the reason. A client that self-updates, logs in, or compiles
shaders on first run should report `game.clientStatus` (1.18) while it works,
or the start timeout fails the launch.

A wine-client launch needs the runner plugin: without one Platypus refuses
with `game.noRunner`, and per-game Wine settings don't apply (the client runs
with the default runner and none of the game's wrappers, env or runtime
bindings — they belong to games, and the client belongs to no game). Platypus
creates the prefix but never fills it: a launch whose client executable is
missing fails with `client.notSetUp`, and the game page offers the setup
instead.

`client.setup { jobId, prefix } -> { exe, args?, env?, redact?, size?, confirm? }`
answers the installer spec the core runs (an optional method of `launch`,
protocol 1.20). Fetch the installer before answering and keep it under
`PLATYPUS_PLUGIN_DATA` across restarts (copy it into the client prefix for
the run: the `exe` must validate inside the prefix). The `exe` validates
like a direct launch spec (absolute or `C:\` path, inside the prefix or an
allowed folder, present) and `size` is the installer's download bytes for
the free-space check. When `confirm` is set, its text asks the user to
("This downloads ~800 MB from ..."): the core runs the installer only after
the user confirms. `jobId` is empty when the core only inspects the spec
(the confirmation check); the plugin answers the same spec either way.

The core runs the installer under the runner in the client's pinned prefix
as a core-run job: indeterminate `job.progress` (a phase, no byte counts), a
per-game-settings-free wrap with the default runner, the installer's output
in the client's session log. `job.done` ends the setup; `job.cancel` kills
the installer and stops the prefix's wineserver. While a setup job holds the
client, its games refuse to launch; the setup job itself shows in the queue
like any other job and has nothing to discard. Platypus sends `client.setup`
only to a plugin that settled on 1.20 or later. Installs through the same
client run as core-run commands of the plugin's job (protocol 1.23, see
[Client-run commands](#client-run-commands-123)).

`client.openSpec { prefix } -> { exe, args?, cwd?, redact? }` answers the
standalone client spec the core runs to open the client with no game (an
optional method of `launch`, protocol 1.25): the plugin card's "Open"
button, so the user can sign into the client when the library lists no game
to launch from. The `exe` is the client's own executable (an absolute or
`C:\` path, inside the prefix or an allowed folder, present now, validated
like a `clientRun` exe); a missing executable inside the prefix reads as
`client.notSetUp`, like a wine-client launch. `args` (default none) carries
the client's own arguments, `cwd` (default the executable's folder) its
working directory, resolved the same way, and `redact` hides argument
values from the session log, like a `clientRun`. Answer `-32601` when the
store has no standalone client to open (its card then has no client row), and `-32002` with a message when it
can't open right now (an isolated run of it isn't over): the card still
offers Open, and opening shows the message. Platypus sends `client.openSpec`
only to a plugin that settled on 1.25 or later, and a plugin never relies
on a version it didn't negotiate. The card needs 1.25: a wine-client store
that settled on 1.20–1.24 keeps the game-page setup path only, with no Set
up / Open row on its card. The core tracks the started process, not the
client behind it: when the exe daemonizes at once (the starter exits while
the client stays up in the prefix), the card reads as stopped once the
starter is gone.

A wine-client launch, a `clientRun` and a `client.openSpec` answer may also
carry `isolation` (protocol 1.26): the client then runs in a private network
namespace, its pages optionally driven over its DevTools. See
[Isolated clients](#isolated-clients-126).

## Cloud saves (1.2)

Capability `cloud-saves`, protocol 1.2 and later. A plugin that speaks only 1.0 or 1.1
keeps working unchanged: the capability is off for it, Platypus sends no `cloud.*`
request and the game page shows no cloud row.

**Who does what.** Platypus decides *when* and what the user sees: a per-plugin
default and a per-game override (`off`, `ask`, `auto`), a `cloud.pull` before it
launches a game itself, a `cloud.push` after the game exits, the conflict dialog
and the toasts. The plugin decides *how*: which files, how they compare, how
they move. Platypus never calls these for a game the store's own client launches
(the client syncs it) or for a game whose `features` leave out `cloud-saves`.

`ctx` (`CloudContext`) describes the launch the call is for; the plugin never
learns Platypus's prefix layout:

```json
{ "os": "linux", "home": "/home/u", "xdgData": "/home/u/.local/share", "xdgConfig": "/home/u/.config",
  "installDir": "/home/u/Games/echo/tiny",
  "prefixDir": "/home/u/.local/share/platypus/prefixes/p.echo.tiny/pfx", "winUser": "steamuser" }
```

`os` is `linux` for a native build and `windows` for a game run through Wine or Proton;
`prefixDir` and `winUser` are set only for `windows` (`prefixDir` is the folder that holds
`drive_c`, `winUser` the Windows user name inside it). `xdgData` and `xdgConfig` are the
host's user data and config bases: the XDG folders on Linux, `%LOCALAPPDATA%` and
`%APPDATA%` on a Windows host (issue #82).

| Method | Params | Does |
|---|---|---|
| `cloud.status` | `{ id, ctx }` | Compares both sides. No save file written, nothing uploaded (it may record the comparison in the plugin's private baseline) |
| `cloud.pull` | `{ id, ctx, jobId }` | Downloads what changed **only** in the cloud |
| `cloud.push` | `{ id, ctx, jobId }` | Uploads what changed **only** on this device |
| `cloud.resolve` | `{ id, ctx, jobId, choices: { "<path>": "local" \| "remote" } }` | Settles the listed conflicts: `remote` backs up the local file and takes the cloud copy, `local` replaces the cloud copy |

All four answer a `CloudStatus` that describes the state **after** the call:

```json
{ "state": "conflict", "message": "shown to the user",
  "counts": { "same": 3, "download": 0, "upload": 1, "conflict": 1, "unmapped": 0 },
  "conflicts": [ { "path": "Profile/save.dat",
      "local":  { "size": 3705, "mtime": 1791398361 },
      "remote": { "size": 3718, "mtime": 1734286632, "machine": "Deck" } } ],
  "checkedAt": 1791458728, "backupDir": "/home/u/.local/share/platypus/plugin-data/echo/cloud-backups/tiny",
  "stamp": "a1b2c3", "client": { "running": true, "name": "Steam", "canLaunch": true } }
```

- `state` is one of `synced`, `pending` (something to move, no conflict), `conflict`, `unsupported`,
  `offline` (the store could not be reached) and `error`. Platypus turns any other value into `error`.
  Expected failures are answers with `offline` or `error` and a `message`, not JSON-RPC errors; a JSON-RPC
  error on these methods is shown as `error` with its message. `-32602` is for missing `id`, `ctx` or `jobId`.
- `message` is written for people and shown as is. For `unsupported` it is the reason ("no Auto-Cloud rules",
  "encrypted cloud files", "saves go through the Steamworks API"); Platypus never invents one.
- `counts` tallies files; `unmapped` counts cloud files that aren't part of the game's save locations
  for this launch: no save rule covers the name, it can't be placed on this device, or the store's rules
  leave this launch's `os` out (a save location only declared for Windows, on a native Linux launch).
  Those files are never downloaded or uploaded. A per-file platform tag a store carries is not a reason to
  skip a file; the plugin's own rules decide, the same way they decide what the local scan sees.
- `conflicts` lists each file changed on both sides, or with no record of a common ancestor. Platypus never
  chooses for the user and never sends a `choices` path the last status did not list.
- `checkedAt` is when the comparison ran (unix seconds). `backupDir` is where replaced local files were
  copied; keeping the last few backups per game is the plugin's job, Platypus only shows the folder.
- `stamp` (optional) is an opaque fingerprint of the local save files. After a game exits Platypus reads
  `cloud.status` twice, 2 s apart, and pushes only when the two readings agree (the game may still be
  writing); without a `stamp` it compares `counts` and `conflicts`.
- `client` (optional) is the **official client policy**, the same for every store. `running` says the
  store's own client is up; `name` is how to call it ("Steam"); `canLaunch` says the plugin can start the game
  through it (`game.launchSpec` with `"via": "client"`). While `running` is true Platypus calls neither `cloud.pull`
  nor `cloud.push` for that game, because two writers on one save folder produce exactly the conflicts the
  sync exists to avoid. It offers "Launch through <name>" when `canLaunch` is true, and otherwise explains
  on the game page. Report `client` on every answer.

Rules for the plugin: never overwrite a local file that differs from the cloud and from the last state both
sides agreed on (that is a `conflict`), never delete anything in the cloud, back up any local file a download
replaces, keep the baseline under `PLATYPUS_PLUGIN_DATA`, and never log paths or tokens.

**Jobs.** `cloud.pull`, `cloud.push` and `cloud.resolve` carry a `jobId` Platypus made up. They obey `job.cancel`
(the request then ends with `-32000` "canceled") and are idempotent
for a repeated `jobId`: the second request returns the first one's result without redoing the work. Platypus
repeats a `jobId` when a push was interrupted by Platypus quitting and runs at the next start. A plugin that offers
`cloud-saves` receives `job.cancel` even when it does not offer `install`. Answer a canceled `cloud.pull` or
`cloud.resolve` only once you have stopped writing save files: Platypus starts the game only after that answer.
Progress is a notification:

| Notification | Params |
|---|---|
| `cloud.progress` | `{ id, jobId, phase, done, total }` (`phase` is `check`, `download` or `upload`; `done` and `total` count files) |

**When Platypus calls what.** Before it launches a game directly: `cloud.status`; if the client runs it stops
there (see above); on `conflict` the launch waits for the user; on `offline` or `error` the user confirms
"launch anyway" (`auto` skips the question once the user confirmed it for that game); a status with files to
download is followed by `cloud.pull`. After a direct launch exits: two `cloud.status` readings, then
`cloud.push` if there is something to upload. An `unsupported` game is launched as is. The conflict dialog
calls `cloud.resolve`, and "Check now" calls `cloud.status`.

## Versioning and compatibility

The protocol has a version, `major.minor`, and so does the manifest schema
(`manifestVersion`). Both are built so adding a feature never breaks a plugin
that doesn't know it.

- **Minor** versions are additive only: new methods, optional fields,
  capabilities and error codes. A plugin written for 1.0 keeps working on a Platypus
  that speaks 1.5. **Major** versions may break. New required behaviour comes only
  with a new major, and Platypus keeps speaking the previous major for a deprecation
  period.
- **Plugin version.** `version` in the answer to `initialize` is optional; when
  given, it is the manifest's `version`.
- **Negotiation.** The manifest declares the versions the plugin speaks
  (`protocol.versions`). `initialize` carries the versions Platypus speaks
  (`protocols: ["1.0", "1.1", "1.2", "1.3", "1.4", "1.5", "1.6", "1.7", "1.8", "1.9", "1.10", "1.11", "1.12", "1.13", "1.14", "1.15", "1.16", "1.17", "1.18", "1.19", "1.20", "1.21", "1.22", "1.23", "1.24", "1.25", "1.26", "1.27", "1.28", "1.29"]`, and the legacy `api: 1`); the plugin answers with
  `protocol`, the highest it shares with Platypus. Platypus checks that the pick is one
  it offered and the manifest declares. A plugin that predates negotiation leaves
  `protocol` out and is taken to speak the highest version the manifest and Platypus
  share. A plugin never relies on a field or method it didn't negotiate.
- **Incompatible plugins are listed, never started.** A transport Platypus doesn't
  have, a `manifestVersion` newer than Platypus reads, or no common protocol version
  show up in the Plugins view as "needs a newer Platypus" (or "too old for this
  Platypus", when the plugin only speaks versions older than any Platypus still
  supports). Nothing is spawned and nothing counts as a crash.
- **Ignore what you don't know, both ways.** Unknown fields in manifests, params,
  results and notifications are ignored. An unknown method is answered `-32601`
  (Platypus probes optional methods once per plugin run and remembers the answer).
  Unknown capability names are ignored with a warning; use `needs` for the ones
  that are hard requirements.
- **Revisions.** 1.1: the capability registry, `features` in `initialize`, `-32002`.
  1.2: [Cloud saves](#cloud-saves-12). 1.3: [Versions](#versions). 1.4: [Verify and move](#verify-and-move-14).
  1.5: [Install options](#install-options-15). 1.6: [Social](#social-16).
  1.7: [Achievements, playtime and redeem](#achievements-playtime-and-redeem-17).
  1.8: [Family](#family-18), [Plugin settings](#plugin-settings-18). 1.9: [Chat](#chat-19).
  1.10: [Compat](#compat-110). 1.11: [Terms](#terms-111), DLC facts in family copies. 1.12: [Media](#media-112).
  1.13: `chat.unreadCounts`. 1.14: [Locale](#locale-114). 1.15: [Offline launches](#offline-launches-115).
  1.16: [Per-game status and notes](#per-game-status-and-notes-116). 1.17: [Runner](#runner-117),
  [Compat facts](#compat-facts-117), [Save context](#save-context-117), `LibraryGame.clientLaunch`.
  1.18: `game.clientStatus`, `protectionOnline`. 1.19: [News](#news-119). 1.20: [Wine clients](#wine-clients-120).
  1.21: [Download limit](#download-limit-121). 1.22: [Workshop](#workshop-122).
  1.23: [Client-run commands](#client-run-commands-123). 1.24: [Game invites](#game-invites-124). 1.25: `client.openSpec`.
  1.26: [Isolated clients](#isolated-clients-126), [Job terms](#job-terms-126).
  1.27: [Library refreshes](#library-refreshes-127). 1.28: [Launch choices](#launch-choices-128).
  1.29: [Client-run checks and cancels](#client-run-checks-and-cancels-129).
  A capability newer than the negotiated version is off for that plugin: Platypus never calls its methods.
- **Transport.** Today the only transport is `jsonrpc-stdio` (this document). It
  is an interface in `internal/plugins`: a future transport is a new
  implementation selected by `protocol.transport`, with the same methods,
  capabilities and error codes on top.

## Capabilities

A capability is a name in the manifest that stands for a group of methods and
the UI that depends on it. Platypus keeps them in a registry (`internal/plugins`,
`capabilities.go`); the conformance suite and the gate that sits in front of the
plugin read the same table. Names are lowercase words joined by `-`.

| Capability | Since | Methods | Optional methods |
|---|---|---|---|
| `library` | 1.0 | `library.list` | `game.details`, `client.refreshSpec` (1.27) |
| `install` | 1.0 | `game.installSize`, `game.install`, `game.update`, `game.uninstall`, `job.cancel` | |
| `launch` | 1.0 | `game.launchSpec` | `client.setup` (1.20), `client.openSpec` (1.25), `game.launchChoices` (1.28) |
| `auth` | 1.0 | `auth.status`, `auth.begin`, `auth.complete`, `auth.logout` | |
| `discard` | 1.0 | `job.discard` | |
| `cloud-saves` | 1.2 | `cloud.status`, `cloud.pull`, `cloud.push`, `cloud.resolve` | |
| `install-options` | 1.5 | `game.options` | |
| `versions` | 1.3 | `versions.list` | `versions.unlock` |
| `verify` | 1.4 | `game.verify` | |
| `move` | 1.4 | `game.move` | |
| `social` | 1.6 | `social.start`, `social.stop`, `social.state` | `social.setStatus`, `social.setPlaying` |
| `achievements` | 1.7 | `achievements.list` | |
| `playtime` | 1.7 | `playtime.list` | |
| `redeem` | 1.7 | `redeem.submit` | |
| `family` | 1.8 | `family.members` | `family.setPreferredCopy` |
| `settings` | 1.8 | `settings.schema`, `settings.apply` | |
| `chat` | 1.9 | `chat.history`, `chat.send`, `chat.markRead` | `chat.unreadCounts` (1.13) |
| `terms` | 1.11 | | `game.acceptTerms` |
| `local-art` | 1.15 | | |
| `compat-facts` | 1.17 | `compat.lookup` | |
| `runner` | 1.17 | `runner.list`, `runner.options`, `runner.detectExecutable`, `runner.prefix`, `runner.env`, `runner.migrateSettings`, `runner.clientCrash`, `runner.wrap`, `runner.actions`, `runner.runAction`, `runner.crashHints` | `runner.available`, `runner.remove` |
| `save-context` | 1.17 | `game.saveContext` | |
| `workshop` | 1.22 | `workshop.list`, `workshop.sync` | |

A plugin that declares a capability must not answer `-32601` for a required
method, and must answer `-32602` for missing params before acting on anything.

**The manifest is the promise, `initialize` is the reality.** `initialize`
returns `capabilities`, the subset of the manifest's that is on right now (leave
it out to mean all of them), and `features`, depth flags per capability:

```json
{ "protocol": "1.3",
  "capabilities": ["library", "install", "versions"],
  "features": { "versions": { "channels": true, "builds": true, "password": false } } }
```

A tool that went missing or a logged-out state switches a capability or a
feature off here without touching the manifest (whose hash the user approved).
A capability that a later revision introduced than the one negotiated stays off
too: a plugin that settled on 1.1 offers no `cloud-saves` (1.2), whatever its
manifest lists, and is never sent `cloud.*`.
Listing a capability the manifest doesn't declare is a protocol error: Platypus
ignores it and notes it in the plugin's log, and the conformance suite fails.
Platypus shows and gates on this runtime set: it never sends a method of a
capability that is off (the call fails with `-32601` on Platypus's side), and the
Plugins view lists every declared capability, on or off, with its features.

**Per game.** `LibraryGame.features` narrows the capabilities for one game (a
Versions control must not appear for a game with a single build). Absent means
all the plugin offers.

**Surfaces.** Every UI surface that depends on a capability (the registry names
them) renders only when the plugin offers it and, if the game lists `features`,
the game does too. When something is declined or unavailable, the reason is text
the plugin wrote (as `CloudStatus.message` will be for cloud saves); Platypus never
invents one.

**Optional methods.** The first `-32601` for an optional method is remembered
until the plugin process exits; Platypus doesn't ask again in that run. `-32002` is
never remembered.

## Verify and move (1.4)

Capabilities `verify` and `move`, protocol 1.4 and later. They were registered
for 1.1 before they shipped, so a plugin that settled on 1.3 or older is never
sent them. Both work on an installed game's folder: `installDir`, `from` and
`to` are the game's own folder, the one `library.list` reports as `installPath`.

### Verify

```
game.verify { id, installDir, jobId, repair }   -> {}   # job
job.done    { jobId, verify: { checked, damaged, missing, repaired } }
```

A check (`repair: false`) only reads. It counts the files it looked at
(`checked`), those that differ from the store's copies (`damaged`) and those
that are gone (`missing`). Platypus shows that report and asks the user; a repair
(`repair: true`) restores the damaged and missing files from the store and
reports what it restored (`repaired`) and what is still wrong after it
(`damaged`, `missing`). Platypus only sends a repair after a check found damage, so
a plugin may assume the user saw the report. `job.progress` reports the check
(`phase: "checking"`); `job.cancel` stops it, sending neither `job.done` nor
`job.failed`. The game must not be running (Platypus refuses otherwise).

A store that doesn't say how many files it looked at sends `checked: 0`, and
Platypus then names no count. One that doesn't tell missing files from damaged
ones counts them all as `damaged`.

### Move

```
game.move { id, from, to, jobId }   -> {}   # job
job.done  { jobId }
```

`to` does not exist yet; its parent folder does. Platypus has already checked that
the destination has room for the game, that it is not inside `from` and not a
system, home or Games folder, and that the game is not running. The plugin
moves the folder and rebases its own records, and sends `job.progress` while it
works. `job.cancel` before the folder is moved leaves the game where it was.

A plugin without `move` (or with the capability switched off) gets nothing: Platypus
moves the folder itself, then tells the plugin with `game.relocated` if it speaks
1.4. Platypus's copy goes to a staging folder next to `to` (`<to>.platypus-move`),
is checked name by name, kind by kind and size by size, and is renamed into
place. Only then is the old folder removed. A failure or a cancel removes the
staging copy and leaves the game where it was.

### Relocated

```
game.relocated { id, from, to }   -> {}   # optional, no capability
```

Sent after Platypus moved a game's folder itself, to a plugin that speaks 1.4. The
plugin rebases its records (its install path, its launch paths) from `from` to
`to` and answers `{}`; `-32602` means its records don't match `from`. A plugin
that doesn't implement it answers `-32601`, and Platypus keeps the move itself:
it still reports the old `installPath`, the library shows the new folder, and
launch paths are rebased on the way out. The method is not capability-gated.

## Versions

The `versions` capability (protocol 1.3) lets the user choose which version of
a game to install, hold it there, and go back to one they had. It is for stores
where that is possible: GOG's builds and branches, Steam's branches and
manifest ids, Epic's previously saved manifests. A store with one build leaves
it out, or leaves it off for a game through `LibraryGame.features`.

```
versions.list   { id, ledger?, pinned? } -> VersionList
versions.unlock { id, channel, password } -> { unlocked }    # optional
game.installSize / game.install / game.update { …, target? }
job.done { jobId, installed? }
```

`channel` is a moving pointer (a Steam or GOG branch); `build` is immutable.
The `features` flags for the capability are `channels`, `builds`, `password` and
`manual`: what this store can list, unlock and take typed. They only say what
the Plugins view shows; Platypus still handles any empty list.

```json
{
  "channels": [{ "id": "beta", "name": "beta", "description": "Release candidates.",
                 "updatedAt": "2026-09-30", "buildId": "25240193",
                 "requires": "none", "unlocked": true, "current": false }],
  "builds":   [{ "id": "58076094395251196", "name": "1.5 (CS) GOG 0.2", "publishedAt": "2024-11-05",
                 "channel": "beta", "source": "store", "available": true, "current": false }],
  "manual":   { "label": "Steam manifest ids", "hint": "one per depot, from SteamDB" },
  "links":    [{ "label": "Depots on SteamDB", "url": "https://steamdb.info/app/480/depots/" }],
  "updateAvailable": false,
  "pinned":   { "kind": "build", "id": "58076094395251196" }
}
```

- `channels[].requires` is `"none"` or `"password"`; `unlocked` says whether the
  password was accepted (Platypus shows a password form for the locked ones).
  `current` marks the channel the installed game follows. Both are optional.
- `builds[].source` is `"store"` (the store lists it), `"archive"` (it comes
  from Platypus's install history, `ledger`) or `"manual"`. Platypus marks them in the
  UI as "from the store", "from your install history" and "typed by you".
  `available: false` means the plugin knows the build but can't fetch it now;
  leave it out for `true`. `current` marks the installed build.
- `manual` asks the user to type something the store doesn't list (Steam: one
  manifest id per depot). `label` and `hint` are shown as written next to a
  text box (several lines allowed). Platypus's UI sends the text in
  `target.manual.input`, trimmed and at most 4 KiB, with its line breaks kept;
  parse it as your hint says. Other keys are allowed for callers that build a
  target themselves.
- `links` (optional, at most 10) point at a page that helps the user pick, such
  as a game's depots on SteamDB. Platypus only opens them in the browser (http and
  https only) and never fetches them.
- `updateAvailable` is relative to the pin: with a `pinned` in the request, whether
  the installed version differs from it; without one, whether a newer build
  exists. `pinned` in the answer is ignored: Platypus's own pin is authoritative.
- `ledger` (request) is Platypus's install history for the game, oldest first:
  `[{ store, game, build, channel?, versionName?, date, archiveRef? }]`. List the
  entries your store no longer lists as `source: "archive"` and say whether they
  can still be fetched. `archiveRef` is whatever you put in `installed`; Platypus
  never reads it (Epic: the saved manifest's name; Steam: depot → manifest ids).

**Target.** `game.install` and `game.update` carry `target` when the user (or a
pin) picked a version: `{ channel?, build?, manual? }`. A `channel` alone means
"that branch's current build"; a `build` is exactly that build (with a
`channel`, the build within it); `manual` is the typed values (`{ "input": "<text>" }` from Platypus's UI). Without `target`,
a fresh install uses the store's default; an update stays on the channel the game
was installed from (a build with no channel updates to the default). For a build
from the install history (`source: "archive"`) Platypus adds `archiveRef` to the
target: the reference it kept from that build's `installed`, as it was written
there. The UI never sends it: Platypus
refuses a target from the UI that already carries one. A pin makes Platypus send the same `target` on every
`game.update`, so `update` may be a downgrade. `game.installSize` takes the
same `target` so the free-space check is for that version. A target for a
locked channel is refused (`-32000` with a message the user can act on). Platypus
resends the same `target` with the same `jobId` when it resumes a job.

**Passwords.** `versions.unlock` validates a password and the plugin keeps it
in `PLATYPUS_PLUGIN_DATA`; answer `{ "unlocked": false }` (or `-32000` with a
message) for a wrong one. Platypus holds a password only for the length of that
call: it is never written to a job, the settings or the install history, never
logged, and a target never names one. A resumed job re-uses the stored unlock.
When the store later refuses a stored password, the plugin forgets it, so the
unlock form comes back. A store may hide a password branch from the channel
list entirely: `versions.list` shows it only after a stored password unlocks
it (still `requires: "password"`, now `unlocked`), and the UI offers a
free-text unlock for the hidden name.
Don't write the password to your log either. Don't implement the method when the
store has no passwords: it is optional and the first `-32601` is remembered.

**Ledger.** After a `job.done` that carries `installed`, Platypus appends
`{ store, game, build, channel, versionName, date, archiveRef }` to the game's
history (`install-history.json` in Platypus's data folder), so installing the same
build twice in a row refreshes one entry rather than adding two:

```json
{ "jobId": "…", "installed": { "build": "58076094395251196", "channel": "beta",
  "versionName": "1.5", "archiveRef": { "depots": { "481": "7845…" } } } }
```

Send `installed` for every install and update when the capability is on;
`build` is required, the rest optional. `archiveRef` is any JSON, at most 64 KiB.

**Pinning.** Platypus stores the pin per game (a `build` or a `channel`), passes it
as `target` on `game.update` (and on a reinstall), and hides the game's update
prompt while it is set. It does not ask you to know about pins, except through
`versions.list`'s `pinned` request field so you can compute `updateAvailable`.
"Return to latest" clears the pin; the next update stays on the installed channel.

**Safety.** Before installing a version other than the store's default, the UI
warns that cloud saves or online play may not match, and asks to confirm. Platypus
backs up nothing itself.

**Errors.** `-32602` for a missing `id`; `-32001` when the store needs a login;
`-32002` (with a message) when the store can't list versions right now.

## Install options (1.5)

The `install-options` capability (protocol 1.5) lets the user choose what an
install includes: a language, add-on content (DLC), optional packs, and on/off
toggles. Platypus shows them in the install dialog before the install starts, and
on an installed game under "Add-ons & options".

```
game.options { id } -> { groups: [
  { id: "language", label: "Language", kind: "select", values: [{ id: "en", label: "English" }], default: "en" },
  { id: "dlc", label: "Add-ons", kind: "multi", dlc: true, default: ["123"],
    values: [{ id: "123", label: "Season Pass", sizeBytes: 1048576, owned: true, installed: false },
             { id: "456", label: "Deluxe", owned: false, storeUrl: "https://store.example/deluxe" }] },
  { id: "packs", label: "Optional packs", kind: "multi", values: [...] },
  { id: "subs", label: "Subtitles", kind: "bool", default: false } ] }
game.install / game.update { ..., options: { language: "en", dlc: ["123"], packs: [], subs: true } }
game.installSize { id, options? } -> { downloadBytes, diskBytes }
```

- **Groups.** `kind` is `select` (one value; `default` is its id), `multi` (any
  number of values; `default` is the list ticked when the dialog opens) or
  `bool` (on or off; `default` is true or false, no `values`). A group with
  `dlc: true` is DLC: its values say whether the user `owned` them and whether
  they are `installed`. A DLC group ticks its installed values, or every
  owned value for a fresh install. An unowned value is shown
  greyed out, with `storeUrl` (an https link) when the store has one. Core
  ignores a group of any other `kind`, so a plugin can add kinds without
  breaking older Platypus versions.
- **Choices.** `options` has one entry per group: a value id for `select`, a
  list of value ids for `multi`, a bool for `bool`. Platypus sends the complete set
  it resolved (every group, defaults included). A value left out of a `multi`
  list is one the user switched off, so a plugin that can remove an add-on does
  so when it is left out of an update.
- **Owned DLC.** Platypus never installs an unowned DLC: it refuses to queue the
  install, and the dialog says why. A plugin refuses it too (`-32602`) if it is
  asked anyway. An unowned value that is already installed may stay in the list.
- **Remembered.** Platypus keeps each game's last choices and sends them on every
  later install, reinstall and plain update. A job keeps its options; when it
  is sized or starts, Platypus checks them against `game.options` again, so a
  resumed job sends what the store offers now (a DLC refunded while paused is
  left out). Options are sent only while the plugin offers them over 1.5.
- **Changing options on an installed game** is a `game.update` with the new
  `options` (and the pin's `target`, if any).
- **Free space.** `game.installSize` takes the same `options`, so the free-space
  check counts the chosen add-ons and packs.
- **Errors.** `-32602` for a missing `id`, or for a choice the store doesn't
  have. A game the store doesn't install gets an empty `groups` list.

## Social (1.6)

The `social` capability (protocol 1.6) gives the user the friends of the store's account: who is online, away or
playing what, and their own status. Platypus shows them in a small summary in the sidebar and, on click, a friends modal
with one section per store (In game, Online, Offline). Chat is the next section ([Chat](#chat-19)). Groups, friend
requests and rich presence are not part of it.

```
social.start {} -> {}                              turn the friends on: connect, then push as below
social.stop {} -> {}                               disconnect (idempotent)
social.state {} -> { connection, self, friends, invites? }   the current snapshot, as the pushes would have it (1.24 adds `invites`)
social.setStatus { state } -> {}                   the user's own status (optional)
social.setPlaying { id | null } -> {}              the game the user plays, null for none (optional)

social.connection { state, message? }              plugin -> Platypus notification
social.self { name, avatarUrl?, state }            the user's own profile and status
social.friends { full, friends: [Friend] }         the whole list (full: true) or changed friends (full: false)
social.invite Invite                               plugin -> Platypus notification: a game invite (1.24, see [Game invites](#game-invites-124))
Friend = { id, name, avatarUrl?, state, game?: { id?, title, storeId?, joinable?, connect?, lobbyId? }, lastSeen? }
Invite = { from: { id, name }, game: { id?, title, storeId }, kind: "connect" | "lobby", connect?, lobbyId?, at }
```

- **States.** A friend's `state` is `online`, `offline`, `away`, `busy`, `snooze`, `looking` or `invisible`. A
  connection is `connecting`, `online`, `reconnecting`, `replaced` (another session took the account), `offline` or
  `loggedOut`. `setStatus` takes `online`, `away`, `busy`, `snooze` or `invisible`; anything else is `-32602`.
- **Pushes.** The first push after `social.start` is `full`. An incremental push replaces the friends it names (by
  `id`) and adds new ones. It never removes a friend: a plugin that drops one sends the full list.
- **Games.** `game.id` is Platypus's key (`p.<plugin id>.<game id>`) when the game is in the user's library, and left out
  otherwise, when only `title` says what the friend plays. Platypus links the game when the key is in the library.
- **Joinable friends (1.24).** `game.storeId` is the store's raw game id even when the game is not in the library
  (what `game.id` leaves out); `game.joinable` says the friend can be joined right now, with the `connect` join
  fragment and/or the `lobbyId` to launch with (see [Game invites](#game-invites-124)). A plugin that negotiated
  older than 1.24 leaves these keys out.
- **Playing.** When a game of this plugin starts, Platypus sends `social.setPlaying { id }` with the store's game id (the
  part after `p.<plugin id>.`); when it stops, `{ id: null }`. Only plugins that offer the capability get it, and only
  for their own games, and only while the user keeps "Show what I'm playing to friends" on for the store (on by
  default). A game started while the friends are off is sent when they turn on. A plugin without the optional method answers `-32601`, which Platypus accepts. After the plugin
  process restarts, Platypus sends the running game again.
- **Lifecycle.** Platypus starts the friends of every plugin that offers `social` at launcher start, unless the user
  switched them off (on by default). It sends `social.stop` when they are switched off or Platypus quits. When the plugin
  process exits, Platypus restarts it after a backoff (2 s, doubling to 5 min) and calls `social.start` again. The wait
  starts again at 2 s only after a session that lasted a minute, so a plugin that crashes on start isn't restarted
  every 2 s. A `replaced` or `loggedOut` connection is not fought: Platypus stops restarting until the plugin reports
  `online` or `connecting` again, or the user restarts the friends (Reconnect, which switches them off and on).
- **Errors.** A store that can't change the status answers `-32601` to `setStatus`, and Platypus tells the user so.
  Before `social.start`, `social.state` answers offline with no friends.

## Achievements, playtime and redeem (1.7)

Capabilities `achievements`, `playtime` and `redeem`, protocol 1.7 and later.
Platypus shows the user's own progress, the playtime the store records and a
code redeemed in the store's own service. Unlocking achievements is never
offered: that is the game's job through the store's SDK.

```
achievements.list { id } -> { total, unlocked, list: [{ id, name, description, icon, hidden, unlockedAt?, globalPercent? }] }
playtime.list {}         -> { games: [{ id, minutes, lastPlayed? }] }
redeem.submit { code }   -> { message, titles?: ["…"] }
```

- **achievements.list** takes the store game id (`id`, as `game.launchSpec` does). `unlockedAt` is unix seconds and
  present only for an unlocked one; a store that can't see progress leaves it out everywhere. `globalPercent` is the
  share of players (0 to 100) and may be left out. `hidden` achievements are masked by core until unlocked, so a plugin
  may send their real name. When the progress is available it replaces the catalogue list of `game.details`.
  The game's `features` must include `achievements` when they are listed. Missing `id` is `-32602`.
- **playtime.list** covers the whole library in one call and is read at plugin start and after a play session
  ends (debounced). Core shows `max(local, store)` in the library and the game page, sorted by it, and never writes
  the store's value back. `lastPlayed` is accepted but not used yet.
- **redeem.submit** takes the code as the user typed it, trimmed, at most 128 characters, with no control
  characters. A rejected code is `-32000` with a message the user can read; a missing `code` is `-32602`. One
  submission runs at a time; Platypus logs only the first two and last two characters and the length.
  The `titles` are the games or items the store granted, when it names them.

## Family (1.8)

The `family` capability is the store's family group: its members, the games they lend
to the user, and a warning while the owner is taking a borrowed game back. Steam is
the first store with one; the others leave the capability out.

```
family.members         {}                 -> [Member]          # a list, no params needed
library.list           -> LibraryGame.sharedBy  -> { id, name }     # borrowed from that member
library.list           -> LibraryGame.copies, preferredCopy        # when the members' copies differ
family.setPreferredCopy { id, ownerId }   -> {}                 # the copy the user picks (optional)
game.launchSpec (in use)                  -> -32002 "Family member Ana is playing this game"
family.warning  { id, message, secondsLeft } (notification)
```

A member is `{ "id": "ana", "name": "Ana", "role": "adult", "avatarUrl": "https://…", "state": "online" }`.
`role` is `adult` or `child`; anything else is shown as none. `avatarUrl` must be http(s).
`state` is the store's own words. Platypus shows members as they come; members without an
`id` are dropped. Errors: `-32001` when the user has to log in, `-32002` when the family
can't be read right now.

`sharedBy` marks a borrowed game (the library shows "Shared by Ana" and the "Shared with me"
filter). It names the copy the game is played from now: the one the user picked, or the store's
default. Platypus uses it only while the game's `features` include `family`.

When several members lend the same game and their copies differ (DLC, a note, in use), the
entry also carries `copies` and `preferredCopy`. Each copy is
`{ "ownerId": "ben", "ownerName": "Ben", "dlc": [{ "id": "soundtrack", "name": "Soundtrack", "kind": "soundtrack" }],
"note": "…", "exclude": "…", "available": true, "inUse": false }`. A DLC's `kind` is `dlc` (the default), `soundtrack` or
`other`, and Platypus counts soundtracks apart in the comparison; an unknown kind is read as `dlc`. `exclude` is text the
store gives for what the copy doesn't lend (1.11), shown as it is. `ownerId` is required, `available` says whether the
copy can be borrowed now (an unavailable one is shown greyed out), `inUse` says whether someone is
playing it. `preferredCopy` is the `ownerId` the user picked, or absent/`null` for the store's
default. Copies are read only from a borrowed game: a game the user owns has no `sharedBy`, and
Platypus shows no picker for it, whatever `copies` it carries.
Steam-family plugins leave each copy's `dlc` out (issue #179): `GetSharedLibraryApps`
carries one entry per app (lenders as an id list) with no per-copy DLC — no `v2`,
no DLC entries even with `include_non_games`, and unknown params ignored — and other
members' licences can't be queried, while PICS (`extended.listofdlc`,
`common.parent`) and the store's app details list only the game's global DLC set.

`family.setPreferredCopy { id, ownerId }` records the user's pick. Platypus sends it only for a game
that is borrowed in the library, with a copy from `ownerId` that is listed and `available`; the
plugin answers `-32602` for an owner it doesn't list, and `-32002` for a copy that can't be picked
right now. The store keeps the choice (Echo keeps it in `PLATYPUS_PLUGIN_DATA`), and the next
`library.list` shows it. The method is optional: a plugin that lists `copies` without it gets
`-32601`, which Platypus notes once and stops asking. Platypus refuses the pick, without sending it,
when the family capability is off, the protocol is older than 1.8, or the game's `features` leave
`family` out. A borrowed game
that is in use answers `game.launchSpec` with `-32002` and a message for the user; Platypus
shows it and does not retry.

`family.warning` is raised while the owner is taking a borrowed game back (the store warns
the borrower, then disconnects them). `id` is the store's game id, `message` is shown as
it is (300 characters at most), and `secondsLeft` starts a countdown in the toast. Platypus
doesn't stop the game; the store does. Platypus takes the notification only from a plugin
whose `initialize` has said it offers `family` (before that, the manifest is only a guess).
The toast is shown only for a game in the user's library, and a warning without
`secondsLeft` leaves by itself after 15 seconds.

When a game has two or more copies, Platypus also compares them (computed by core, nothing for the plugin to send): each
copy is set against the preferred copy, or the copy with the most add-ons when none is preferred (ties go to the lower
`ownerId`). The counts say how many add-ons the copy has that the baseline lacks, how many the baseline has that the copy
lacks, how many both have, and the same three for soundtracks.

Owner exclusions, per-copy limits and parental limits are the store's rules. Platypus shows
the state the store reports and enforces none of them.

## Plugin settings (1.8)

The `settings` capability lets the plugin describe its own options and receive the
values the user picked: overlays ("Enable EOS overlay"), launch options, a store's
toggles. Core draws the form, so the plugin needn't write a UI, and it needn't persist
what it is sent.

```
settings.schema {}                -> { groups: [Group] }
settings.apply  { values, gameId? } -> {}
```

```json
{ "groups": [
  { "id": "overlay", "label": "Overlay", "description": "Applied when Echo launches a game.",
    "fields": [
      { "id": "eos-overlay", "kind": "bool", "label": "Enable overlay (example)", "default": false },
      { "id": "region", "kind": "select", "label": "Download region (example)", "default": "eu",
        "options": [{ "id": "eu", "label": "Europe" }, { "id": "us", "label": "United States" }] },
      { "id": "note", "kind": "text", "label": "Extra launch arguments (example)", "default": "", "placeholder": "-windowed" },
      { "id": "volume", "kind": "number", "label": "Bandwidth limit, MB/s (example)", "default": 5, "min": 0, "max": 10 } ] },
  { "id": "per-game", "label": "Per game",
    "fields": [ { "id": "game-overlay", "kind": "bool", "label": "Overlay for this game", "scope": "game", "default": true } ] }
] }
```

- **Groups and fields.** A group has an `id`, a `label`, an optional `description` and its
  `fields`. A field has an `id`, a `kind`, a `label` and an optional `description`. The
  kinds are `bool` (`default` true or false), `select` (`options: [{ id, label }]`, `default`
  an option id), `text` (`default`, `placeholder`) and `number` (`default`, `min`, `max`).
- **Scope.** `scope` is `plugin` (the default) or `game`. Plugin-wide fields show in the
  Plugins view. Game fields show on the game page of each game whose `features` include
  `settings`, and their values go to that game only: `settings.apply` carries `gameId`, the
  store's game id.
- **Unknown kinds are dropped**, with the group left empty, so a plugin can describe kinds
  an older Platypus doesn't show. A default of the wrong type is ignored (the field stays),
  and a repeated field id is dropped (the first one wins). A number default outside
  `min`/`max` is clamped into them; `min` above `max` drops both bounds; a text default
  over 4096 bytes is ignored.
- **Values.** `settings.apply` carries the whole set for its scope: every value the user
  set, and a field left out is at its default. Platypus checks each value against the schema
  first and refuses a save with a message for the user when a value has the wrong kind, is
  not one of the options or is out of range. A value for an id the schema doesn't have is
  dropped. Answer `-32602` for a missing `values` or a value you don't take. A save names
  only the fields the user changed; the others keep their saved values, and a field saved
  as nothing goes back to its default.
- **When Platypus sends them.** After each change, and when the plugin starts (once per run,
  after `initialize`), with the values saved so far that the current schema still takes.
  Saves and starts of one plugin run one after another. A plugin that persists them is fine
  too; it just answers the same way.
- **A plugin that refuses them.** If `settings.apply` answers an error, Platypus keeps the
  values saved and tells the user that they were saved but the plugin didn't take them. The
  form keeps what the user chose; it is not an error on the save.
- **No secrets.** Values are kept in Platypus's settings file as plain JSON. Passwords, tokens
  and anything else secret go through `auth.begin` and `auth.complete`, and stay in
  `PLATYPUS_PLUGIN_DATA`. A field of kind `password` or `secret` is not rendered: core drops
  it, and the conformance suite (`internal/plugtest`) rejects one in a plugin's schema.

## Chat (1.9)

The `chat` capability (protocol 1.9) lets the user read and answer the messages of friends, one to one. It needs the
`social` capability too: Platypus calls chat methods only on a plugin that offers both. Group chats, voice, images and
attachments, and searching the history are not part of it.

```
chat.history { friendId, before?, limit } -> { messages: [Message], more }
chat.send { friendId, text, clientId } -> { id, sentAt }   idempotent per clientId
chat.markRead { friendId, upTo } -> {}                      upTo is a message id
chat.unreadCounts {} -> { counts: [{ friendId, unread }] }  optional, 1.13: the unread snapshot

chat.message { friendId, message: Message }   plugin -> Platypus: a new message from a friend (or sent by the user elsewhere)
chat.typing { friendId }                       plugin -> Platypus: the friend is typing (optional, may be left out)
chat.unread { friendId, count }                plugin -> Platypus: unread messages from a friend, whenever it changes
Message = { id, from: "self" | friendId, text, sentAt }
```

- **Text.** `text` is plain UTF-8 and at most 4096 characters. Platypus refuses an empty or longer message before it reaches
  the plugin, and a plugin answers `-32602` to the same. Platypus shows text as plain text, never as HTML. A link is shown
  as text: only `http` and `https` links open in the browser, other schemes stay plain. Platypus cuts an incoming text down
  to 4096 characters rather than dropping the message.
- **Times.** `sentAt` is Unix time in milliseconds. Platypus shows messages in `sentAt` order, so a notification that
  arrives late is put in its place.
- **History.** `chat.history` answers `messages` of the conversation, oldest first. `before` is a message id: the
  page holds the messages older than it. `more` is true when older messages exist. `limit` defaults to 50; a plugin may
  answer fewer than asked.
- **Sending.** Platypus gives every message a fresh `clientId`. A plugin that gets a `clientId` it has already seen answers
  with the id and time of the first send, and does not send twice. Platypus reuses the `clientId` when it retries.
- **Retries.** A send that fails with a transport error (the plugin went away, the call timed out) is retried once. A
  JSON-RPC error answer is not retried: the message stays on screen as failed, and the user can send it again.
- **Read state.** Platypus clears a conversation's unread count when the user opens it and calls `chat.markRead` with the
  newest message it shows. `chat.unread` is the store's own count and replaces Platypus's.
- **Unread snapshot.** `chat.unreadCounts` answers the unread counts of every conversation at once, so the badges are
  right after a restart instead of waiting for the next message. Platypus calls it with `{}` once a chat-capable plugin
  is ready and logged in (at startup, and after a login), and applies each row like a `chat.unread` notification. It is
  optional and 1.13: Platypus sends it only to a plugin that negotiated 1.13 or later, and a plugin without it answers
  `-32601` (Platypus then asks no more for that run). A store that answers an error keeps today's behaviour: the badges
  still come from the `chat.unread` notifications alone.
- **Storage.** The store keeps the history. Platypus keeps the conversations the user opened in memory only, a bounded
  number of messages each, and nothing is written to disk. Message text never goes to the launcher's logs.
- **Gating.** Platypus sends no chat method when `chat` is off for the plugin, when the negotiated protocol is older than
  1.9, or when the plugin doesn't offer `social`.
- **Errors.** An unknown friend is `-32602`. A store that can't reach the friend answers an error, which Platypus shows.

## Compat (1.10)

Protocol 1.10 adds three optional fields to the answer of `game.details`. They
are metadata for the launcher's compatibility facts: the ProtonDB rating of a
game, its native Linux build, and the DRM facts the store states. No capability
and no new method: a plugin sends the fields it knows, and Platypus reads them only
from a plugin that negotiated 1.10 or later.

```
game.details { id } -> { ..., steamAppId?, platforms?, drm? }
drm = { drmFree?, onlineRequired?, launcher?, denuvoLikely?, notes? }
```

- **steamAppId.** The game's Steam AppID, as a string of digits, when the store knows it (for example a GOG or Epic
  game that is also on Steam). Platypus uses it to look up the ProtonDB rating. Platypus never matches a game by its title:
  without a `steamAppId` a game has no rating, unless the user sets one in the game settings, which wins over this
  hint. A value that isn't digits is ignored.
- **platforms.** The store's platform names: `"linux"`, `"windows"`, `"macos"`. A game with `"linux"` is shown as a
  native Linux game, not with a ProtonDB tier.
- **`drm`.** Every field is optional, and a missing field is unknown: Platypus shows no badge for it, and never a guessed
  one. `drmFree` true is "DRM-free"; `onlineRequired` true is "Online required"; `launcher` names the store launcher
  the game runs through (`"ubisoft-connect"`, `"ea-app"`, or any other name, shown as written); `denuvoLikely` true is
  "Denuvo likely", never "Denuvo", because it is an inference. `notes` is free text, shown on the game page.

Mapping hints for plugins, from their own store fields:

- Epic: `OwnershipToken` → `denuvoLikely`; `CanRunOffline` false → `onlineRequired`; `ThirdPartyManagedApp` →
  `launcher`.
- GOG: `drmFree` true by policy.

- **Gating.** Platypus reads the compat fields only when the negotiated protocol is 1.10 or later. An older plugin's
  `game.details` is read as before, and its compat fields are ignored.
- **Anti-cheat** is not sent by store plugins. The bundled `linux-compat`
  compat-facts provider reads the AreWeAntiCheatYet catalogue (MIT) and scans
  markers in an installed game's folder.

## Compat facts (1.17)

The `compat-facts` capability supplies store-independent compatibility facts in
batches. The core owns caching and background refresh; rendering never waits for
the plugin.

```json
compat.lookup { "games": [{ "id": "game-id", "store": "steam",
  "storeAppId": "620", "steamAppId": "620", "platforms": ["windows"],
  "installDir": "/games/example", "online": true, "protectionOnline": true }] }
  -> { "facts": [{ "id": "game-id", "badges": [{ "kind": "rating",
    "label": "Platinum", "tone": "platinum", "link": "https://example.test/",
    "source": "ProtonDB", "checkedAt": 1791589136 }], "links": [],
    "report": { "count": 343, "state": "rated", "tier": "platinum" },
    "notes": [], "ttlSeconds": 604800 }] }
```

Each input has a stable game `id`, its store and store app id, and optional
Steam AppID, platforms and install directory. Results correspond by `id`.
Badges carry a kind (`rating`, `verdict`, `protection`, `note`, or a more
specific source kind such as `anticheat`, `eos`, `drm-free`, `denuvo`,
`launcher`, `online` or `drm-removed`), label, optional detail, tone, link,
source and checked date.
Providers may return links and notes without badges. `wiki`, when present,
contains the PCGamingWiki title, page URL, fetched date and licence URL so the
UI can show the credit alongside those facts. `ttlSeconds` controls how long the core waits before
refreshing that game's answer. Matching to ProtonDB is by Steam AppID only;
titles are never used.

- **`installDir`.** The installed game's directory, when known. Providers may
  use it for local scans; it is not a request to read outside that directory.
- **`storeDRM`.** True when `game.details` supplied DRM facts. A provider can
  use it to avoid adding overlapping third-party DRM facts; removed DRM history
  can still be reported.
- **`online`.** Whether the rating sources (ProtonDB, Steam Deck) may be
  queried. The core sends false when offline or when "Fetch ratings online" is
  off. Providers return what they know without network access, including their
  cached network facts, and refresh local sources such as installed-file
  detection. The core stores that complete answer as an offline snapshot and
  asks again once online; providers own their source caches and combine cached
  and fresh facts themselves.
- **`protectionOnline`.** Whether the protection sources (PCGamingWiki,
  AreWeAntiCheatYet) may be queried. Same rules as `online`, with its own
  switch since issue #150 ("Fetch protection data online"); false when offline
  or when that switch is off, whatever `online` says. Added in 1.18: a provider
  that only negotiated 1.17 or earlier knows just `online`, and gates every
  source on it. Platypus then sends `online` as the intersection of both
  switches (`ratings && protection`) and stores that answer as fetched with
  both, so a switch the provider can't honour never makes it ask again in a
  loop. Such a provider gets neither source while either switch is off.

An optional `report` summarizes the provider's report count: `state` is
`rated`, `few` or `none`; `count` is the number of reports when known, and
`tier` is the provider's rating when `state` is `rated`. The core preserves
these fields in its cache so the UI can localize the summary.

## Media (1.12)

Protocol 1.12 adds the game page's media and richer facts to the answer of
`game.details`. No capability and no new method: a plugin sends the fields it
knows, and Platypus reads them only from a plugin that negotiated 1.12 or
later.

```
game.details { id } -> { ..., descriptionHtml?, website?, storeUrl?, languages?, controller?, requirements?, ageRating?, tags?, videos? }
requirements = { minimum?, recommended? }
videos = [{ url, thumbnail?, title?, mime? }]
```

- **descriptionHtml.** The store's long description as HTML. Untrusted: core
  sanitizes it to `p`, `br`, `ul`, `ol`, `li`, `b`, `strong`, `i`, `em`,
  `h2`-`h4` and `a[href https]` — no `img`/`iframe`/`style`/`script` — and the
  UI renders only that. The game page shows it collapsed with a "Show more".
- **requirements.** `minimum` and `recommended` are the store's system
  requirements, sanitized like `descriptionHtml` (or plain text). Shown as
  min/recommended tabs.
- **languages.** The store's supported languages as plain names
  (`["English", "French"]`). Shown in the details grid.
- **controller.** `"full"` or `"partial"` when the store states controller
  support; anything else is ignored.
- **ageRating.** Free text like `"12+"`. Shown in the details grid.
- **tags.** Plain tag names (store categories/genres). Shown with the genres.
- **website**, **storeUrl.** `https` URLs, opened in the browser. The store
  page opens in the embedded store view when available, else the browser.
- **videos.** Trailers/clips. `url` must be `https` (or the local art
  server's loopback http); `thumbnail` the same; `mime` is `video/mp4` or
  `video/webm` (guessed from the suffix when missing). Prefer mp4 480/max or
  webm; HLS-only entries are skipped. The media strip shows thumbnails;
  the lightbox plays with controls, muted, never autoplay with sound.

## Terms (1.11)

The `terms` capability (protocol 1.11) lists the agreements a store asks the user to accept before a game is installed:
an end user licence, a privacy notice, a sales note. Platypus shows them with a link to each, and the user accepts them or
doesn't. Platypus never accepts for the user.

```
game.details { id } -> { ..., terms: [{ id, title, url?, version }] }
game.acceptTerms { id, terms: [{ id, version }] } -> {}      optional: the store keeps acceptance too
```

- **Listing.** `terms` is read from `game.details`. Each term has an `id` and a `version`, and an optional `url`
  (`https` or `http`, shown as a link that opens in the browser). Platypus keeps the first of two terms with the same
  `id`, drops a term without an `id` or a `version`, and falls back to the id for a missing title. A game with no
  `terms`, or a store that doesn't answer `game.details` (`-32601`), has none. A `version` changes when the text does:
  a new version is a new term to accept, and an old acceptance doesn't count for it.
  Platypus sets `terms: true` when it reads terms (install dialog, gate). A plugin may skip terms without it, and with it
  must fail rather than omit terms it couldn't read.
- **Installs and updates.** Before a fresh install, and before an update, the install dialog lists the terms the user
  hasn't accepted (in their current version) and asks for "I accept" or Cancel. Platypus checks the same before it queues
  the job: an install or update with a term still unaccepted is refused, and nothing is sent to the store. A verify,
  a move or an uninstall asks for nothing. A job that was queued after its acceptance is not asked again when it starts,
  even if a term has changed since.
- **Acceptance.** Platypus records each accepted `(term id, version)` with the date, per game, in its own settings
  (`settings.json`). The Game settings show the accepted terms. Platypus accepts only the terms the store lists now, at the
  version it lists now: a dialog that is out of date can't accept a version that has changed, and is asked again.
- **Server-side acceptance.** A store that keeps acceptance itself implements `game.acceptTerms`, optional. Platypus calls
  it with the terms the user accepted, before it records them. `-32601` means the store doesn't keep one: Platypus keeps
  the record alone. Any other error stops the acceptance, which is not recorded. A store is never asked to accept a
  term the user didn't see.
- **Gating.** Platypus sends no `game.details` for terms, and no `game.acceptTerms`, when `terms` is off for the plugin,
  when the protocol is older than 1.11, or when the game's `features` leave `terms` out. A game whose terms can't be
  read (the store is down) can't be installed, and the install says so; retry later.
- **Install size.** `game.installSize` doesn't carry terms: Platypus reads them from `game.details` only, so the size
  stays a cheap call.

## Locale (1.14)

Protocol 1.14 gives plugins the user's language (issue #39), so store data
comes back translated where stores support it, and plugin UI text can be
translated. No capability: declaring 1.14 in the manifest is the opt-in.

```
initialize { api, protocols, locale } -> { ... }   locale is BCP 47 ("fr-FR", "fr", "en")
locale.changed { locale }                         notification, core -> plugin, no reply
```

- **initialize.** Platypus sends its supported versions plus `locale`, the
  effective BCP 47 tag (the launcher setting, else the first desktop
  language, else English). An old plugin ignores the unknown field; a new
  one localizes from it. The core also passes the locale to the stores
  itself (Steam `l=french`, GOG `locale=fr-FR`).
- **locale.changed.** When the user switches language, Platypus sends this
  notification to every running plugin that negotiated 1.14 or later.
  Plugins on older protocols get the new locale on their next start; the
  core never restarts a plugin for this. Library titles wait for the next
  rescan; the next game page fetches in the new language.
- **The recommended path** is that the plugin returns already-localized
  text for the locale it was given — the simplest for plugin authors, and
  the same for Go and Python. Keep a per-plugin `locales/<lang>.json`
  catalog the plugin loads itself, falling back to English key by key:
  ```json
  { "details_summary": "A tiny fake game…", "auth_instructions": "Type the code…" }
  ```
  ```go
  //go:embed locales/*.json
  var localeFiles embed.FS
  // text(key) looks up the current locale's table, else English.
  ```
  The echo plugin (`plugins/echo`) is the reference: `locales/en.json`
  plus `locales/fr.json`, two strings (`details_summary`,
  `auth_instructions`). The Steam plugin does the same with a small inline
  dict (`mode_note`, login errors). There is no core-side key resolution
  for plugin text in this phase: the plugin localizes, the core passes
  through.
- **Gating.** `locale` is sent to every plugin (old ones ignore it);
  `locale.changed` goes only to plugins that negotiated 1.14 or later.

## Offline launches (1.15)

Only the store plugin can guarantee that a game launches offline: some stores
need their own runtime, client or a cached licence/token. The core's job is to
never stand in the way (issue #44).

- **`LibraryGame.offline`:** `"ok"`, `"network"` or `"unknown"`. Absent means
  `unknown`. It says whether the game launches without a network. The core
  never disables Play because of it: an `"ok"` or `"unknown"` game shows
  nothing, while a `"network"` game shows a small "Needs a connection to
  <store>" chip while offline — and the plugin's own error is shown verbatim
  if the launch fails. The conformance suite rejects other values.
- **`cloudSync`** on `LibraryGame` (bool): the store itself syncs this game's
  saves. `gameHasCloudSync` uses it for plugin games, alongside the
  `cloud-saves` capability rule, so automatic backups skip such games.
- **`LibraryGame.lastPlayed`** (unix seconds, optional): when the store last
  saw the game run, for stores whose client launches games outside Platypus.
  The library shows the later of it and Platypus's own sessions.
- **The `local-art` capability.** A plugin offering it may return
  `file:///abs/path` in its art fields (cover, hero, banner, logo,
  screenshots and details art). The core rewrites each to
  `/platypus-art/<plugin-id>/<base64url(abs path)>` and serves it with
  `http.ServeFile`, `Cache-Control: max-age=86400` and `nosniff`. It refuses
  non-absolute paths, extensions other than jpg/jpeg/png/webp, and paths
  outside the plugin's own data folder (`PLATYPUS_PLUGIN_DATA`) and its
  declared `permissions.read` folders (checked after `EvalSymlinks`). Without the capability, `file://` is dropped, as before.
- **The manifest `gameIdPrefix`** (see above): optional, default
  `p.<plugin id>.`, only for bundled/first-party plugins. It lets the built-in
  Steam source move into its own plugin with byte-identical ids (issue #54).
- **`game.launchSpec`'s `executable` param** (see [Launching](#launching)).
- **`requires[].optional`** (see the manifest above): optional launch helpers
  are not reported as missing.
- **The core, offline.** Nothing the core does blocks a launch without a
  network: only `cloudBeforeLaunch` sits on the launch path, and while offline
  `cloud.status` is skipped with the note "cloud saves not checked: offline"
  (while online it is bounded by 5 s, and a network-class failure proceeds
  with the same note — never blocked). The push after the exit still runs. A
  `cloud.pull` that has started is not part of that bound: the game waits for
  it, and one that fails or is canceled asks the user. Background work skips
  its fetches while offline (compat ratings, online art lookups, game info, the save
  manifest refresh, chat/social/playtime refreshes). Each source's last good
  listing is kept in memory and in `<data>/library-snapshots/<source>.json`,
  so a failed source serves its games with a stale warning instead of hiding
  the library.

## Per-game status and notes (1.16)

A store may suggest where its users stand with a game, but only the user owns
their status and notes: Platypus stores both keyed by game id (issue #51) and
never writes them back — no `settings.apply` equivalent exists for them.

- **`library.list`'s `status`** (optional): the store's suggestion for the
  game, one of `"backlog"`, `"playing"`, `"finished"` or `"abandoned"`.
  Absent or anything else means no suggestion: Platypus drops unknown values.
- **`library.list`'s `userNotes`** (optional): the store's suggested notes,
  plain text (no markdown), at most 8192 bytes. Platypus drops longer ones.
- A hint only fills a field the user left empty: the user's own value or
  cleared field always wins. The conformance suite checks the vocabulary and
  the cap.

## Save context (1.17)

The `save-context` capability lets a store supply filesystem roots and the
Windows identity needed to expand save-backup paths. The core combines these
with its generic home, XDG, and install roots; savebackup itself has no
store-specific filesystem discovery.

```json
game.saveContext { "id": "store-game-id" } ->
  { "roots": { "steam": "/home/user/.local/share/Steam" },
    "storeUserId": "1234", "prefix": "/path/to/compatdata/123/pfx",
    "windows": true, "proton": true, "winUser": "steamuser" }
```

All fields are optional. Root values and the prefix must be absolute paths.
Return the store's user id only when it can be resolved unambiguously. The
core validates paths before expanding or serving them.

`clientLaunch` (`LibraryGame.clientLaunch`, 1.17) is an optional boolean saying the store
client must launch this game and owns its compatibility data. The core uses
this generic fact to omit client-owned prefixes from its prefix picker and
refuse prefix presets. It is persisted in library snapshots. Set it on every
game whose launch spec is a `store-client` or [wine-client](#wine-clients-120) one: it
has no prefix of its own, and without the flag Platypus reads the missing one as
damaged once the game was played.

For backward compatibility, the local-art route also accepts relative
slash-separated paths from older snapshots. The path must be local and resolve
under a declared `permissions.read` folder; traversal and absolute paths are
rejected.

## News (1.19)

Protocol 1.19 adds one optional field to the answer of `game.details`: the
game's own news, as links the game page opens. A plugin sends it only when it
has some, and Platypus reads it only from a plugin that negotiated 1.19 or
later.

```
game.details { id } -> { ..., news? }
news = [{ title, url, date? }]
```

- **news.** Up to 5 entries, newest first. `url` must be `https`; Platypus drops
  anything else. `title` is plain text, at most 200 bytes, and is the link's
  label. `date` is the store's publish time in Unix seconds and may be absent.
- **Failure is absence.** The store's news source may be unreachable or slow:
  then the plugin sends no `news` (or its last cached answer), and the game
  page simply shows no links. A news failure never fails `game.details` and
  never surfaces as an error.
- **No account.** News is public store data: the plugin uses no login, token or
  account id for it. Caching and refresh are the plugin's business; the core
  keeps the answer with the rest of the game details.

## Download limit (1.21)

Protocol 1.21 adds one optional param to `game.install` and `game.update`: the
user's global download speed cap, an integer in bytes per second. A verify that
repairs also downloads, so `game.verify` with `repair: true` carries it too.

```
game.install { id, installDir, jobId, ..., downloadLimit? }
game.update  { id, installDir, jobId, ..., downloadLimit? }
game.verify  { id, installDir, jobId, repair: true, downloadLimit? }
```

- **When it is sent.** Only to a plugin that declares 1.21 or later and negotiates
  it, and only when the user set a cap (Settings → Downloads). Unlimited sends
  nothing: the param's absence means "no cap", not "zero bytes".
- **What to do with it.** Hand it to the process that downloads the files, as a
  rate cap for the whole job (all depots, chunks or files together). A plugin
  whose downloader has no rate control must not fake one: ignore the param and
  keep downloading at its own pace.
- **Not a promise about a running job.** Platypus reads the setting when it
  starts the job; changing it mid-download affects the next install or update.
- **Not on the wire anywhere else.** `game.installSize` and the rest carry no
  `downloadLimit`; a plain verify (no repair) has nothing to cap.

## Workshop (1.22)

The `workshop` capability lists a game's subscribed Workshop items and brings
their files onto disk. Subscribing and unsubscribing are account writes and
are not offered yet: the plugin only reads the account's current
subscriptions.

```
workshop.list { id } -> [{ id, title, previewUrl?, sizeBytes?, updatedAt?, installed, needsUpdate, placementKind?, placementPath? }]
workshop.sync { id, installDir, jobId } -> {}
```

- **workshop.list** takes the store game id (as `game.launchSpec` does) and
  returns every item the user is subscribed to for it, newest first. `id` is
  the store's item id, as a decimal string (a Steam published-file id is a
  64-bit number, so don't send it as a JSON number). `title` is plain text.
  `previewUrl` must be http(s); Platypus drops anything else. `sizeBytes` is
  the item's current download size and `updatedAt` its last update in Unix
  seconds; either may be absent. `installed` says the item's content is on
  disk and `needsUpdate` says an update was published since it was written —
  both are the plugin's own knowledge of the files it synced, never a guess.
  answers `[]`, not an error. Since 1.22 (no bump: optional only), an item may
  also carry `placementKind` and `placementPath`: where the plugin puts this
  game's content. `placementKind` is `steam-library` (the store client's
  `steamapps/workshop/content` layout), `install-subfolder` (a folder inside
  the game folder) or `client-only` (the Steam layout, but the game only sees
  the items when it runs through the store client). `placementPath` is the
  display path: relative to the game folder, or to the Steam library root
  for the Steam layout — never an absolute path. Both are absent for games
  with no placement rule; readers ignore unknown values.
- **workshop.sync** is a job like `game.update`: it downloads or updates every
  subscribed item's content for that game. `installDir` is the game's own
  folder (`library.list`'s `installPath`), and the plugin decides where inside
  it (or beside it) the store's runtime expects Workshop content (a small
  per-app placement table, Steam's #214, covers the games that don't follow
  the default layout). Platypus
  sends `jobId`, reports progress through `job.progress` and the outcome
  through `job.done`/`job.failed`; `job.cancel` stops it. A repeated `jobId`
  starts no second copy. A game that isn't installed fails with a readable
  `-32000`; a store with nothing subscribed for it answers `job.done` and
  writes nothing.
- **Gating.** A plugin that negotiated 1.21 or older never receives these
  methods, and the game page shows no Workshop section.

## Client-run commands (1.23)

For stores whose own Windows client owns installs (Ubisoft Connect runs its
games from its own prefix), `game.install`, `game.update` and
`game.uninstall` may answer a client command for the core to run, instead of
starting the work themselves:

```
game.install { id, installDir, jobId, ... } -> { clientRun, clientOwnsLocation?, size? }
game.update  { id, installDir, jobId, ... } -> { clientRun, clientOwnsLocation?, size? }
game.uninstall { id, jobId }               -> { clientRun, clientOwnsLocation?, size? }
clientRun = { exe, args?, env?, redact?, isolation? }
```

- **`clientRun`.** The client executable and its arguments (a `uplay://`
  URL): the core validates the exe like a `client.setup` exe (an absolute or
  `C:\` path, present now, inside the client's prefix or an allowed folder,
  with the same env denylist) and runs it under the runner in the pinned
  client prefix as part of the same job — the session log, the cancel (kill
  plus `wineserver -k`) and the launch holds all work like a client setup.
  The core does not end the job when the command exits: the plugin still owns
  the job and ends it with `job.done` / `job.failed` from its own watch of
  the client's on-disk state (bounded; a readable failure on timeout).
  `job.cancel` stops the command and is forwarded as usual. An older
  plugin's `clientRun` answer is rejected with a readable error.
- **`clientOwnsLocation`.** The client owns the install location and the
  job's `installDir` doesn't apply: the core passes `installDir` as usual but
  skips creating or claiming it, and the game's path is whatever the next
  `library.list` reports. Without it the core uses `installDir` as for any
  other install. Say it before any install too, with the `clientOwnsLocation`
  feature of `install` in `initialize`: the install dialog then offers no
  folder, which the client would ignore.
- **`size`.** The download bytes for the free-space check. Without it the
  check is skipped.
- **Holds.** While a clientRun job runs, the client's games refuse to launch
  (the same hold as a client setup), and a second clientRun or setup for the
  same client waits or is refused with a readable error.
- **Gating.** Only a plugin that negotiated 1.23 or later may answer
  `clientRun`; an older plugin keeps answering `{}` once its own work starts.
- **`isolation`** (1.26). Runs the command isolated, its pages optionally
  bridged; the bridge's `client.bridgeState` carries the job's `jobId`. See
  [Isolated clients](#isolated-clients-126).

### Client launch status (1.18)

Between a client launch and the game's first process, the core calls
`game.clientStatus` every 2 seconds (5-second limit per call) so the Play
button can say what the client is doing. `state` is one of:

| State | Effect on the launch |
|---|---|
| `updating`, `shaders`, `downloading`, `validating` | The start deadline moves with the work, up to 2 hours from launch. |
| `launching`, `running` | Shown; the start deadline keeps running. |
| `idle` | After any of the working states, the game has 25 seconds to appear before the launch fails with "finished its work but didn't start the game". |
| `signin` (1.23) | See [Waiting for sign-in](#waiting-for-sign-in-123). |

`progress` is 0 to 1 (a value outside is dropped); `bytes` and `total` are
optional. An error, or a state not listed here, counts as no answer.

### Waiting for sign-in (1.23)

While a wine-client launch is pending, the client may be up without the game:
a first-run self-update, or sitting at the sign-in screen. `game.clientStatus`
reports that wait with the `signin` state (protocol 1.23): the client is up,
the game isn't, the user must act in the client (sign in, accept terms,
confirm a dialog). While `signin` is reported the start deadline is paused
(extended each poll like `updating`), with an overall ceiling of 30 minutes
from launch so a forgotten window doesn't track forever. The UI shows
"Waiting for you in <client>" on the Play button, with the plugin's `label`
when given.

## Isolated clients (1.26)

A store client whose web UI exposes an unauthenticated DevTools port (CEF's
`127.0.0.1:9222`) must never run on the host's network: anything that reaches
the port controls the signed-in client. A plugin that negotiated 1.26 may ask
for its client to run isolated, and drive the client's pages through the core
over that DevTools, from inside the isolation only.

`isolation` is an optional field of a wine-client launch spec, a `clientRun`
and a `client.openSpec` answer:

```json
"isolation": {
  "network": "private",
  "bridge": {
    "port": 9222,
    "target": "https://connect.cdn.ubisoft.com/overlay/",
    "observer": "if (!window.__seen) { window.__seen = 1; /* ... */ }",
    "page": { "url": "https://connect.cdn.ubisoft.com/overlay/platypus/min.html", "html": "<!doctype html>..." }
  }
}
```

- **`network`.** `"private"`, the only value: the client runs in its own
  user, network and PID namespaces (`unshare --user --map-current-user --net
  --pid --fork --kill-child=SIGTERM --mount-proc --propagation slave`, the
  user's uid mapped to itself), with outbound network through `pasta` (no
  inbound port forwards, the gateway not mapped to the host, and only DNS
  reaching the host's loopback; when the host's resolver is a stub there,
  like systemd-resolved's 127.0.0.53, the run sees its own
  `/etc/resolv.conf`, naming pasta's `--dns-forward` address, and an
  otherwise empty folder where systemd-resolved, NetworkManager or
  resolvconf keeps that file under `/run`, so the host can replace its own
  during the run). Nothing outside the namespace can connect to
  a port the client opens, and the core opens no listener or socket outside
  it. The client's processes see the same files, display and user as a plain
  run, and a `/proc` of their own PID namespace (Wine's server opens
  `/proc/<pid>` with the pids its processes report); mounts made on the host
  later still show up inside.
- **Lifetime.** A helper (the core's own binary) is PID 1 of the namespace
  and starts the client command in its own session. The isolated run lasts
  as long as the client command and what it leaves behind: when it exits on
  its own, that gets up to 5 minutes to finish (Wine's server saving the
  prefix, an updater the client handed over to), then the helper exits and
  the kernel kills every process left in the namespace; `pasta` goes with
  it. Stopping or canceling the run (a `job.cancel`, the shutdown), then or
  before, sends SIGTERM to the client command's process group, waits 5
  seconds at most, and ends the namespace the same way. When the core
  exits, so does the helper, and the namespace with it. The helper never
  signals a process it didn't start; processes outside the namespace are
  never touched. A client that hands the game to a process the command
  doesn't wait for takes that process down at that bound: make the command wait
  (for example on `wineserver -w`) while the game should run, and quit the
  client cleanly (its own shutdown, over the bridge) before stopping the run
  when it can.
- **No fallback.** Isolation that can't start refuses the launch, job or open
  with a readable error and never runs the client on the host network:
  `client.isolationTool` (`unshare` or `pasta` isn't installed) or
  `client.isolationBlocked` (the system blocks unprivileged user namespaces).
  Ubuntu 23.10 and later block them by default through AppArmor
  (`kernel.apparmor_restrict_unprivileged_userns=1`), so that is what Ubuntu
  24.04 users get; an administrator can allow them (an AppArmor profile that
  grants `userns`, or that sysctl set to 0). The UI says so, and names the
  sysctl. An `isolation` from a plugin that didn't
  negotiate 1.26, or on a direct or store-client launch, is refused as a
  broken spec.
- **`wine`** (optional). `"plain"` runs the client with the runner's own
  Wine instead of umu or the Proton script (see `runner.wrap`): the Proton
  build the runner picks lends its `files/bin/wine` and `wineserver`, in the
  prefix's Wine folder, with none of Proton's environment
  (`WINEDLLOVERRIDES`, `PROTON_*`, the Steam Runtime container). Everything
  the client starts inherits that environment: games a client launches run
  under the same plain Wine, outside the Steam Runtime, with the prefix's
  own registry settings (DLL overrides) deciding what DXVK does. Leave it
  out to run the client like any other.
- **`bridge`** (optional). Drives the client's pages over its DevTools on
  `port`, which the client opens on the namespace's loopback (its own flag,
  part of the plugin's `args`). `target` (an absolute http(s) URL, at most
  2048 bytes) is the URL prefix of the page target the bridge drives: the
  newest page whose URL starts with it. `observer` (at most 256 KiB) is a
  script the core injects into every new document under `target` before the
  page's own scripts, and into the page already loaded when the core
  attaches. It runs inside a function: set what must last on `window`, and
  guard it, since it may run twice in one document. `page` is the page the
  core serves on demand: `url` (absolute, under `target`) and `html` (1 byte
  to 1 MiB); without it `client.bridgeSwap` fails.

The bridge speaks notifications both ways, correlated by `callId` (a plugin
can't send the core requests):

```
client.bridgeState  { run, state, jobId? }                        core -> plugin: "started", "attached", "finishing", "closed"
client.bridgeEvent  { run, data }                                 core -> plugin: a page called window.__platypus(data)
client.bridgeCall   { callId, run?, function, args?, timeoutMs? } plugin -> core
client.bridgeSwap   { callId, run?, timeoutMs? }                  plugin -> core
client.bridgeStop   { callId, run? }                              plugin -> core
client.bridgeResult { callId, value?, error? }                    core -> plugin: one per call, swap or stop
```

- **Runs.** Each isolated start with a `bridge` is a run with its own `run`
  id: `started` comes before the client starts (with the clientRun's `jobId`,
  if any), `attached` each time the core reached the DevTools and put the
  binding and the observer in place (again after the client restarted its
  DevTools), `finishing` at most once, when the client exited by itself (not
  on a stop) and the run lasts for what it left behind, and `closed` once,
  when the run is over. A call or swap names its `run`, or goes to the
  plugin's newest run when it leaves `run` out. Ignore a `state` you don't
  know.
- **Finishing.** The client may have handed over to its updater, which must
  not be killed in the middle of a copy: stop the run's timers, don't take
  the silence for an expired session, start no second client, and wait for
  `closed`. It always comes: the core bounds what the client left (5
  minutes, see Lifetime). Often it follows at once.
- **Events.** `window.__platypus(data)` (a string) is a function the core
  binds in every page under `target`: each call reaches the plugin as
  `client.bridgeEvent`, in the order the pages made them. A page elsewhere
  has no such function, and anything it sends is dropped. So is an event
  over 8 MiB.
- **Calls.** `client.bridgeCall` runs `window[function](...args)` in the
  driven page (awaiting a returned promise) and answers its JSON value as
  `value`; `args` are JSON values. A call made before `attached` waits for
  it within its timeout. `client.bridgeSwap` navigates the driven page to the
  bridge's `page.url`; the core serves `page.html` for that URL itself and
  answers once the page loaded (the observer runs in it, like in any page
  under `target`). Calls and swaps run concurrently: correlate by `callId`
  (1 to 128 characters; a request without one is dropped), and expect a
  result before or after the events the call caused.
- **Stop.** `client.bridgeStop` stops the run like a canceled command (its
  process group: the client, everything in the namespace, then `closed`)
  and answers once it did. On a `finishing` run it stops nothing: it answers
  once the run ended, or `-32002` after `timeoutMs`. It is the backstop for a client that didn't quit
  when the plugin asked it to through its own UI; a plugin must not send it
  while a game the client started still runs. A `clientRun` job outlives a
  run stopped this way: its exit status says nothing, and the plugin still
  ends the job (within 2 minutes, or it fails).
- **Timeouts.** `timeoutMs` defaults to 30000 and is capped at 600000.
- **Errors.** `error` is `{ code, message }`: `-32002` when there is no run,
  the client is still starting, the DevTools never came up, the call timed
  out, or the client exited during the call; `-32000` when the page function
  threw (the message is the page's); `-32602` for a call without `function`
  or with a negative `timeoutMs`.
- **A launch's run.** The core stops the run of a launch whose game never
  started (the start timeout, or an idle client), and of one whose plugin
  exited before its game ran, unless it is `finishing`: only the user's stop
  and a `job.cancel` end that one, a `clientRun`'s too (its job still fails
  when the plugin exits). A run left with a running game by its plugin
  counts as that game until its client exits or the user stops it: nothing
  reports the game's own end any more, and the session's message says so. Stop
  then ends the run as soon as the game closed.
- **Exit.** Every call admitted before the client exited is answered before
  `closed`; calls after it get `-32002`.
- **Logs.** Bridge payloads (events, call arguments and values, the page)
  carry tickets and session ids: the core never logs them, only method
  names and sizes. The client's own output goes to its session log as usual.

### Job terms (1.26)

[Terms](#terms-111) are listed before anything is queued. A store client
that shows its licence only in the middle of an install (Ubisoft Connect,
after the language and folder steps) sends it from the running job instead:

```
job.terms         { jobId, terms: [{ id, title, version, text }] }   plugin -> core
job.termsAccepted { jobId }                                          core -> plugin
```

- **Showing.** The running job carries the terms until the user answers;
  Platypus shows each `text` (plain text, at most 1 MiB) with its `title` and
  `version`. One to 8 terms; `id`, `version` and `title` at most 256 bytes.
  Terms Platypus can't show fail the job.
- **Answer.** Accepting records each (id, version) for the game, like the
  [Terms](#terms-111) acceptance, and sends `job.termsAccepted`; only then may
  the plugin accept the licence in the client. Refusing, or closing the
  dialog, cancels the job (`job.cancel` as usual). A version the user already
  accepted for the game is answered at once, without asking again.
- **Waiting.** The plugin bounds its own wait and fails the job readably when
  nobody answers. `job.terms` from a plugin below 1.26 is ignored.

## Library refreshes (1.27)

Some stores' libraries can only be read by their own client (Ubisoft Connect
encrypts its caches on disk). The plugin keeps what the client last answered
and lists that; the core runs the client once, hidden, when a new answer is
needed.

```
initialize          -> { ..., features: { "library": { "clientRefresh": true } } }
library.list        -> { games, refreshedAt? }
client.refreshSpec  { prefix, jobId } -> { exe, args?, env?, redact?, isolation? }
job.done            { jobId }                  plugin -> core
job.failed          { jobId, error, code? }    plugin -> core
```

- **Opting in.** The `clientRefresh` feature of `library`, from a plugin that
  negotiated 1.27 or later. Platypus never sends `client.refreshSpec` to any
  other.
- **`refreshedAt`.** When a run of the client last read the list, in Unix
  seconds (0 when that isn't known). Leave it out when the list needs no run
  to be current.
- **When.** Platypus asks for a run by itself when `library.list` answers
  `-32002` (there is no list to show) or a `refreshedAt` more than 7 days old
  (1 day while automatic updates are on: only the client knows of an update),
  and when the user presses "Refresh library" on the plugin card. By itself it
  stops at the first run that fails or leaves the list as old as it was: only
  the user starts another, until Platypus restarts or a later `refreshedAt`
  says that the client read the list since (for a launch, say), which also
  drops the failure. It also waits, for the next time the library is listed,
  while the machine is offline or any game runs.
- **Holds.** No run starts while the plugin has a running job, a game session,
  a client command or its client open; the user's request is refused with the
  reason. During the run, the plugin's queued jobs wait and start once it is
  over; launches and opening the client are refused, with "try again in a
  moment". That is every launch of the plugin's games, direct ones included:
  Platypus refuses before it asks for the launch spec. A run is never stopped
  to make room for any of them: a client killed while it signs in can lose the
  session the user saved.
- **`client.refreshSpec`.** Answers the client command, in the shape of a
  `clientRun`: Platypus validates it the same way and runs it in the client's
  `prefix`, isolated when it says so. Its bridge states carry the `jobId` (see
  [Isolated clients](#isolated-clients-126)). The command must show no window,
  and exit once the library is read. `-32002` means "not now" (the client isn't
  set up, nobody signed in to it yet, it is open, a run of it isn't over):
  nothing failed, and Platypus may ask again at the next listing. Look for a
  client that still runs in the prefix before every answer: Platypus knows only
  the ones it started, and stopping the run stops the prefix's wineserver. Any
  other error is a failed refresh.
- **`jobId`.** It names this run only and is in no queue: there is no
  `job.cancel` and `job.progress` is ignored. End it with `job.done` once
  `library.list` answers the new list and the client is gone, or with
  `job.failed`; `code: -32001` says that the user has to sign in to the client
  again, which Platypus says in its own words, with where to do it. Either wins
  over how the command exited; without one, the refresh fails 2 minutes after
  the exit. Platypus stops a run after 15 minutes, when the plugin exits or is
  turned off, and when it quits.
- **After.** Platypus lists the library again. Until then the store shows that
  its library is being read, in place of its `-32002` message.

## Launch choices (1.28)

Some games have several launch entries: DirectX 11 or 12, Vulkan, 32- or
64-bit, single- or multiplayer, a benchmark. The plugin lists them, Platypus
asks the user which one to start, and the pick comes back in the launch.

```
game.launchChoices { id }                  -> { choices: [{ id, label, detail? }], default? }
game.launchSpec    { id, ..., choice? }    -> LaunchSpec
```

```json
{ "choices": [
    { "id": "0", "label": "Goose", "detail": "DirectX 11" },
    { "id": "1", "label": "Goose (DX12)", "detail": "DirectX 12" } ],
  "default": "0" }
```

- **`game.launchChoices`.** An optional method of `launch`. `id` (at most 256
  bytes) names the entry for good: Platypus saves it, so it must mean the same
  entry after an update or a restart. `label` is the store's own text, `detail`
  an optional hint the store gives ("DirectX 12", "64-bit"). `default` is the
  entry a launch without `choice` starts, exactly; leave it out when that
  launch starts none of them (it adds no arguments, say, and every entry has
  some). List only the entries this install can start on this machine, the one
  to suggest first: Platypus reads the first 50, and moves `default` before them.
- **Answer from what the plugin already knows.** The user waits on Play:
  Platypus asks at every launch, gives it 5 seconds, and starts the game without
  asking when there is no answer. No network call, and an empty list when
  the store hasn't told yet.
- **Nothing to ask.** Zero or one entry, or a game with the user's own
  executable (`executable`, 1.15): Play starts the game at once, with the saved
  pick when that is the one entry left.
- **The pick.** Platypus asks at Play when a game has two entries or more, until
  the user saves a pick: one of the entries, or the store's default whatever
  that is. The game's settings change it, or have Play ask every time again. The
  join of a [game invite](#game-invites-124) never asks: it takes the saved
  pick, or the default.
- **`choice`.** The `id` of the entry to start, in every kind of launch,
  previews and `via` included. Left out, the plugin starts the store's default,
  exactly as before 1.28. A saved pick the plugin no longer lists isn't sent,
  and stays saved in case the entry comes back. When Platypus couldn't read the
  list, it sends the saved pick as it is: start the default for an `id` you don't
  know, never an error.
- **Gating.** Platypus sends neither the method nor `choice` to a plugin that
  negotiated 1.27 or older, and an older Platypus sends neither to any plugin:
  the default starts, and nobody is asked.

## Client-run checks and cancels (1.29)

For stores whose client also checks and repairs its games (Ubisoft Connect).

```
game.verify { id, installDir, jobId, repair } -> { clientRun, clientOwnsLocation? }
```

- **`game.verify`** may answer a `clientRun` like `game.install` does
  ([Client-run commands](#client-run-commands-123)): the same validation,
  isolation, bridge and holds, for a check and for a repair. The plugin still
  ends the job with `job.done { jobId, verify }`. A plugin that negotiated 1.28
  or older can't: its job fails with a readable error. Declare `verify` in
  `initialize` only when a run can happen, or answer `game.verify` with why
  it can't.
- **`job.cancel` comes first.** For a job whose `clientRun` command runs, the
  core sends `job.cancel` before it stops anything, so the plugin can pause the
  client's download (or cancel its check) and ask it to quit, over the bridge.
  Answer at once, then do that. The core waits up to 20 seconds for the run to
  end by itself, then stops it like before. When the client can't be asked (its
  page isn't up yet, or doesn't answer), send `client.bridgeStop` instead of
  letting the user wait. A command with no `bridge` is stopped right after
  `job.cancel`: the plugin has nothing to quit it with.
- **Pause.** A pause is that same cancel, followed later by the same method
  with the same `jobId`: what the client downloaded must still be there. It
  comes only once the paused run is over (its `closed` was sent), and so does
  every other job of the plugin, even if the user resumes at once. Other
  plugins' jobs don't wait. An automatic update also waits while the client is
  up for a launch; one the user asks for is refused then.
- **Gating.** For a plugin that negotiated 1.28 or older, the core stops the
  command first and sends `job.cancel` after, as before.

## Game invites (1.24)

Protocol 1.24 carries a friend's game invitation to the launcher: who invites
the user to what, and how to join them. Sending an invitation is not part of
it; neither is Remote Play Together (a stream invitation, not a join).

```
social.invite { from: { id, name }, game: { id?, title, storeId },
                kind: "connect" | "lobby", connect?, lobbyId?, at }
```

- **What it is.** `kind: "connect"` joins with the `connect` command-line
  fragment; `kind: "lobby"` joins the `lobbyId` Steam lobby through the game's
  store client. `at` is Unix seconds.
- **Join shapes.** Only these exact token shapes ever reach an exec; anything
  else is refused with a readable error before anything runs:
  `+connect <host>[:<port>][/password]` (hostname/IPv4 or bracketed IPv6,
  port 1-65535, optional `+password <pw>` instead of the `/pw` suffix),
  `+invite <uint64>` (optionally `+invite <uint64> -launchsource2`), and
  `+connect_lobby <uint64>` (a Steam lobby id, 1-20 digits). `+exec`,
  `-insecure`, extra tokens, paths and every other form never launch.
- **One per friend.** The plugin keeps one pending invite per friend (newest
  wins) and treats the same friend, game and fragment inside 120 s as a
  repeat: stores push the same invitation over several channels at once.
  `social.state` carries the pending invites so a UI restart does not lose
  them; Platypus does the same one-per-friend merge on its side.
- **Expiry.** A pending invite lives 15 minutes: the helper, the core and the
  UI agree on the window, and the core is the authority that drops it. When
  the inviter stops playing that app, the join is gone with it.
- **Caps.** An over-long `connect` (over 256 characters), `storeId` or
  `lobbyId` (over 64 each) drops the invite at the boundary, never clipped.
  An invite with no friend, no game, a kind its field doesn't match, or
  neither `connect` nor `lobbyId` is dropped the same way.
- **Gating.** Platypus takes `social.invite` only from a plugin that
  negotiated 1.24 or later, and only about a friend on that plugin's own
  list; anything older or stranger is dropped where it arrives.
- **Privacy.** Invites and join fragments are other users' data: they stay in
  memory and out of the launcher's logs (join arguments never reach a session
  log line). The plugin persists no invite text, only what the friends list
  already keeps.

## Out of scope

Plugins may only install and launch what the user's own account is entitled to,
through the store's own APIs. No DRM or licence circumvention, and no Steam API
emulators.
