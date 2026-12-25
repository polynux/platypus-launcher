# Plan: launcher parity — capabilities and protocol additions

Status: the capability system and every capability except the metadata axis are in core, and
[docs/plugins/protocol.md](../plugins/protocol.md) defines them. The Ubisoft items and the locked state of Steam
Families (§2.5) are open. The roadmap (§3) is the plan as of 2026-10-09. Evidence, sources and the feature
inventory are in [docs/research/launcher-parity.md](../research/launcher-parity.md) (referred to as "research §n").
Cloud saves and social already have their own plan: [steam-cloud-social.md](steam-cloud-social.md); this plan
only adds what is missing around them.

Rules that bind every item (product direction): Platypus replaces the official launchers; each store's feature
set is replicated in its plugin; core offers store-agnostic capabilities; nothing store-specific in core. Hard
limits: no DRM or licence bypass, no Steam API emulator, nothing that modifies game files, no client-identity
spoofing. Live checks use the user's real accounts and wait for their go-ahead.

## 2. Capabilities

### 2.5 `family`: locked games

- **Later:** some families have a locking mechanism: a family member or parent can lock games or the whole
  library (Steam Families' restrictions and "locked" state). Display only, for later: core would show the
  locked state the store reports and enforce nothing. It needs live discovery first (L-F1); not implemented.

### 2.6 Launch spec for store clients under Wine (needed for Ubisoft)

Today `delegate: "store-client"` runs `command` natively, with `command[0]` among the manifest's `requires`
(`internal/stores/launchspec.go`). Add:

```
{ "delegate": "wine-client", "client": "Ubisoft Connect",
  "exe": "<prefix>/drive_c/…/UbisoftConnect.exe" | "uplay://launch/635",
  "args": [...], "prefix": "client",           # core-owned prefix keyed per plugin
  "find": { "cmdline": ["Game.exe"] }, "startTimeout": 180 }
```

Core owns the prefix (`prefixes/p.<plugin>.client`), runner choice and sandbox rules (exe inside the prefix or an
allowed folder, same denylists as direct launches); the plugin only names what to start and how to recognise
the game. A `client.setup` job (plugin returns the installer to run in that prefix; the user confirms the
download) installs the client. `find` already matches `/proc/<pid>/cmdline`; under Wine the match strings are
Windows paths/exe names, which works but needs the live check in L-U1.

## 3. Roadmap

Sizes follow the cloud plan: S ≤ 1 day, M 2-3 days, L 4-6 days, with tests. "Why" = why at that position.

| Order | Item | Size | Why here | Depends on |
|---|---|---|---|---|
| 1 | **Capability system C1-C6** (registry, tolerant unknowns, initialize subset, per-game `features`, `-32002`) | M | Every later item registers through it; cheap now, expensive after five ad-hoc capabilities | nothing |
| 2 | **Cloud saves** P1-P4 (existing plan) | L+M | Fixes the user's real error; already designed, Phase 0 merged | 1 (registry), P0 |
| 3 | **Versions, part 1: ledger + GOG** (`versions.list/unlock`, `target`, pin, UI picker) | M | GOG exposes a public builds list and `gogdl --build`; real value with the least risk; proves the contract | 1 |
| 4 | **Verify + move** (`game.verify`, `game.move`) | S + S | Both wrap existing legendary/gogdl/Steam behaviour; frequent user needs | 1 |
| 5 | **install-options incl. DLC and language** | M | Needed for any GOG/Epic game with extras; removes "DLC missing" gaps | 1 |
| 6 | **Versions, part 2: Steam** (branches from app info, password branches, `manual` manifest ids, ledger-based previous build) | M | Builds on `steamcm`'s `ManifestRequestCode` and `CheckBetaPassword`; the user asked for it explicitly | 3 |
| 7 | **Social** (existing plan P5-P6) | L + M | Needs the persistent session (P0 done) and L4/L5 answers | 1 |
| 8 | **Playtime, achievements (with user progress), redeem** | S + M + S | Each is one call plus a small UI row; Steam redeem needs a purchase-adjacent decision (Q-REDEEM) | 1 |
| 9 | **wine-client launch + Ubisoft plugin, phase A** (local cache library, install/launch/uninstall via the client) | M + L | Highest uncertainty: do after the live check L-U1 and Q-U1/Q-U2 | 1, L-U1 |
| 10 | **Steam Families** (borrowed games, `-32002`, family section) | L | Same persistent session as social; its rules are server-side and need discovery | 7 |
| 11 | **Epic versions via archived manifests** | M | Only after the ledger exists; value limited to "previous install" | 3 |
| 12 | **Ubisoft phase B** (friends/playtime via web API) | M | Only if Q-U1 allows | 9 |
| Deferred | chat/voice, Workshop (needs the real client), parental enforcement, metadata plugin axis, EOS overlay management, store deep links beyond `storeUrl` | | not core, or blocked by the hard limits | |

Small items to slip in whenever convenient (S each): `GameDetails.storeUrl` (store page deep link), a
"restricted account" banner from `auth.status`, `quota/bandwidth` setting in the download queue.

Rough totals: capability system ~3 days; versions (GOG then Steam) ~5 days; verify/move/options ~6 days;
Ubisoft A ~2 weeks including live iteration.

## 4. Live checks that need the user

| ID | What | For | Risk |
|---|---|---|---|
| L-V1 | GOG: list builds for one owned game, install an older build with `gogdl --build`, then update it; confirm `info` output shape | versions (GOG) | downloads a game; reversible |
| L-V2 | Steam: install a game from a non-default branch (`previous_release` or `beta`); then an old manifest id for one depot; check whether the CDN still serves it and whether a request code is issued for an old gid | versions (Steam) | downloads; a failed old manifest just errors |
| L-V3 | Epic: after a real game update, install from the manifest saved before the update (`legendary install --manifest`) | versions (Epic) | opportunistic; needs an update to happen |
| L-V4 | **Done** (issue #176). Steam: password branch flow on a game with a known beta password the user owns | versions (Steam) | none |
| L-U1 | Ubisoft Connect in a Wine prefix on this machine: does the login webview work under the user's Proton/Wine, where do `cache/configuration/configurations` and `ownership` land, does the cache list owned-but-uninstalled games, does `uplay://` reach the client from `wine start`, and does the `find` cmdline match work | Ubisoft | needs the user's Ubisoft login; no download needed for the first three |
| L-U2 | Ubisoft: `uplay://install/<id>` of a small game from Platypus; progress visibility | Ubisoft | downloads a game |
| L-F1 | Steam Families: what the CM sends for a family group (group membership, borrowed library, in-use state) | family | read-only, user's real group |
| L-S1 | Run each new method against real plugin binaries once the conformance suite passes | all | per item |

## User decisions (2026-10-09)

| Question | Decision |
|---|---|
| Q-U1 Ubisoft web API | Recommended: local cache only, no official app id. |
| Q-U2 Ubisoft downloads | Recommended: Ubisoft Connect does the downloading in a Platypus-managed Wine prefix. Ideally a light, headless setup that Platypus drives programmatically. |
| Q-V1 Steam rollback | OK (branches, passwords, install ledger, typed manifest id). The UI shows a link to the game's depots on SteamDB so the user can look up a manifest id themselves; Platypus never scrapes SteamDB. |
| Q-V2 Order | As in the roadmap. |
| Q-LIC Licence | Permissive: MIT or Apache-2.0 (user leaning away from GPL). Final pick pending. |
| Q-REDEEM | OK. |
| Q-SOCIAL | Per-store sections inside one friends modal. |
| Q-MOVE | Core moves the folder itself when the plugin has no `game.move`. |
| Q-OVERLAY | Overlays (Epic EOS, Steam) are managed by the plugin, which launches its games; core provides the settings surface for them. |
| Q-PARENT | Show state only, never enforce. |

**Implementation focus:** build each capability block in the launcher core (registry, protocol, orchestration,
UI surfaces) and validate it with the test plugin (`plugins/echo`), extended to fake every capability.
Real store plugins (Steam, GOG, Epic, Ubisoft) implement them later.

## 5. Open product questions for the user

- **Q-U1. Ubisoft web API.** Library, friends and playtime need Ubisoft Connect's own application id. Sending it
  from Platypus is "acting as the official client" (the Galaxy plugin does exactly that). Accept for this plugin,
  or stay on the local cache only (recommended)?
- **Q-U2. Ubisoft downloads.** Accept "the Ubisoft Connect client does the downloading, inside a shared Wine
  prefix Platypus manages", with no native downloader (recommended)?

## 6. Checklist

- [ ] wine-client launch + Ubisoft phase A · L-U1 · L-U2
- [ ] Ubisoft phase B (only if Q-U1 allows)
