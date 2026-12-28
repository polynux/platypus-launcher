# steam-standalone

A Platypus store plugin for Steam without the Steam client, with its own Go
depot downloader and Steam login. Install, update and launch the games
your own Steam account owns, with Platypus's runner pipeline handling
Proton, wrappers and session tracking.

See [docs/plugins/protocol.md](../../docs/plugins/protocol.md) for the
protocol and [docs/plans/launcher-plugins.md](../../docs/plans/launcher-plugins.md)
for the design ("Steam without the Steam client").

## Requirements

- `python3` from your distribution (the plugin exec).
- The Steam **client** is *not* required, except for games that need it at
  runtime (see launch modes below).

## Install it

```sh
plugins/install.sh steam-standalone
```

Then approve it in Platypus's Plugins view and log in with your Steam account.

## Auth

Login goes through platypus-steam-dl (Go, in the plugin's `bin/`): QR via
`BeginAuthSessionViaQR` + poll, or your account name, password and (when
Steam asks) the Steam Guard code via `GetPasswordRSAPublicKey` +
`BeginAuthSessionViaCredentials` (RSA-encrypted, never stored). The
password is used for that run only and never written anywhere. Steam
issues a refresh token, which the helper persists in the plugin's private
`PLATYPUS_PLUGIN_DATA` folder (`refresh.token` 0600, plus `token.json` /
`session.json`), so you don't log in every time and Platypus never sees
credentials. Logging out wipes that folder.

The library listing calls Steam's Web API (`IPlayerService/GetOwnedGames`).
The stored refresh token isn't accepted there, so `bin/steam_cm.py` logs on to
a Steam CM with it and exchanges it for a short-lived access token (cached in
the plugin's data folder). The list shows everything the account owns,
installed or not.

## Install

Downloads go to `<Games folder>/steam/<game name>/`, one folder per game like
Steam's `steamapps/common`. Sizes for Platypus's free-space check come from the
Go downloader resolving the app's depots over the CM and summing the
manifests (Linux depots first, Windows fallback — the same order an install
uses). Installs are resumable: staged chunks survive a crash under
`PLATYPUS_PLUGIN_DATA/jobs/`, and Platypus re-issues the same job after a crash.
The scheduler spreads chunk fetches over many CDN hosts like the Steam
client. Its region is a plugin setting (Plugins → Steam → Downloads):
**Automatic** keeps the Steam client's own region (`CellIDServerOverride`) when
it has one, else Steam's geolocation; a chosen region asks Steam's Content
Server Directory for that region's cell id instead. `PLATYPUS_STEAM_CELLID`
still overrides both when automatic.

## Launch modes

Steam games fall into three cases, detected per game from the installed
files, shown on the game page:

1. **No Steamworks** — no `steam_api*.dll` / `libsteam_api.so` in the
   install. The game launches directly; fully launcher-free.
2. **Steamworks optional** — Steamworks files exist, but most such games
   only use them for achievements or overlay and run fine when
   `SteamAPI_Init` fails. The game launches directly with `SteamAppId` /
   `SteamGameId` set so it doesn't try to relaunch itself through Steam.
3. **Client required** — the game needs the real Steam client (fatal
   `SteamAPI_Init` failure or Steam's DRM wrapper). Platypus starts the real
   client hidden (`steam -silent`) and asks it to start the game; the game
   runs against the live client for its licence check. No Steam API
   emulators are used or supported, ever.

Detection between 2 and 3 can't be perfect by inspection. The plugin tries
direct first; if the game dies within seconds of launch, retrying marks it
"needs client" (the game page offers this) and mode 3 is used from then on.

## Workshop

The game page lists the account's Workshop subscriptions for that game and a
single **Sync** action downloads or updates their content (a normal job, with
progress and cancel in the Downloads view). Listing reads the CM
(`CMsgClientUCMEnumerateUserSubscribedFilesWithUpdates` for the ids and
content handles, `PublishedFile.GetDetails` for titles and previews);
downloading reuses the Go downloader's content path, reading each item's
manifest from the game's workshop depot (`depots.workshopdepot`, else the app
id) — DepotDownloader's `-pubfile` flow. Items with only a legacy `file_url`
are downloaded over https from Steam's content hosts (steamusercontent.com,
steampowered.com, their Akamai/CloudFront edges); a redirect or any other host
is refused. Only the current content is available: Steam keeps no past
versions of Workshop items.

Content placement follows the store: a game whose folder sits in a Steam
library (`steamapps/common/...`) gets `<library>/steamapps/workshop/content/
<appid>/<item>`, the layout the Steam client uses; a game Platypus installed
itself has no `steamapps` tree, so its content goes to
`<install folder>/workshop/<item>` and leaves with the game. A game that finds
its mods through the Steamworks API may still need the Steam client at
runtime; the client-required launch mode covers that. A small per-app table
(`WORKSHOP_PLACEMENT` in `bin/platypus-steam`, issue #214) covers the games
that don't follow the default layout; only games verified from the games' own
docs are listed. The game page shows the placement with each listing.

| app id | placement | where the files go |
|---|---|---|
| 620 | `install-subfolder` | `portal2/maps/workshop/<item>` inside the game folder |
| 730 | `client-only` | the Steam layout; the game only sees items through the Steam client |
| 4000 | `client-only` | the Steam layout; the game pulls subscriptions in itself through the Steam client |
| 431960 | `client-only` | the Steam layout; the app needs a live Steamworks connection |
| 252950 | `client-only` | the Steam layout; the game only sees items through the Steam client |

Subscribing and unsubscribing are account writes and aren't offered yet.

## Launch entries

Steam lists an app's launch entries (DirectX 11 or 12, Vulkan, a benchmark) in
its app info, under `config/launch`. `platypus-steam-dl` reads them with the
depots, so an install or an update records them in `installed.json`; a game
installed before 0.34.0 with a recorded build gets them from the update check of
the next library listing, whatever the age of its cached tip, and one with no
build record at its next update or versions read.
`game.launchChoices` (protocol 1.28) answers from that record, without a network
call, the entries this install can start: for its OS (`oslist`), this machine
(`osarch`), its beta branch (`betakey`) and its add-ons (`ownsdlc`), and whose
program is on disk, Steam's own default first (the entry of type `default`, else
the first one with no type). The picked entry starts with its own executable,
arguments and working folder.

With no pick, the game starts as before: the executable the plugin found in the
folder, with no arguments. Only the entry that starts exactly that is marked as
the `default`, whatever Steam's is; often there is none (every entry has
arguments, say). A game in client mode lists nothing: the Steam client starts
it, and asks by itself.

## Redeem a code

**Redeem a code** registers a Steam product code on your account
(`Store.RegisterCDKey` over the CM). A refusal shows the reason: already owned,
already used, not valid in your country, too many attempts. If Steam doesn't
confirm, the message says to check your library before trying again, because
the code may have been used. Wallet and gift card codes are refused here;
redeem those on the Steam website. The code is never logged or stored.

## Steam Families

Borrowed games list who they are shared by, and when several members lend
the same game the copies each name their owner. A copy someone else is
playing right now is marked in use: the in-use list comes from one
`platypus-steam-dl family-running` CM read per family fetch (Steam pushes
`FamilyGroupsClient.NotifyRunningApps`), and a failed read leaves copies
marked free rather than breaking the listing. While every copy of a
borrowed game is in use, the launch is refused (`game.launchSpec` answers
 `-32002` naming the player); a free copy launches. While the friends
 session runs (`social.start`), the plugin also watches that push for the
 owner taking a borrowed game back: when the owner starts the copy the user
 is playing, it sends `family.warning` once, naming the owner (no
 `secondsLeft`: Steam gives no deadline in these messages). The warning
 reads Steam's playing list, so it also fires when you play the borrowed
 game on another device. With the friends session off there is no warning.

## Not checked live yet

- The launch entries of a real app info (`config/launch`): the tests use a
  written one.
- Password login on a real account (email code, app code, app confirmation).
- A real manifest with symlinked folders.
- The unit of the CDN token expiry time.
- Peak memory while installing a depot of several GB.
