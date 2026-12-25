# Plan: Steam Cloud saves, friends list and online status

Status: phases 0-3, 5 and 6 shipped; phases 4 and 7 are open. The methods are in
[docs/plugins/protocol.md](../plugins/protocol.md) ("Cloud saves", "Social"). Findings, sources, message
layouts and the list of unknowns are in [docs/research/steam-cloud-social.md](../research/steam-cloud-social.md);
this plan only records decisions and work. Section and risk numbers (§, R#, L#) refer to that document.

Rules that bind every phase (from the task, and the existing plugin rules):

- Only the official Steam protocol, as the official client uses it. No DRM or licence bypass, no Steam API
  emulator (nothing that makes a game think it runs under Steam), no spoofing of client identity.
- Tokens and passwords are never logged, never in argv, never in test fixtures. Log appids and counts, not paths.
- Live checks use the user's real account, so each one waits for their go-ahead. Everything else is covered
  by fakes and runs in CI.

## Goal

1. **Cloud saves**: pull before launch, push after exit, never overwrite a differing save without asking.
2. **Friends list** with names, avatars, status, "in game".
3. **Online status**: see your own status, change it, optionally tell friends what you are playing.

The first one fixes the problem the user hit (§2: a real cloud conflict that the official client reported because
it attached to a Platypus-launched game). The other two share one new piece of infrastructure, a long-lived
CM connection.

## Decisions

| # | Decision | Why |
|---|---|---|
| D1 | **The Steam session lives in the Steam plugin**, not in core. A new Go daemon in the plugin folder, `platypus-steam-dl serve`, owns it; `bin/platypus-steam` (Python) proxies `cloud.*` / `social.*` to it. | The refresh token must stay with the plugin ("Platypus never stores credentials", protocol.md). Keeps core store-agnostic. Hashing, HTTP and zip are easier and faster in Go than in the Python exec. |
| D2 | **Two new protocol namespaces**, both capability-gated and additive to api 1: `cloud.*` (capability `cloud-saves`, already a known manifest capability) and `social.*` (new capability `social`). | GOG/Epic/Amazon get the same UI with their own tools behind `cloud.*` (§1.5). |
| D3 | **Core owns when and what the user sees; the plugin owns how.** Core calls `cloud.pull` before and `cloud.push` after a game; the plugin computes paths, compares, transfers, and returns data (counts, conflicts). Core shows state and passes the user's choice back with `cloud.resolve`. | Policy (is the official client running? ask or auto?) is the same for every store. Plugins stay small. |
| D4 | **Explicit `cloud.*` calls instead of generic `game.prelaunch` / `game.postexit` hooks.** | A hook would push policy into every plugin and cannot return conflicts as typed data. Core still sequences it as pre-launch / post-exit. |
| D5 | **Core passes a `CloudContext`** (client OS of the launch, home dir, XDG dirs, install dir, compat/prefix dir) with each call. The plugin never learns Platypus's prefix layout. | The mapping `%WinAppDataLocalLow%` -> real path depends on native vs Proton and on `internal/runner`'s prefix choice (§1.4). |
| D6 | **Own baseline, never the official client's files.** Per game: `path -> last SHA-1 identical on both sides`, stored under the plugin's `PLATYPUS_PLUGIN_DATA`. Rules: changed on one side = copy; changed on both or no record = conflict, ask; never delete in the cloud; back up any local file a download replaces. | Madeira's proven model (§1.3) and the only safe one, since `remotecache.vdf` is the official client's private state. |
| D7 | **When the official Steam client is running and a Platypus-launched game would attach to it, Platypus does not sync that game itself.** It shows why and offers "Launch through Steam". Otherwise Platypus syncs. (Needs the user's agreement, Q-B.) | Two writers on one save folder produce exactly the error seen (§2.3). |
| D8 | **Unique logon ID per role and a stable machine ID** before any persistent session exists. | The fixed `LoginID = 2718281` makes two overlapping Platypus sessions kick each other (§3.2, R1). |
| D9 | **Presence is opt-in and conservative**: friends list read-only first; own status control second; "in game" reporting last. Reporting is on by default, with a per-store switch "Show what I'm playing to friends" (superseded: the user decided on 2026-10-08, Q-D, to report "in game" like Steam does). | Aggregation with the official client's status is unknown (R10), and `ClientGamesPlayed` credits playtime and blocks the official client from playing (R11). The per-store switch keeps the choice in the user's hands. |
| D10 | **API-only (non-Auto-Cloud) games are out of scope** for direct launch. They keep working through "Launch through Steam". | They need the Steamworks IPC to write `userdata/…/remote` (R8). |

## Phases

Sizes are rough: S = ≤1 day, M = 2-3 days, L = 4-6 days of focused work, including tests.

- Phase 0, session foundations: shipped.
- Phase 1, cloud read-only: shipped.
- Phase 2, pull before launch: shipped.
- Phase 3, push after exit: shipped.
- Phase 5, friends list and own status: shipped.
- Phase 6, status changes and "in game": shipped.

### Phase 4: coexistence hardening and Windows/Proton edge cases (M)

Scope: `userFolder` discovery in a Proton prefix with symlink confinement (R6), `pathtransforms` for more games, `GameInstall`/`SteamCloudDocuments` roots, `platforms` filter in `savefiles`, `files_to_delete` (explicit deletes only on a
user choice), compat-tool switches, log hygiene review (R14), "cloud off for this game", import of a hand-moved prefix.

Tests: broaden the mapper corpus (record `ufs` for ~15 games, including `SteamCloudDocuments`, `{64BitSteamID}` paths, recursive globs, Windows overrides); symlinked `Documents`.

Live: repeat L2 on 5 more games. Depends on P3. Can run in parallel with P5.

### Phase 7: store-agnostic generalisation (M per store)

Scope: write `cloud.*` / `social.*` into `docs/plugins/protocol.md` as stable, then:

- **Epic (legendary)**: `cloud.status|pull|push` over `legendary sync-saves` (`--skip-upload`/`--skip-download`, `--save-path` from the game's `CloudContext`); legendary only knows "newer wins" (§1.5), so conflict detection is Platypus-side with the
  same baseline (hash the save dir before/after). 
- **GOG (gogdl)**: per cloud location `gogdl save-sync <location> <id> --os <platform> --ts <last> --name <name>`; the printed timestamp is the baseline; same Platypus-side conflict check.
- Frontend uses `CloudStatus` only; no per-store UI.

Tests: conformance suite gains `cloud.*` rules; fake legendary/gogdl scripts in testdata. Live: one game per store. Depends on P3.

### Phase 8: Web API fallback (only if wanted, S)

Own display name/avatar without a session through `Player.GetPlayerLinkDetails` (already used). Nothing else; §4.4 found no keyless friends API. Probably unnecessary.

## Live checks that need the user

All use the real account and wait for approval; all are small and reversible except where noted. A check without
a state has no recorded result.

| ID | What | Phase | Risk |
|---|---|---|---|
| L1 | Official client running; Platypus logs on with distinct logon IDs; confirm neither is kicked. Then equal IDs once to confirm `34` | P0 | Might sign the official client out for a moment |
| L2 | **Done** (issue #6). Read-only `GetAppFileChangelist` on 3-5 games; compare to the official client's `Found N files …` lines | P1 | None (read-only) |
| L3 | **Open.** Launch an Auto-Cloud game with the official client running, with and without a Platypus pre-pull; read `cloud_log.txt` | P2 | Can create a Steam-side conflict like the user's; use a throwaway-save game |
| L4 | Presence aggregation (Invisible vs Online/Away), with a friend or a second account watching | P5 | Briefly shows an odd status |
| L5 | `ClientGamesPlayed` + official client launching another game, both orders | P6 | Playtime recorded; may stop a game |
| L6 | **Done** (issue #6), except what the official client shows afterwards. Upload round trip on a disposable save; check change number and the official client's view | P3 | Writes to the cloud; a bad batch could replace a save. Use a disposable game |
| L7 | Zip/large/encrypted downloads | P2 | None |

## User decisions (2026-10-08)

These override the decisions table where they differ.

| Question | Decision |
|---|---|
| Q-A API-only games (e.g. Terraria) | Launch them through the official Steam client. Making Platypus answer for the Steam client (Steamworks IPC) is deferred; if ever done: only with real account data, no game file changes, its own droppable plugin. |
| Q-B Official client running | D7 as recommended: Platypus does not sync that game and offers "Launch through Steam". |
| Q-C Automatic vs ask | Auto-sync clean cases; dialog only on conflicts. |
| Q-D In-game reporting | Report "in game" like Steam does (playtime credited). Goal is to replicate Steam's behaviour. Overrides D9's "off by default": on by default, switchable per store ("Show what I'm playing to friends"). |
| Q-E Status and connection | Follow Steam's status (not Invisible); connect at launcher start. |
| Q-F UI | Small friends summary section in the sidebar; clicking it opens a friends modal, like Steam. |
| Q-G SUPERHOT conflict | Skip. |
| Q-H Terms of service | Accepted. Everything Steam-specific stays in the Steam plugin so it can be dropped. |
| Q-I Save backups | Keep the last N backups per game. |

Further Steam plugin scope requested by the user:

- **Steam Families**: list games shared by family members, install and play them with Steam's own rules (one player per copy, the borrower is warned then disconnected when the owner plays, owner exclusions, parental limits). Same persistent session as social.
- **Game version selection** (store-agnostic core capability): install an older build. Steam via beta branches and older depot manifests.

Product direction: Platypus replaces the official launchers (Steam, Epic, GOG, Ubisoft). Store features are replicated in their plugins; the core offers store-agnostic capabilities (cloud saves, social, versions, ...).

## Out of scope

Chat and voice, groups and clan data, friend requests and nicknames, rich presence uploads, trading, Steam Input/overlay, achievements sync, Steamworks IPC of any kind, API-only cloud games for direct launches, deleting cloud files.
