# Plan: store plugins and launcher-free installs

Status: shipped, except the bubblewrap sandbox for store plugins, which isn't
started. The protocol is in [docs/plugins/protocol.md](../plugins/protocol.md).

## Goal

1. Anyone can add support for a store or launcher without touching Platypus's core.
2. Platypus can install, update and uninstall games the user owns **without the store's
   official launcher**, where the store allows it through its own APIs and the user's
   own login.

Non-goal: bypassing DRM, licence checks or ownership. A plugin downloads what the
user's account is entitled to, nothing else. Games with launcher-bound DRM (Denuvo,
Ubisoft Connect, EA app) still need their launcher at runtime; the plugin can say so.

## Prior art

Heroic Games Launcher already does launcher-free installs on Linux by driving
open-source CLIs, which proves the approach and gives us ready-made backends:

| Store  | CLI                     | Auth                    | Install without launcher |
|--------|-------------------------|-------------------------|--------------------------|
| Epic   | legendary               | browser login → code    | yes                      |
| GOG    | gogdl (Heroic)          | browser login → code    | yes (DRM-free)           |
| Amazon | nile                    | browser login           | yes                      |
| Steam  | SteamCMD / DepotDownloader | Steam login + Steam Guard | yes, but the game still needs the Steam client running for Steamworks |
| Itch   | butler                  | API key                 | yes                      |

## Design: out-of-process plugins over JSON-RPC

A plugin is a directory with a manifest and an executable. Platypus starts it and talks
JSON-RPC 2.0 over stdin/stdout (one JSON object per line), the same model as LSP.

```
~/.local/share/platypus/plugins/epic-legendary/
  plugin.json
  bin/platypus-epic          # any language
```

```json
{
  "id": "epic-legendary",
  "name": "Epic Games (legendary)",
  "version": "0.1.0",
  "api": 1,
  "store": "epic",
  "exec": "bin/platypus-epic",
  "capabilities": ["library", "install", "launch", "auth", "cloud-saves"],
  "requires": [{ "bin": "legendary", "hint": "uv tool install legendary-gl" }],
  "install_dir": "epic",
  "permissions": {
    "network": ["*.epicgames.com", "*.epicgames.dev"],
    "read": ["~/.config/legendary"],
    "write": ["~/.config/legendary"]
  }
}
```

`install_dir` is optional: relative to Platypus's base games folder, or absolute if the
user overrides it per plugin (see Install folders).

Why this over the alternatives:

- **Go `plugin` package**: Linux-only, must be built with the exact same Go toolchain
  and dependency versions as Platypus. Every Platypus release breaks every plugin. Rejected.
- **Embedded JS/Lua (goja, gopher-lua)**: sandboxable, but plugins mostly wrap
  existing CLIs and need processes, files and network anyway, so the sandbox buys
  little and the API surface we'd have to expose is large.
- **WASM (wazero)**: best isolation, any language, but no process spawning, so it
  can't wrap legendary/gogdl. Revisit for pure-HTTP plugins later.
- **Subprocess + JSON-RPC**: any language, crash-isolated (a broken plugin can't take
  Platypus down), trivially wraps existing CLIs, testable from a shell. Cost: we define
  and version a protocol. Chosen.

## Plugin kinds and what third parties can do

Two kinds of plugin, because most useful extensions don't need code at all:

**Data plugins** (no executable): fix recipes, tweak packs, runner download sources,
art sources. A JSON file validated against a schema. They can't run anything, so they
are safe to share freely and need no trust prompt. Platypus applies them through the
same paths as its built-in fixes and tweaks.

**Store plugins** (executable, the protocol above): library, auth, install, launch
spec. Third-party store plugins get exactly the same protocol as first-party ones;
an ecosystem where outsiders get a weaker API isn't worth building.

### Realistic security scope for third-party store plugins

A store plugin is arbitrary code running as the user. We can't make that fully safe,
and pretending otherwise is worse than saying so. What we can enforce, in order of
cost:

1. **Protocol boundary** (v1, cheap). Plugins never execute anything through Platypus:
   they return a launch *spec*, and Platypus checks it. The executable and working dir
   must be inside that plugin's install folder, env keys are filtered against a
   denylist (`LD_PRELOAD`, `LD_LIBRARY_PATH`, `PATH`, …), and the spec is shown in the
   launch command preview. Plugins can't see other plugins' data or settings.
2. **Explicit install, no surprises** (v1). Only from a local folder or a git URL the
   user pastes. Before enabling, Platypus shows the manifest: what it runs, declared
   network hosts and paths, required tools. The hash of the whole plugin folder is
   pinned; if anything in it changes, the plugin is disabled until the user re-approves. No auto-update.
3. **Sandbox with bubblewrap** (v2, Linux-native, what Flatpak uses). Run the plugin
   under `bwrap` with the filesystem reduced to: its own folder, its install folder,
   the paths it declared in `permissions.read`/`write`, and a private `/tmp`. Declared
   permissions become enforced permissions. Network stays allowed: bwrap can only
   cut it entirely, and every store plugin needs it. Host filtering would need a
   proxy, so it isn't planned.
4. **Not in scope**: auditing plugin code, a signed central store, sandboxing the
   *games* plugins download. Games run with the same trust as anything the user
   installs, same as Heroic or Lutris.

Plugins also can't inject UI. Platypus renders everything from protocol data (library
entries, auth forms, progress), so a plugin can't spoof Platypus's own dialogs.

## Install folders

- Platypus setting **Games folder**, default `~/Games`, configurable in the launcher
  settings.
- Each store plugin installs into `<Games folder>/<install_dir>` (`install_dir` from
  the manifest, defaulting to the plugin id), e.g. `~/Games/epic/`.
- The user can override the folder per plugin in the Plugins view, including an
  absolute path on another disk. Platypus passes the resolved folder to the plugin in
  `game.install`; plugins never pick paths themselves. That keeps the launch-spec
  check from point 1 simple: everything must live under the folder Platypus handed out.
- Before a job starts, Platypus checks free space against the size the plugin reports.

## Steam without the Steam client: a separate plugin

The `steam` plugin scans the client's libraries and launches through the
client. A separate plugin, **steam-standalone**, handles installing and launching
without the Steam client UI.

**Install / update**: the plugin's own Go downloader
([steam-depot-downloader.md](steam-depot-downloader.md)). Logs in
with the user's account and Steam Guard, lists owned apps, downloads their depots
into `<Games folder>/steam/`. Updates are a diff against the installed manifest.

**Launch** comes in three cases, detected per game:

1. **No Steamworks dependency** (no `steam_api*.dll` / `libsteam_api.so`): launch
   directly with Platypus's runner pipeline. Fully launcher-free.
2. **Uses Steamworks, works without a client**: many games only call
   `SteamAPI_Init` for achievements or overlay and continue if it fails. We launch
   directly and set `SteamAppId`/`SteamGameId` so the game doesn't relaunch itself
   through Steam.
3. **Requires the client** (`SteamAPI_Init` failure is fatal, or Steam's DRM wrapper):
   Platypus starts the Steam client hidden (`steam -silent`) and launches the game
   *outside* Steam's library, with the same env. The game talks to the running client
   for licence and achievements, so the user never sees Steam, but it's running.

Detecting 2 vs 3 can't be done reliably by inspection. The plugin tries direct, and if
the game exits within a few seconds with the Steamworks init error in its log, it
marks the game "needs client" and uses mode 3 from then on. Community data plugins
can pre-seed that flag.

Out of scope: Steam API emulators (replacing `steam_api.dll` with a stub such as
Goldberg). That circumvents Steam's licence check, the same category as DRM bypass,
and isn't something we'll ship or document even for owned games.

Why a separate plugin: it needs its own auth flow (Steam Guard), its own library
source (owned, not just installed), a download engine and per-game launch-mode state.
None of that belongs in the scanner, and users happy with the Steam client never need
it.

## Decisions

1. **CLIs are required, not bundled.** Manifests list them in `requires` with an install
   hint; the Plugins view shows what's missing and the command to install it.
2. **Third-party scope**: same protocol as first party; data plugins need no trust;
   store plugins get explicit install, hash pinning and launch-spec validation in v1,
   and a bubblewrap sandbox in v2 (see above).
3. **Steam without the client**: a separate `steam-standalone` plugin with
   its own downloader and three launch modes.
4. **Install folders**: a base Games folder in Platypus's settings, a per-plugin subfolder
   by default, and a per-plugin override.
