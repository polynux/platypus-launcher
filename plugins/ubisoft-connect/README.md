# Ubisoft Connect (library + setup + launch + client-run installs, updates and checks, protocol 1.29)

Ubisoft games through the official Ubisoft Connect client in one
Platypus-managed Wine prefix. The client owns installs and launches; this
plugin answers the installer spec, the wine-client launch spec, the
client-run install, update, check and uninstall commands, the standalone client spec for the
plugin card's Open button, and reads the client's on-disk state:
the local-cache library reader is issue #192, written clean-room from
`docs/research/ubisoft-library-format.md`. See `docs/research/ubisoft-options.md`
and issues
[#193](https://github.com/polynux/platypus-launcher/issues/193),
[#194](https://github.com/polynux/platypus-launcher/issues/194),
[#212](https://github.com/polynux/platypus-launcher/issues/212),
[#213](https://github.com/polynux/platypus-launcher/issues/213).

The plugin starts no process of its own: only the core runs Wine (installer,
client, client commands), from the specs this plugin answers. It speaks
protocol 1.20, 1.23, 1.25, 1.26, 1.27, 1.28 and 1.29 (the `install` capability
is on only over 1.23; stage 1 below, and with it any update, needs 1.26, a
library refresh 1.27, launch choices 1.28, the `verify` capability 1.29).

It is a Go binary (issue #217; it was a Python script up to 0.3.1, and the
Go port answers the same JSON, checked by a differential run against it).
`plugins/install.sh ubisoft-connect` builds it; it needs nothing else
installed. The code splits by concern: `library.go` (the cache and registry
reader), `installer.go` (the pinned installer, `client.setup`), `client.go`
(launch, open, refresh and clientRun specs, `clientStatus`), `jobs.go` (the install
watch), `process.go` (the `/proc` scan), `main.go` (the JSON-RPC loop), and
stage 1: `isolation.go` (when it runs, the isolation request, the prefix
preparation), `stage1.go` (the bridge driver), `update.go` (its downloads,
updates, checks and repairs), `realign.go` (libcef),
`regedit.go` and `wineserver_linux.go` (user.reg), `bridge/` (the observer
and the bridge page), `cmd/platypus-hide` (the Windows helper that keeps the
hidden client's windows from showing; `plugins/install.sh` builds it into
`bin/platypus-hide.exe`).

## Stage 1: the hidden, isolated, short-lived client (protocol 1.26, #217)

Over 1.26, `game.install`, `game.update`, `game.uninstall` and
`game.launchSpec` (over 1.29 `game.verify` too) answer the real client,
`upc.exe -uplay_silent -upc_enable_dev_ui_tools`, started through
`platypus-hide.exe` (below), with
`isolation: {network: "private", wine: "plain", bridge}`: the core runs it
hidden in its own network namespace, and the plugin drives it over the core's
page bridge (`docs/research/ubisoft-light-client.md` §3-§6,
`docs/plugins/protocol.md` "Isolated clients"). `wine: "plain"` runs it with
the runner's Proton build's own `files/bin/wine` in the prefix's Wine folder,
without umu or the Proton script: Proton's `WINEDLLOVERRIDES` (d3d on DXVK
for every process) would beat the prefix's settings below, and GE-Proton's
xalia would add ~180 MB. **Games the client starts inherit that
environment: they run under plain Wine too, outside the Steam Runtime
container, with no Proton fixes or variables, on the DXVK the prefix's
registry selects.** Each run:

1. waits for the client's DevTools (`attached`);
2. lets the hidden shell sign in from the saved session:
   `QueryResultPassAuthenticate {myIsSuccess: true}`, then ~1.5 s later swaps
   ConnectView to the 2 KB bridge page (`client.bridgeSwap`). A stored item
   deleted (`QueryResultDeleteSecureStorageItem`) before any refreshed one
   was written back (`QueryResultSetSecureStorageItem`; a heuristic: the
   result doesn't name the item, and live the only delete before sign-in was
   the expired `RememberMeTicket`), a failed result, or Ubisoft's password form
   staying visible on the page (the observer reports its presence as
   `PlatypusSignInForm`, nothing else: with no saved session left, the shell
   shows it and sends the client nothing) means the session expired: the run
   stops and the job fails with "Ubisoft Connect needs you to sign in again.
   Open it with "Open Ubisoft Connect" on its card in Plugins…" (the card's
   open stays the visible, unisolated client). Anything else is a client that
   stalled, and the job says to try again, with the step: no refreshed session
   within 90 s; no sign-in result 4 minutes after the shell wrote it back (its
   product and ownership step took ~2 minutes in some live runs); or, sooner,
   a page that answered none of the driver's pings (`__pbAlive`) for 45 s,
   whose client is stopped at once;
3. plays the job through the client's own messages: install
   (`MessageDownloadGame`, language, folder, the licence shown in Platypus as
   `job.terms` and accepted only after the user agreed, then
   `MessageDownloadProgress`/`QueryDownloadProgress` as `job.progress` until
   `MessageInstallCompleted`); update, check and repair ("Updates and checks"
   below); uninstall (`MessageUninstallGame`, then
   `MessageUninstallGameConfirmed` with the confirmation's uplay id); launch
   (`MessagePlayGame {myGameId, myExeIndex}`: the launch entry the user
   picked, else the first of the client's executables;
   the game is followed from the client's own messages, not from process
   names: `game.clientStatus` says `launching` on `MessagePlayStart`,
   `running` on `MessagePlaySessionStarted`, `idle` on
   `MessagePlaySessionEnded`, and the client is kept up until
   `MessagePlayEnd`, so its cloud-save sync finishes. Once `running` was said,
   only `idle` follows: the core takes any other status for the game's end.
   With no session 10 minutes (3 when nothing of the game showed) after the client's last play message or the last
   program seen (below), or no `MessagePlayEnd` 10 minutes after the session
   ended, the client is asked to quit all the same: it refuses if a game runs).
   A program that never talks to the client (a settings tool among the launch
   entries, say) gets no session: from `MessagePlayStart` until there is one,
   the game also counts as `running` once a program runs in this prefix from
   its install folder (the rule "Arrêter" closes them by, below), except while
   the client runs its install scripts and dependency installers
   (`MessageRunningInstallScript` or `MessageInstallingDependency`, to
   `MessagePlayLaunchingGame`, or 2 minutes without either of the first two;
   the log has each step). The client is asked to quit 10 s after the last
   program ended, for an entry other than the default, or once the client sent
   `MessagePlayEnd`. Until it does, the default entry is a game that talks to
   the client, whose launcher can end well before the game shows: only the
   client's messages and the 10 minutes above end it. The client is neither
   asked to quit nor stopped while such a program runs, and the status goes
   `idle` only once it quit. Once there is a session, only the client's
   messages count;
4. ends with `MessageShutdown` (after `MessagePlayEnd` for a launch;
   `MessageShutdownFailedGameRunning` means wait). A client that neither
   quits nor refuses is stopped through the core (`client.bridgeStop`), never
   while a game's session runs. An install or uninstall is done only once the client
   quit and its on-disk install registry agrees: when the client refuses to
   quit because a game runs, the job waits for that game's end; when nothing
   stops the client, the job fails and says so.

A client that exits by itself, at any step, may have handed over to its
updater (the run's state is then `finishing`): the timeouts above stop
counting, nothing is stopped, and the job or launch ends once the run closed
(5 minutes at most, the core's bound). Until then every start is refused, and
once a launch's game session ended no Stop button ends the run: the message
says it can take a few minutes.

### Updates and checks

Platypus decides when a game updates, never the client:

- **Auto-patching off.** The client patches by itself by default. After the page
  swap, every run turns that off for each installed game that has it on
  (`MessageEnableGameAutoPatching {myProductId, myEnabled: false}`), and asks
  for the setting back (`QueryGetGameAutoPatchSettings`; the log says when it
  stays on). A finished install does the same for its game. No run asks the
  client to quit before it answered its library and confirmed those settings,
  or didn't in time.
- **A download the client started by itself** (at sign-in, before the swap, or
  when it resumes its queue after a game session) is paused in a run that isn't
  its job (`MessagePauseDownload`), never canceled: what it fetched stays. A job
  of another game takes the queue over (`MessageSetActiveDownload`,
  `MessageResumeDownload`).
- **`updateAvailable`** in `library.list` is the client's `myHasPendingPatch`,
  for an installed game only (it says so of games that aren't installed too), or
  such a paused download. The client went on saying so after a finished update
  live, and gives no version to compare. So once an update ran, the run asks the
  client again: only if it still calls one pending is that flag set aside, until
  the client says something else of the game (no pending patch, a download
  needed, another folder), or for 7 days. A repair, or an update that only
  finished a queued download, sets nothing aside. The core runs the update when the user asks, or by itself
  with automatic updates on. An installed game that reads `myState` 1 with
  `myIsDownloadNeeded` (under repair, or damaged and left so) stays installed
  while the client's registry has it or its folder exists: one uninstalled
  outside Platypus has neither.

`game.update` sends the message of the client's own Update button
(`MessageDownloadGame` with `myDownloadTriggerInfo`), reports
`MessageDownloadProgress`, answers what the client asks on the way like an
install (a new licence goes through `job.terms`), and ends on
`MessageDownloadCompleted`: `MessageInstallCompleted` comes earlier, once the
required files are there. A download of the game the client still has queued,
paused or resumed by itself at sign-in, is followed (and resumed) first: it may
be a repair's, so the client is then asked whether an update is still pending,
and `MessageDownloadGame` is only sent if it is. A prompt Platypus can't answer fails the job and names
it. When nothing starts within a minute, the job is done if the client lists the
game as up to date in that run, else it failed.

`game.verify` sends `MessageVerifyGame` and reports its progress in percent. The
client only counts damaged files (`damaged`, its two counts added): `checked`
and `missing` stay 0, and Platypus names no count of files checked. A repair
checks first, since the client only repairs in the run that found the damage,
sends `MessageVerifyGameRepair`, follows the download to
`MessageDownloadCompleted` and checks again: the report is what the second check
says. A repair whose download is still queued finishes that one first, then
checks: `MessageVerifyGameRepair` wipes the queued files, and both failed live.
Its report counts what the same job had found before the pause (kept in
`PLATYPUS_PLUGIN_DATA`, `repair`); a new repair only counts what it finds itself.

A check, even a clean one, clears the "already ran" marks of the game's install
scripts: the client runs them again at the next launch, which takes longer once.

`job.cancel`, which is also how Platypus pauses a job, comes before the core
stops the client over 1.29: a download is paused, a check canceled
(`MessageCancelVerifyGame`, which the client never answers), and the client asked
to quit. The same job sent again goes on with the queued download. A
client whose page isn't up yet, and an uninstall, are stopped at once.

A game with an update to do, by the library the client answers in that run, isn't
launched: "Ce jeu doit être mis à jour avant de pouvoir se lancer…". The client
asks for the update in a window of its own (`uplay://localhost/ui/view/start/`),
which nobody sees and the bridge doesn't reach, and starts nothing meanwhile. An
update the game could do without can't be told apart there, and is asked for too.
The launch waits up to 15 s for that answer; one that comes later still ends it,
unless the game or its installers already started.
A launch the client accepts and then leaves there, with no session, no program
of the game's and no installer for 3 minutes, ends with what to do. A client
that makes its offer over the bridge (`MessageGamePatchInfo`, never seen live)
gets an answer: an update the game can do without is declined
(`MessageGamePatchDeclined`); one that is required or forced, or comes with a
licence, ends the launch (`MessageCancelPlay`), and the game shows its update.

Neither has a visible way: without stage 1, `game.update` and `game.verify` are
refused with why.

### The library

Every run also asks the client's backend for the library once signed in
(`QueryGetConnectGameStateInfo`, after the swap): it answers every owned
PC game, with its title, install state (`myState` 3 = installed) and
folder, and its executables, though the client's caches on disk are the
encrypted `.vdat`. The plugin keeps that answer in `PLATYPUS_PLUGIN_DATA`
(`library.json`: game id, title, install state, the client's Windows
install folder, whether an update is to do, and the index and name of each
executable, for the remembered
prefix; no user, profile or session id, and the observer passes only those
fields of each game: of an executable, `myIndex` and `myDescription`), and keeps it current from the client's `MessageGameStateUpdated`
pushes. An empty answer (a client not signed in yet) keeps what was there.
`library.list` and `game.details` answer from it whenever the caches on
disk can't be read; the plaintext caches, where a client still writes
them, keep the reader below. A game counts as installed when the client's
install registry lists it, else when the kept library says so, and its
path is the folder the client reported.

Those executables are the game's launch entries (protocol 1.28, "Launch
choices": "Singleplayer", "Multiplayer", a safe mode): `game.launchChoices`
lists them under the client's own names, by index. The default is the entry the
client below that a launch would use starts without a pick, when it is listed.
The hidden client gets the picked one as `myExeIndex`, the visible one as
`uplay://launch/<id>/<index>`, and there the game is found by the executable at
that position in the plaintext catalogue. With no pick, or one the client no
longer lists, a launch sends the first index (0 when none is kept), and the
visible client gets 0. A library kept before 0.7.0 has indexes without names:
nothing is listed until the next run reads it again, which every run does.

The core can have the library read again (protocol 1.27, "Library
refreshes"): `client.refreshSpec` answers the same hidden client, and its run
signs in, waits for the answer, asks the client to quit and ends the core's
`jobId` once it did. Whatever goes wrong, the library keeps what it had; an
expired session ends the run with `code: -32001`. `library.list` says when a
kept library was read (`refreshedAt`, kept in `library.json`; 0 for one kept
before 0.6.0, which reads as old), so the core starts a refresh by itself when
nothing is kept (the -32002 status below) or when it is more than a week old (a
day with automatic updates on, since only the client knows of an update),
and when the user presses "Refresh library" on the card. The plaintext caches
carry no `refreshedAt`: the client keeps them current. `client.refreshSpec`
answers -32002, which counts as no failure, while a hidden run isn't over, while
the client is open, before it is set up, and before it wrote any cache: nobody
signed in to it yet, and the hidden client would only show its password form.
Without `unshare`, `pasta` or user namespaces it is refused with what is
missing, the prefix left alone: there is no visible way to refresh, and the
core's own check, which can find that isolation works after all, must not start
the client in a prefix nobody readied. A run that no job or launch claims reads
the library too, with nobody to tell.

Every hidden run starts as `platypus-hide.exe <upc.exe> <its arguments>`
(`stage1Command`, #236). `-uplay_silent` alone isn't enough: the client still
opens its main window for about 4 s while it signs in, and for a moment after a
game ends, and takes the focus, and it shows a window of its own while it
installs a game. The helper keeps every top-level window of `upc.exe` from being
mapped (nobody needs one in a hidden run: the plugin drives the client over the
bridge, licences included), and Wine's own tray window from showing. It touches
no other program's window, a game's least of all, ends with the client's exit
code, and takes the client down with it when the core stops the run. How it works, what it matches and its risks:
`docs/research/ubisoft-light-client.md` §5, "Keeping the client's windows unmapped".
The visible client (the card's "Open Ubisoft Connect", the `uplay://` commands,
the launch preview) never goes through it.

The launch preview leaves `-upc_enable_dev_ui_tools` out: copied into a
terminal, the command would open the signed-in client's DevTools port on the
host.

A stage-1 launch answers no `find`: the core follows the isolated run and
the plugin's `game.clientStatus` (the game counts as running while the
status says `running`). "Arrêter" closes the game alone, through the core: its
windows are asked to close, so it can save, and its processes (those that run
from its install folder) are killed if they stay. The client then ends the
session as after any game: it syncs the saves, and the plugin asks it to quit
(step 4). When the client doesn't report the session's end within 30 s after
that, or within 4 s when no process is the game's (the user just quit it, say),
the run ends with the game in it, as for "Forcer l'arrêt", and the saves aren't
synced. A helper the game started from another folder (Common Files, say) is
neither closed nor killed: it isn't told from the client's own. If it outlives
the client, the run's bound on what a client leaves ends it (5 minutes).

Before a start, while the client isn't running and no wineserver holds the
prefix (5 s grace), the prefix is prepared: Wine settings in `user.reg`
(edited directly, since the core has no registry step: strict parse, atomic
write, and the file as it was before the first edit kept as
`user.reg.platypus-bak`, which nothing restores by itself) — prefix-wide `DllOverrides` putting
d3d9, d3d10core, d3d11 and dxgi on the DXVK DLLs Proton copied into
`system32`/`syswow64` (`native,builtin`: no game exe names are known, and a
prefix without DXVK falls back to Wine's d3d), with the client's own
exceptions under `AppDefaults`: `UplayWebCore.exe` without D3D but with Wine's
builtin dxgi (Chromium crashes its GPU process when that DLL is missing, and
the renderers then spin instead of signing in), `upc.exe` on Wine's builtin
d3d9/dxgi, both on the GDI renderer; a log line names any DXVK
DLL missing from the prefix — and `libcef.dll` realigned so Wine maps it instead of
copying it (the stock DLL kept as `libcef.dll.platypus-stock`, re-realigned
when the client replaced it, the stock one restored when realigning fails).
`platypus-hide.exe` is copied from the plugin's `bin/` next to `upc.exe`, when
it isn't there or differs; it has to be in that folder, which the core takes for
the client's when "Arrêter" tells the game from its client. The helper hides the
tray with a policy value it removes a moment later (`NoTrayItemsDisplay`); one
that crashed in between would leave it, so the plugin drops that value here and
before each start of the visible client (never while a hidden start waits for
its run, nor while a wineserver runs).

Stage 1 is off, and the plugin answers today's visible `uplay://` commands for
an install, an uninstall and a launch,
with no DevTools flag and logs one line saying why, when: the core speaks
below 1.26; `unshare` or `pasta` is missing or unprivileged user namespaces
are off (the plugin mirrors the core's check from PATH and sysctls: it can't
ask the core, and the core's own check stays authoritative); `upc.exe` or
`user.reg` is missing; or the registry can't be written, or
`platypus-hide.exe` can't be installed. A hidden run that
hasn't closed, or a client that still runs, refuses the start instead, with a
message: stop the game or the install it is at, wait for it (or a lingering
wineserver) to finish, or quit the visible client. The card's "Open Ubisoft
Connect" is refused while a hidden run is live too.

Bridge payloads carry tickets, session ids and emails: the observer passes
only the fields the plugin reads, and the plugin logs message names only.

## Verified vs pending (live checks L-U1/L-U2, #195)

Verified with fakes and loopback (no network, no Wine, no account):

- `client.setup` downloads the pinned installer through the real fetch path
  (loopback server, patched pin), checks size + SHA-256, caches it under
  `PLATYPUS_PLUGIN_DATA`, and answers the prefix copy spec.
- `game.launchSpec` answers the `wine-client` delegate without the client
  installed (so the core reports `client.notSetUp`), with the preferred
  `UbisoftConnect.exe` path, `uplay://launch/<id>/0`, `find` = the game's
  exe, and `startTimeout` 900 (the visible path; stage 1 needs no exe name).
- Without stage 1, `game.install`/`game.uninstall` answer the `clientRun`
  command (`uplay://install/<id>` / `uplay://uninstall/<id>`) with
  `clientOwnsLocation`, and end the job from the client's on-disk state
  (the install registry gaining `InstallDir`, the catalogue cache being
  rewritten, or the install key disappearing; bounded wait, readable failure
  on timeout, silent on cancel).
- `library.list` reads the client's caches in the prefix: the product
  catalogue (`cache/configuration/configurations`), the account's owned ids
  (`cache/ownership/<userId>`) and the install registry in Wine's
  `system.reg` (`HKLM\Software\Wow6432Node\Ubisoft\Launcher\Installs\<id>\InstallDir`,
  plus the unredirected key). Owned games are listed once; DLC/ULC products,
  other stores' copies (`third_party_platform`) and products with no game
  executable are filtered out; an installed game carries the registry path.
  A game's launch follows `uplay://launch/<id>/0` and tracks the catalogue's
  executable. A cache that is missing, truncated/garbage, or the October 2026
  encrypted `.vdat` container (with no library kept from a stage-1 run, see
  above) answers one clear, localized status (-32002):
  "Start Ubisoft Connect once and sign in so Platypus can read your games"
  ("Lancez Ubisoft Connect une fois et connectez-vous…" in French); it is not
  an error per call and never crashes on garbage.

The library reader is written only from the public formats in
`docs/research/ubisoft-library-format.md` (issue #197 leaves the project
licence open, so no code was ported from any project).

Updates and checks were tested live on 2026-12-29 (game 111, an update of 0
bytes and damaged files): auto-patching turned off and staying off, an update, a
clean check, damage counted, a canceled check, a repair, and a download paused
and canceled. What the next live test must look at (#10):

- A repair paused, then resumed, and a new repair after a canceled one: the
  queued download goes on (`MessageSetActiveDownload`, `MessageResumeDownload`
  when the client didn't resume it by itself), with no `MessageVerifyGameRepair`
  over it, and the check after it finds nothing.
- An update paused, then resumed, during a real download: the same, without
  starting over.
- A game with an update to do doesn't launch, says so at once, and shows its
  update.
- A real update clears `myHasPendingPatch`: after the update, the plugin's log
  says "the client cleared the pending update of <id>", or "the client still
  calls the update of <id> pending after it ran" (or that it didn't answer within
  15 s). If it stays pending, the game shows no update for a week, and whether it
  then launches is what to look at: the client may still ask for the update in
  its own window (the launch ends after 3 minutes and the update shows again).
- A repair canceled during its download, then an update: the queued download is
  finished, and `MessageDownloadGame` is sent after it while a patch is pending.
- A launch with a long silent step before the game's first program (a large
  cloud-save download, say) isn't cut by the 3 minutes.
- A launch that installs dependencies for the first time isn't cut short.
- The value of `myIsDownloadNeeded` for a game uninstalled in the visible client,
  and what is left of its folder and registry entry: it must read as not
  installed at the next refresh.
- An install paused during its download, then resumed.

Pending a real prefix and a Ubisoft account (untouched by this plugin):

- L-U1: the Connect install folder (`UbisoftConnect.exe` vs `upc.exe` is a
  guess until then), login webview under our Wine/Proton, the cache paths
  and ownership file name on a real account, whether `uplay://launch` takes
  the catalogue's product id, and process matching for `find`.
- L-U2: one small game install + launch, and whether the client rewrites the
  catalogue cache on install/update (the watch also keys on the install
  registry, so an install still completes without it).
- Blocked: phase B web API (needs product decision Q-U1); reading the
  encrypted `.vdat` cache (needs the prefix's DPAPI user secrets, so the
  entitlement endpoint is the fallback).

### Live checklist for the hidden windows (#236)

With the real client (GE-Proton11-3, xfwm4 and gamescope), the helper kept every
`upc.exe` window unmapped in refreshes, launches, stops, hidden installs and
uninstalls, once it sealed the windows the client draws per pixel. To check again
on a new Wine or client, recording every window mapped:

- a refresh, a launch (its end included), an install and an uninstall: no window
  of `upc.exe` is mapped or takes the focus. That includes the main window
  (`Chrome_WidgetWin_1`), the "Installing …" one (714x454) and the start window
  (`uplay_start`, where the client asks about required patches);
- the log has "platypus-hide: the client's window … (class) stays unmapped" for
  each, with "its own layered style sealed" for those the client draws per pixel
  (`uplay_download`, `uplay_start`, its dialogs and notifications). "(it was
  already shown)" means one showed for a moment: compare with the recording.
  "the client asked to show its window … (class)" is logged once per window:
  for anything but the main window, it may mean a question nobody could see;
- the install, licence included, and the uninstall still finish: the client
  waits for no answer in a window nobody sees;
- the game's windows show and take the focus as usual;
- the visible client ("Open Ubisoft Connect") shows its window and, after a
  hidden run, still has its tray icon;
- "Arrêter" closes the game alone, and the client then syncs and quits;
  "Forcer l'arrêt" leaves no `upc.exe` behind.

## Store page

The manifest's `storefront` opens `https://store.ubisoft.com/` in Platypus's
Store browser. Its domain `ubisoft.com` covers the sign-in
(`connect.ubisoft.com`) and the account pages, and `ubi.com` the store's own
links to `store.ubi.com`, which redirects to it; third-party sign-in and
payment pages leave them, and open in the user's browser when they agree. Only
the user browses there: the plugin calls nothing on it.

## Pinned installer

`client.setup` downloads
`https://ubistatic3-a.akamaihd.net/orbit/launcher_installer/UbisoftConnectInstaller.exe`
(silent `/S`, Lutris `ubisoft-connect-latest` recipe) and refuses anything
whose size or SHA-256 differs from the pin in `installer.go`
(`installerSHA256`, `installerSize`).

To bump the pin: download the new installer once from the same URL,
`sha256sum` it, replace the hash, size and date in `installer.go` (the
comment above the constants), delete the download. Never commit the binary.

Nothing applies the rest of the Lutris recipe yet: winetricks
`d3dcompiler_43` + `corefonts`, and the overlay-off `settings.yaml`, stay as
noted in #195.

## Test hooks (never set in production)

- `PLATYPUS_UBISOFT_INSTALLER_URL` / `_SHA256` / `_SIZE`: override the
  installer pin, so tests drive the real fetch path through a loopback
  server.
- `PLATYPUS_UBISOFT_WATCH_TIMEOUT` / `_WATCH_POLL`: bound the
  install/uninstall watch.
- `PLATYPUS_UBISOFT_SIGNIN_GRACE`: overrides the signin grace.
- `PLATYPUS_UBISOFT_T_<NAME>` (seconds): stage-1 timeouts (`ATTACH`, `LOGIN`,
  `PASSAUTH`, `SWAP`, `STEP`, `CALL`, `GRACE`, `SHUTDOWN`, `REPLY`, `TERMS`, `ATONCE`, `IDLE`,
  `POLL`, `DISK`, `GAME`, `START`, `PROGRAM`, `GONE`, `INSTALL`; defaults in
  `stage1.go`).
- `PLATYPUS_UBISOFT_PROC_SYS`: the `/proc/sys` root of the user-namespace
  check; `PLATYPUS_UBISOFT_WINE_TMP`: the folder holding Wine's
  `.wine-<uid>` server dirs; `PLATYPUS_UBISOFT_WINESERVER_GRACE`: how long a
  start waits for a lingering wineserver.
