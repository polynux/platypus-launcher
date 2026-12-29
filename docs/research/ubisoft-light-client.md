# Ubisoft Connect light client under Wine

Research notes for running Ubisoft Connect as a hidden, low-footprint backend that Platypus drives over the client's own
JS↔native bridge. Gathered from four agent runs on arco-b550 (a first spike, then Opus, Gemini and DeepSeek in parallel),
all against a **copy** of the Platypus Ubisoft prefix. The real Platypus prefix was never touched.

> The prototypes, logs and the copy prefix (`~/.cache/platypus-ubi-spike`, `/tmp/ubi-*` on arco) were deleted on
> 2026-12-13 because they held a live session. Paths below that point there are historical; section 9 keeps the tool
> sources. Direction and decisions: [ubisoft-options.md](ubisoft-options.md) (issue #10).

## 1. Status

- **Date:** 2026-12-13.
- **Client versions:** the copy prefix started at build **13423** (the version still in the real Platypus prefix) and
  updated itself to **13459** on its first start. Every live result below is from **13459**. Nothing was re-checked on 13423.
- **CEF:** `libcef.dll` 135.0.20+ge7de5c3+chromium-135.0.7049.85 (Chrome/135.0.7049.85, V8 13.5.212.10, DevTools protocol 1.3).
  - PE32 i386, ImageBase `0x10000000`, SectionAlignment `0x1000`, FileAlignment `0x200`,
    DllCharacteristics `0x4140` (DYNAMIC_BASE | NX_COMPAT | GUARD_CF), 233 named exports, ~187 MB.
  - **API hash (platform):** `ffc8882b60d50b68ef626e045f253b4e3e4ed94e`. It is embedded in both `libcef.dll` and
    `UplayWebCore.exe`, next to the check string `API hashes for libcef and libcef_dll_wrapper do not match.`
    (found statically with `strings`; not read from a live `cef_api_hash` call).
  - User-Agent: `Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) ConnectPC Safari/537.36`.
- **Runtime used:** GE-Proton11-3's `wine` run directly (not umu), on a private Xvfb (`:97`), with no GPU (Vulkan ICDs pointed at
  `/nonexistent.json`, Mesa GLX/EGL, `CUDA_VISIBLE_DEVICES=`), no sound, everything under `nice -n 19`.
- **Verified live (13459, copy prefix):**
  - The bridge protocol, the shell-driven login sequence, and the startup message order (both directions captured).
  - Install, progress and uninstall of one small game (Prince of Persia: The Sands of Time, game id 111, ~2 GB) driven entirely
    from the 2 KB bridge page, under **realigned libcef + stock D3D**.
  - The final stage-1 configuration (realigned libcef + D3D off for `UplayWebCore.exe` + `-uplay_silent` + pasta namespace +
    page swap): login and bridge queries work; **~760 MB PSS, ~2.5% CPU, 18 processes**, logged in and idle.
- **Verified live later on 2026-12-13 (client 13423, test copy logged in by hand):** install and uninstall under the final
  D3D-off configuration, game launch through the bridge and through `uplay://launch`, the game surviving a killed client,
  and a clean `MessageShutdown`. Running games on the GPU needs one more per-exe setting (§5 step 2b).
- **Not verified:**
  - Download footprint under the final configuration.
  - Session expiry or renewal after the page swap; long-run stability.
  - Behaviour under umu or on a real GPU-backed display.
  - Whether the real prefix's saved session survived the copy being logged in ~10 times (earlier research says cloned prefixes
    can invalidate the original's session).

## 2. How the client is built

### Processes

Idle, stock: 17 processes (18 with a dialog or a download).

| Process | Role | Stock PSS |
|---|---|---|
| Wine plumbing: wineserver, services, 2× winedevice, plugplay, 2× svchost, rpcss, explorer (tray), tabtip | Wine | ~140 MB |
| `UbisoftConnect.exe` | Stub: starts `upc.exe` and exits | – |
| `upc.exe` (packed, 32-bit) | The CEF **browser process** and all real work: login hand-off, ownership, downloads, patching, `uplay://` | 450–490 MB |
| `UplayWebCore.exe` | CEF `browser_subprocess_path`: 1 GPU process, 2 utility (network, storage), 3 renderers (4 with a dialog) | ~1.8 GB together |
| `UplayService.exe` | Short-lived, logs at start | – |

Most of the stock memory is Wine loading a **private ~190 MB copy of `libcef.dll` into every CEF process**: with
FileAlignment `0x200` and DYNAMIC_BASE, Wine cannot map the sections file-backed, so every section except `.reloc` becomes
anonymous memory in each process. Section 5 fixes this.

### Where the UI comes from

- **ConnectView** (main window): remote, `https://connect.cdn.ubisoft.com/overlay/default/?env=prod&isStandalone=true&platform=pc&…`.
  A service-worker shell that loads versioned micro-apps (`library/2.49.0`, `game-dl-mgr/1.18.0`, `upn-login-form/2.20.0`, …).
  The bootstrap URL carries only `env, isStandalone, platform, deviceType, locale, spaceId, applicationId, country, region,
  ownershipGroup`: **no ticket or session id**.
- **Local views**: gzip archives `ui.pak`, `uicommon.pak`, `uicr.pak` in the client folder, served at `uplay://localhost/`
  (start/login view, install dialog `ui/view/download_setup/main.html`, modals, notifications, popup).

### The JS ↔ native bridge

There is no `cefQuery`, no local HTTP or WebSocket server. The only listening socket is UDP 5353 (mDNS).

- **Page → native.** The renderer (`UplayWebCore.exe`) injects two V8 native functions into every frame of upc's browsers.
  Both are non-writable and non-configurable, so they cannot be wrapped (the recorder logs them with a debugger logpoint instead).
  - `window.uplayUiMessage(name, json)`: used by local views (`LegacyUPC.SendMessage`).
  - `window.umpUiMessage(name, json, kind)`: used by the remote shell. `kind` is `1` for `Query*` and `-1` for `Message*`.
- **Native → page.** `CefFrame::ExecuteJavaScript` calling:
  - `window.umpMessage(name, obj, 1)` for the remote shell,
  - `window.uplayMessage(name, obj)` for local views,
  - `upc.OnInitialized(json, viewName)` as the local-view handshake.
- **Payload conventions.** JSON objects with `my*` fields.
  - Queries carry `myQueryName` and a `myDispatchId`; the answer is `QueryResult<Name>` with `myQueryResultName` and the same
    `myDispatchId`.
  - Messages carry `myMessageName`.
- **Routing.** Replies go only to the browser registered for that role. ConnectView gets everything. A local view
  (notifications) got **no** reply to `QueryGetComputerName` / `QueryGetDownloadQueue`. So ConnectView is the only usable bridge.
- **The bridge is per browser and origin, not per bundle.** Both functions exist on *any* page loaded at
  `https://connect.cdn.ubisoft.com/*` inside the ConnectView browser. Verified with a page served through CDP Fetch at
  `/overlay/platypus/min.html`. This is what makes the page swap in section 5 work.
- **Renderer-side classes** (RTTI in `UplayWebCore.exe`): `mg::ceffacade::v2::JsMessageRouterRendererSide`,
  `MessageRouterRendererSide`, `JsToastNotificationRendererSide`, `JsUpnInfoRendererSide`, `JsWindowControlsRendererSide`,
  4× `V8HandlerImpl`. Error string: `Wrong number of arguments for message request`.
- **CefProcessMessage / V8 names** in `UplayWebCore.exe` strings: `uplayUiMessage`, `umpUiMessage`, `uplayMessage`,
  `umpMessage`, `upcCloseBrowser`, `editableFocusedUpdatedMessage`, `browserViewApiVersion`.
- **Other native IPC**: named pipes seen by name only in upc.exe's memory: `uplay_protocol_ipc_pipe_`,
  `uplay_service_ipc_pipe_`, `uplay_api_process_ipc_pipe_`, plus overlay and crash-reporter pipes.

### Client switches

About 130 `-upc_*` / `-uplay_*` switches exist in upc.exe's unpacked memory (the file on disk is packed, so `strings` on it
finds none). Tested:

| Switch | Effect |
|---|---|
| `-uplay_silent` | The client's own "start in tray" flag (what it writes in the Windows Run key). Logs in from the saved session, CPU 1–4%. Install/uninstall dialogs still work. The main window still shows: about 4 s while the client signs in, and again for a moment after a game ends, with the focus each time (§5, "Keeping the client's windows unmapped"). |
| `-upc_enable_dev_ui_tools` | Opens CEF DevTools on a **fixed** `127.0.0.1:9222`. Needed for CDP. `--remote-debugging-port` is ignored. |
| `-upc_enable_dev_console` | Tried in the first spike; no separate effect was recorded. |
| `-upc_disable_ui` | No CEF at all: 11 processes, ~350 MB, 1.7% CPU. But the launcher log stops at `WinHub.cpp (493) Window is suppressed and will not be shown.`: no StartView, no login, no `uplay://`. Useless on its own. |
| `-upc_desktop_mode` | What `UbisoftConnect.exe` passes to `upc.exe`. |
| `-uplay_steam_mode` | Shows a login form (stopped without typing anything; the saved session still worked afterwards). |
| `-upc_silent_install <id>` | Needs login data on the command line ("No login data were provided"), then quits. Closed to us. |
| `-upc_no_patching`, `-upc_no_restart`, `-uplay_offline` | Not tested. |

- **`devargs.txt` / `testargs.txt`** in the client folder are read and appended to the client's own arguments.
- **Chromium switches never reach CEF**, whether on upc.exe's command line or in `devargs.txt`. upc.exe builds a fixed CEF
  command line.
- **Why:** the logging proxy (section 9) read `cef_settings_t` in `cef_initialize`. 32-bit layout, `size=240`, `no_sandbox=0`,
  `multi_threaded_message_loop=1`, `external_message_pump=0`, `windowless_rendering_enabled=1`,
  **`command_line_args_disabled=1`**, `browser_subprocess_path=…\UplayWebCore.exe`.
- **Workaround (the "front library"):** a proxy `libcef.dll` exports every symbol as a jump into the real library
  (renamed `libcef_orig.dll`) and wraps `cef_initialize`. When `CEFPROXY_ARGS=1` is set it writes `0` at offset 56 of the
  settings struct (`command_line_args_disabled`) before calling the real function. Chromium switches on upc.exe's command line
  then work (`--in-process-gpu`, `--renderer-process-limit=N`, `--disable-gpu` verified). Stage 1 does **not** need this:
  none of the switch combinations beat the D3D override (section 5).

### settings.yaml

Turning off overlay, spotlight, auto-patching, notifications and tray gave no measurable memory gain. `landingpage` is ignored.
`user.closebehavior: CloseBehavior_Minimize` plus closing the window stops rendering (CPU 178–380% → 1.6%), which only matters
for a visible window; `-uplay_silent` gets the same result.

## 3. Login sequence on 13459 (shell-driven)

Captured live in both directions with the recorder (section 9). Times are seconds after the recorder attached.

1. **StartView (local)** sends `UpcInit("StartView")`. Native answers `upc.OnInitialized(json, "StartView")` with keys
   `myBuildVersion, myClientInstallationType, myEnvironment, myIsLiteMode, myIsSteamMode, mySettings, myUplayId, …`.
   StartView sends `MessageStartViewUIInitialized` and `MessageAppReady`.
2. **Native → StartView:** `MessageStartupInit {myUplayId: 0}`, `MessageStartupCheckingForPatches`, then
   **`MessageStartupWaitingForConnectViewInit`**. Native **blocks here** until the ConnectView shell comes up.
3. **ConnectView shell** (t≈10.8 s): `QueryWindowGetState`, `MessageAppInfo {myVersion: "12.7.1"}`, `QueryGetUnsafeLogin`
   (answered with empty `myLogin`/`myPassword`), `MessageAppReady`, `MessageConnectViewUIInitialized`.
4. **Saved session:** `QueryGetSecureStorageItem {myKey: "RememberMeTicket", myCallerSpaceId: <spaceId>, myBucketSpaceId: <spaceId>}`.
   Native answers `QueryResultGetSecureStorageItem {myValue}`, where `myValue` is a JSON string with fields
   `email`, `userId`, `ticket` (the remember-me ticket). A second read asks for `myKey: "RememberDeviceAccounts"` (empty here).
5. **Shell JS calls Ubisoft directly:** `POST https://public-ubiservices.ubi.com/v3/profiles/sessions`.
   - Headers (from the shell's `rememberMeTicketLogin`):
     - `Authorization: rm_v1 t=<rememberMeTicket>`
     - `Content-Type: application/json`
     - `Ubi-AppId: <client app id>`: the shell's `applicationId`. The ConnectView bootstrap URL carries
       `applicationId=20adeb9c-6dad-404e-af1e-b12b4594e86e`, a client constant, not tied to the account. That it is also the
       header value is inferred, not captured.
     - `GenomeId: <genomeId>` (value not captured)
     - `Ubi-RequestedPlatformType: uplay`
     - optional `Ubi-RememberDeviceTicket: <rememberDeviceTicket>`
   - Body: `{"rememberMe": true}`.
   - Then `GET /v3/users/me`, `/v3/users/…/policies`, `GET /v2/profiles/me/iplocation`.
   - The other login variants in the same class use `Authorization: ubi_v1 t=<ticket>` (ticket refresh) and `Basic <base64>`
     (password login, Ubisoft's own form only).
6. **Shell writes back:** `QuerySetSecureStorageItem {myKey: "SessionInfo", myValue, myExpirationTimeOffset: 0, myIsPrivate: true, myCallerSpaceId}`
   and the same for `"RememberMeTicket"`: the ticket **rotates on every login**. Then `QueryGetPlatformAuthToken`
   (→ `myPlatformType`, `myPlatformToken`).
7. **Shell hands the session to native** (t≈11.8 s): `QueryPassAuthenticate` with
   `myUserId, myUbiTicket, mySpaceId, mySessionId, myProfileId, myClientIp, myServerTime, myExpiration, myIsOfflineSession`
   (ISO-8601 timestamps; `myIsOfflineSession: false`).
8. **Native** logs `AccountStartupUser.cpp User: <userId>` in the same second, pushes friends, `MessageProductsAdded {myProducts[{myId}]}`
   and one `MessageGameStateUpdated` per owned product, then answers (t≈15.5 s)
   **`QueryResultPassAuthenticate {myIsSuccess: true, myErrorCode: 13, myOwnershipGroup}`**.
   `myErrorCode` was 13 on success; treat `myIsSuccess` as the signal.

### Why Gemini's native-login theory was wrong for this build

Gemini's static reverse engineering concluded that upc.exe restores the saved session natively, so a UI-less client could log in
on its own. On 13459 it does not:

- Native stops at `MessageStartupWaitingForConnectViewInit` and only proceeds when the shell sends `QueryPassAuthenticate`.
- The remember-me refresh (step 5) is plain JS in the shell. Native only supplies the stored ticket.
- **Deciding test:** the 2 KB page served from the very first request (so Ubisoft's shell never ran and `QueryPassAuthenticate`
  was never sent).
  - Generic queries still answer.
  - `QueryGetConnectGameStateInfo` returns `myGamesMap: {}`.
  - `MessageDownloadGame` gets **no reply at all**.
  - No `AccountStartupUser` line.
- `-upc_disable_ui` never logs in either.

So login is mandatory and, on this build, shell-driven. The theory may describe an older build. Gemini was right about the
libcef duplication cause (FileAlignment + DYNAMIC_BASE).

## 4. Bridge messages Platypus needs

All sent from the bridge page with `umpUiMessage(name, JSON.stringify(payload), kind)`. Exact field names as captured.
Login first: without a successful `QueryPassAuthenticate` the install flow is dead.

### Install (verified live, realigned libcef + stock D3D)

| Step | Page → native | Native → page |
|---|---|---|
| 1 | `MessageDownloadGame {myGameId, mySetActive: true}` | `MessageDownloadSetupInit`, `MessageDownloadSetupLanguageRequired {myLanguages, …}` |
| 2 | `MessageDownloadSetupLanguageSelected {myGameId, myLanguage: "en-US", myInstalledLanguages: ["en-US"]}` | `MessageDownloadSetupInstallDirRequired {myInstallDir, myRequiredDiskSpaceInBytes, myAvailableDiskSpaceInBytes}` |
| 3 | `MessageDownloadSetupInstallDirSelected {myGameId, myCreateDesktopShortcut: false, myCreateStartMenuShortcut: false}` | `MessageDownloadSetupLicensesAcceptanceRequired {myLicenses: [{myIdentifier, myVersion, myFormat, myLocales: [{myLanguage, myText}]}]}` |
| 4 | `MessageDownloadSetupLicensesAccepted {myGameId}` | `MessageDownloadSetupCompleted`, `MessageGameDownloadAdded`, `MessageDownloadQueueUpdated`, `MessageDownloadStateUpdated`, `MessageDownloadAllocatingDiskSpaceProgress`, `MessageDownloadProgress` (push), `MessageDownloadMandatoryFilesCompleted`, `MessageInstallCompleted {myGameId}`, `MessageDownloadCompleted`, `MessageGameStateUpdated {myState: 3, myInstallDir}` |

- **Licence text** is in `myLicenses[].myLocales[].myText` of step 3's reply. Platypus must show it and send step 4 only after
  the user accepts.
- The install opens a local view `uplay://localhost/ui/view/download_setup/main.html` (one extra renderer). Nobody needs to
  answer it.
- `myInstallDir` arrives in step 3; the captured flow kept the client's default.

### Progress

- **Push:** `MessageDownloadProgress {myId, myProgress: {myBytesDownloaded, myBytesToDownload, mySessionBytesPerSecond, …}}`, about once a second.
- **Pull:** `QueryDownloadProgress {myGameId}` → `QueryResultDownloadProgress {myIsPaused, myProgress: {…, myEtaInSeconds}, myChunks}`.
- **Queue:** `QueryGetDownloadQueue` → `QueryResultGetDownloadQueue {myIsPaused, myDownloads}`.
- Measured: the ~1.7 GB test game installed at ~60 MB/s from the bridge page.

### Uninstall (verified live)

1. `MessageUninstallGame {myGameId}` → `MessageConfirmUninstallGame {myGameId, myUplayId, myName}`.
2. `MessageUninstallGameConfirmed {myUplayId, myGameId}` → `MessageGameStateUpdated {myState: 1}`, `MessageGameUninstalled {myGameId, myUplayId}`.
   **`myGameId` alone is silently ignored**: both ids are required.
3. To cancel: `MessageUninstallGameDeclined {myUplayId}`.

`MessageUninstallGame` → `MessageConfirmUninstallGame` also works without login (locally installed games are still known).

### Launch (verified live 2026-12-13, client 13423, stage 1 + GPU split from §5)

- From the bridge page: `pbSend('MessagePlayGame', {myGameId: 111, myExeIndex: 0, myExeArguments: "", myLaunchSource: "SHELL", myProtocolSource: "BETACLIENT"}, -1)`.
- Native → page (ConnectView gets all of it), times after sending:
  - `MessagePlayStart {myGameId, myGameName, myUplayId}` (+12 ms)
  - `MessageRunningInstallScript` (+25 ms)
  - `MessageInstallingDependency` (first launch only; ~23 s of dependency installers)
  - `MessagePlayLaunchingGame` (+24.7 s), `MessageGatheringHardwareInfo` (+25.0 s)
  - `MessagePlaySessionStarted {myGameId, myPlayingGameData{myProductId, …}}` (+38.6 s), `MessageDownloadPaused`
  - Second launch: game up in ~4 s.
- The client opens the local view `uplay://localhost/ui/view/start/main.html` as a launch splash. It also gets
  `MessagePlayGameStart {myGame{…}}` and `MessageGamePatchInit`. Nobody needs to answer it.
- No EULA or first-run prompt from the client.
- Game end: `MessagePlaySessionEnded {myGameId}`, `MessageDownloadResumed`,
  `MessagePlayEnd {myGameId, myGameIsNotInPlayableState: false, myStreamingModeExitCode: 0}`.
- `uplay://launch/111/0`: `wine start "uplay://launch/111/0"` inside the namespace works with the stage-1 client running
  (handler: `UbisoftConnect.exe "%1"`). Same replies, starting with `MessagePlayStart`.
- Test game: exe index 0 is `PrinceOfPersia.exe`, a wrapper that loads `uplay_r1_loader`. It starts `POP.EXE`, which uses d3d9.
  With sound disabled, the wrapper shows "Cannot initialize Sound Driver" (Répéter/Annuler); Annuler continues.
- Statically, the test game's exe loads `uplay32.dll` → `uplay_r1_loader.dll` (`UPLAY_Start`), so games need the running client.

Where the payload comes from (cached shell bundles `overlay/default/assets/index-*.js`, `plugin-pc-*.js`, `plugin-client-*.js`):

- Converter: `MessagePlayGame {myGameId, myExeIndex: exeId ? exeId : 0, myExeArguments: exeArguments, myLaunchSource: initiator, myProtocolSource: initiatedFrom.toUpperCase()}`.
- `initiatedFrom` is always `"BetaClient"` in the PC game-management API, so `myProtocolSource: "BETACLIENT"`.
- `initiator` is a free string: `"SHELL"` (default), `"QUICK-LAUNCH"` (quick launch), `"DEEPLINKS"` (deep links), or the
  calling micro-app's `appName` (library, product details).
- From the bridge page: `pbSend('MessagePlayGame', {myGameId: 111, myExeIndex: 0, myExeArguments: "", myLaunchSource: "SHELL", myProtocolSource: "BETACLIENT"})`, context `-1`.
- Local-view variant (`uicommon.pak`, `PlayGame(aGameId, aExeIndex, aSource, aIsLaunchedWithGamepad)`):
  `{myGameId, myExeIndex, myLaunchSource, myIsLaunchedWithGamepad}`. The same file sends `QueryGetGameStartArguments {myGameId, myRequestId}`.
- Downloads use a numeric `myDownloadTriggerInfo.myInitiator`: Unknown 0, BrandedInstaller 1, LaunchProtocol 2,
  InstallProtocol 3, InstallProtocolRetail 4, BetaClient 5, XboxApp 6.

### Stopping the client

- `MessageShutdown` (no payload) quits cleanly: "Received shutdown message (quit), returnCode: 0", all processes gone in 5–8 s.
  A staged client update was **not** applied by that quit.
- While a game runs, it is refused at once with `MessageShutdownFailedGameRunning`; the client stays up.
- Killing upc.exe and every UplayWebCore.exe with SIGKILL at the game menu:
  - The game keeps running and stays playable (observed 316 s).
  - The wrapper shows a non-fatal "The Uplay client cannot be detected… we recommend that you exit the game and restart the Uplay client. [OK]".
  - No respawn, no DRM exit.
  - `wineserver -k` kills the game too.

### Install additions (re-verified under realigned libcef + D3D off for UplayWebCore.exe)

- Extra pushes seen:
  - `MessageDownloadServiceConnectionRestored`, `MessageDownloadLanguageUpdated`, `MessageGameDownloadActiveChanged`
  - `MessageDownloadStateUpdated` (states 1 → 2 → 8 → 2 → 7)
  - `MessageNotificationAdded`, `MessageDownloadReadmesAndManualsUpdated`, `MessageDownloadResumed`
- Licence: EULA v200, English text ~28.5k characters.
- 1.72 GB in 48 s (~36 MB/s).
- Uninstall also re-verified under D3D off (~4 s): `MessageConfirmUninstallGame`, then
  `MessageUninstallGameConfirmed {myUplayId, myGameId}`, then `MessageGameStateUpdated {myState: 1}` and `MessageGameUninstalled`.

### Updates (client 13459, 2026-12-28)

In this section and the three after it, **[live]** was seen in a real session on the test game (111), and **[code]** was only
read in the shell's bundles, never sent or received.

**Auto-patching is on by default, and the client starts a pending update by itself at sign-in, before the page swap** [live].
Any hidden run (refresh, launch, install) can therefore start one.

How an update shows:

- `QueryGetConnectGameStateInfo {}` → `myGamesMap[id].myHasPendingPatch`, `myIsDownloadNeeded`, `myIsAutoPatchEnabled` [live].
- `QueryGetGamesWithPendingPatches {}` → `{myProductIds: [int]}` [live].
- The flag only means something for an installed game: dozens of games that aren't installed also report
  `myHasPendingPatch: true` [live]. The shell requires `hasPendingPatch && isUninstallable` [code].
- `myState` stays 3 on an outdated game. `MessageGameStateUpdated.myIsDownloadNeeded` is true while the update runs, then
  false [live].
- `myHasPendingPatch` stayed true after a completed update in a forced test (faked version id) [live]: not proof of success or
  failure on its own.
- `MessageGamePatchInformationUpdated {myGameId, myIsGamePatchAvailable}` exists [code].

Starting one:

- The shell's Update button [code]: `MessageDownloadGame {myGameId: <number>, myDownloadTriggerInfo: {myBrandedInstallerInfo: {myId: <initiator>}, myInitiator: 5}, myPriorityOrder}`.
  The older local UI sends `{myGameId, mySetActive: true}`, like an install. Neither was sent for an update: the live ones
  started by themselves.
- Auto-patch setting: read with `QueryGetGameAutoPatchSettings {myProductId}` → `{myEnabled, myProductId}` [live], written with
  `MessageEnableGameAutoPatching {myProductId, myEnabled}` [code].

Sequence [live, a zero-byte update]:

1. `MessageGameDownloadAdded {myDownload: {myId: "111", myGameId: 111, myType: "DownloadType_Edison", myState: 0, myIsActive}}`
2. `MessageGameDownloadActiveChanged {myId}`
3. `MessageGameStateUpdated {myState: 3, myIsDownloadNeeded: true}`
4. `MessageDownloadStateUpdated {myId, myProductId, myState: 2}`
5. `MessageDownloadProgress {myId, myProgress: {myBytesDownloaded, myBytesToDownload, myRequiredBytesDownloaded, myRequiredBytesToDownload, mySessionBytesPerSecond, myBytesPerSecond, myMaxBytesPerSecond, myEtaInSeconds, myRequiredEtaInSeconds}}`
6. `MessageDownloadMandatoryFilesCompleted {myGameId, myWasDownloaded}`
7. `MessageInstallCompleted {myGameId}`: not the end, only the required files are there
8. `MessageGameStateUpdated {myState: 3, myIsDownloadNeeded: false}`
9. `MessageDownloadStateUpdated {myState: 7}`
10. `MessageDownloadCompleted {myGameId}`: the end

- Failure [live]: `MessageDownloadFailed {myId, myError}`, then download state 5.
- Queue: `QueryGetDownloadQueue` → `{myIsPaused, myDownloads: [{myId, myGameId, myType, myState, myIsActive}]}`; push
  `MessageDownloadQueueUpdated {myUpdateType, myDownloads}` (0 added, 1 removed, 2 priority changed).

Prompts. None came up live. Possible [code]:

- During the setup: the `MessageDownloadSetup…Required` family (Language, InstallDir, LicensesAcceptance, GameComponents,
  Activation, WithdrawalAcceptance, SwitchToOnline); `MessageDownloadSetupFailed {myGameId, myError, myPrivateError}`
  (0 generic, 1 privileges, 2 inaccessible, 3 connectivity, 4 path too long); `MessageNewerVersionPartiallyDownloaded {myGameId}`,
  answered by `MessageNewerVersionContinueDownload` or `MessageNewerVersionContinueInstall {myGameId}`.
- At launch, with a pending patch: `MessageGamePatchInit {myGameId, myIsLaunchOfflineSupported}`, then
  `MessageGamePatchInfo {myIsForced, myIsRequired, myIsNewPatch, myItems}`. Answers, without a payload:
  `MessageGamePatchAccepted`, `MessageGamePatchDeclined`, `MessageLaunchGame`, `MessageCancelPlay`,
  `MessageCancelPlaySwitchToOffline`. A licence can come here (`MessageGamePatchAcceptLicenseRequired {myLicenses, myLanguageCountryCode}`,
  answered by `MessageGamePatchLicensesAccepted`). `MessageGamePatchFailed` is a failure.

Seen when Platypus drove it (2026-12-29, the same zero-byte update) [live]:

- The Update button's message (`myInitiator: 5`, `myId: "SHELL"`, no `myPriorityOrder`) starts it, with the sequence above.
- `MessageEnableGameAutoPatching {myEnabled: false}` takes, and stays off at the next starts.
- `myHasPendingPatch` was true again at the next refresh after the update completed. The faked update never rewrote the
  installed version id, so a real one may clear it. None of the messages gives a version to compare.
- A launch with a pending patch: `MessagePlayGame` → `MessagePlayStart`, then nothing on ConnectView, ever, and no
  `MessageGamePatch…`. The client asks in its own hidden start window, `uplay://localhost/ui/view/start/main.html`: "Update
  required… required to launch the game" (Cancel / Download update), with `myIsForced: true, myIsRequired: false,
  myIsNewPatch: true`. `MessageCancelPlay` from the bridge page does nothing there.
- A download paused in the queue is listed at the next sign-in (`MessageGameDownloadAdded`, state 3), and the client resumes
  it by itself (state 2).

### File check and repair (client 13459, 2026-12-28)

Check [live, 14.6–19.8 s for 1.7 GB]:

1. `MessageVerifyGame {myGameId}` (optional `myInstallDir` [code])
2. `MessageVerifyingGame {myGameId, myName}`
3. `MessageVerifyGameProgress {myGameId, myFilename, myFileProgress, myTotalProgress}` (both 0 to 1, no byte counts)
4. `MessageVerifyGameCompleted {myGameId, myCorruptedMandatoryFilesCount, myCorruptedOptionalFilesCount}`

Repair [live], in the run whose check found the damage:

1. `MessageVerifyGameRepair {myGameId}`
2. `MessageGameStateUpdated {myState: 1, myIsDownloadNeeded: true}`: a game under repair reads as "not installed"
3. `MessageVerifyGameResolveCompleted {myGameId}` 6–16 ms later: not the end, the download starts after it
4. The download sequence above (with state 8 and `MessageDownloadAllocatingDiskSpaceProgress {myId, myProgress}`), to
   `MessageDownloadCompleted`

| Result | Signal |
|---|---|
| Files fine | Completed, both counts 0 [live] |
| Damage | Completed, sum of the counts > 0 (files) [live] |
| Repaired | `MessageDownloadCompleted`, `myState` 3, `myIsDownloadNeeded` false [live] |
| Check failed | `MessageVerifyGameFailed` (seen live for a repair) |
| Repair failed | `MessageDownloadFailed {myId, myError}` (seen live for an update, not a repair) |

- The client gives no total of files checked, and no separate count of missing files.
- The shell offers no check offline, on an expired or running game, on a legacy download, or while `myIsDownloadNeeded` is
  true [code]; one sent while it was true still worked [live].
- Damage found and not repaired: the next run reports state 1 with `myIsDownloadNeeded: true` [live].
- **A repair over a queued download fails** [live, 2 of 2]: with the download of an earlier repair paused in the queue,
  `MessageVerifyGameRepair` wipes `uplay_download/<id>` with that download's `.state` file, then come
  `MessageVerifyGameFailed`, `MessageDownloadFailed {myError: 1}` and state 5. Resume the queued download instead.
- A check, even a clean one, clears the "already ran" marks of the game's install scripts: the next launch probably runs them
  again (untested).

### Controlling downloads and checks

Pause, resume of one game and cancel of a check were sent live on 2026-12-29; the others are [code].

| Action | Message | Reply |
|---|---|---|
| Pause (the whole queue) | `MessagePauseDownload`, no payload | `MessageDownloadPaused`, then state 3 [live] |
| Resume | `MessageResumeDownload`, no payload | `MessageDownloadResumed` |
| Resume one game | `MessageSetActiveDownload {myId}`, then `MessageResumeDownload` | the same |
| Cancel an update or repair | `MessageCancelDownload {myId}` | `MessageDownloadCancelled`, probably state 6 |
| Cancel a check, decline a repair | `MessageCancelVerifyGame {myGameId}` | `MessageVerifyGameCancelled` [code]; no answer ever came live |
| Priority | `MessageSetDownloadPriorityOrder {myGameId, myPriorityOrder}` | queue update type 2 |

- `myId` is the game id as a string; `myGameId` is a number.
- `MessageDownloadPaused` and `MessageDownloadResumed` also come around game sessions and finished downloads.
- Quitting in the middle of a repair works as a pause [live]: `MessageShutdown` is accepted, and the download goes on by itself
  at the next sign-in.

### State values (`index-3ba1785a.js` [code])

- Game `myState`: 0 None, 1 Downloadable, 2 Installable, 3 Playable. None means "update" or "damaged".
- Download `myState`: 0 Init, 1 ResumeFiles, 2 InProgress, 3 Paused, 4 NetworkError, 5 Failure, 6 Cancelled, 7 Completed,
  8 AllocatingDiskSpace.
- `MessageDownloadFailed.myError`: 0 Generic, 1 Disk, 2 DiskFull, 3 DiskAccess.

### Library and state queries used

| Query / push | Answer | Notes |
|---|---|---|
| `MessageProductsAdded` (push after login) | `{myProducts: [{myId}]}` | Owned products |
| `MessageGameStateUpdated` (push) | `{myUplayId, myGameId, myState, myIsRetailInstall, myIsUninstallable, myIsDownloadNeeded, myInstallDir}` | Seen: `myState` 1 = not installed, 3 = installed |
| `MessageAddOnStateUpdated` (push) | `{myAddOnId, myGameId, myState}` | |
| `QueryGetConnectGameStateInfo` | `{myGamesMap}` | `{}` when not logged in |
| `QueryIsPlaying` | `{myIsPlaying, myGameId}` | Works without login |
| `QueryGetRunningProduct` | `{myAddonId}` | |
| `QueryBackboneNetworkStatus` | `{myIsConnected}` | Works without login |
| `QueryDownloadServiceConnectionStatus` | `{myIsConnected}` | Works without login |
| `QueryGetSettings` | `{mySettings}` | Works without login |

### Library enumeration and metadata (verified live on 13459, 2026-12-13)

The native backend (`upc.exe`) decrypts `configurations.vdat` and `user.vdat` itself. After `QueryResultPassAuthenticate {myIsSuccess: true}`, it exposes the owned PC library over the bridge, so Platypus doesn't need to read the encrypted files:

- **`QueryGetConnectGameStateInfo {}`** is the single call to use. It answers `QueryResultGetConnectGameStateInfo {myGamesMap}`, keyed by game id as a string, with every owned PC game and no DLC, bundle or consumable noise. The test account had 44 games here, against 571 ids in `QueryGetOwnedProductIds` and 744 entries in `QueryGetProducts`. Each entry gives:
  - **Identity and catalogue:** `myId`, `myName` (the title), `mySpaceId`, `myApplicationId`, `myPlatform`, `myReleaseState`, `myOwnershipState`, `myAddOns`, `myBranches`, `myCurrentBranchStr`.
  - **Install state:**
    - `myState`: `1` = not installed, `3` = installed.
    - `myInstallationFolder`: an empty string when not installed.
    - `myIsUninstallable`, `myIsDownloadNeeded`, `myHasPendingPatch`, `myIsAutoPatchEnabled`, `myAvailableLanguages`, `mySelectedLanguage`.
  - **Launch targets:** `myExecutableList: [{myIndex, myDescription}]` (for example `0: "Singleplayer"`, `1: "Multiplayer"`) and `myLaunchArguments`. **The bridge never gives the actual `.exe` file names.** `MessagePlayGame` takes `{myGameId, myExeIndex}`, and upc.exe finds the binary itself.
- **`QueryGetProducts {}`** and **`QueryGetProduct {myProductId}`** return the full legacy product tree (`myGame`, `myBundle`, `myPackage`, `myConsumable`). Don't filter on `myConfig.myIsHiddenToPlayer`: it is a legacy flag, `true` on most older games.
- **`QueryGetOwnedProductIds {}`** returns a flat `[int]` list of every owned product id: games, DLC and entitlements.
- **`QueryGetGamesWithPendingPatches {}`** returns `{myProductIds: [int]}`.
- **`QueryGetBranches {myGameId}`** returns `{myBranches, myActiveBranchStr}`.
- **Pushes right after login:** `MessageProductsAdded {myProducts: [{myId}]}`, then one `MessageGameStateUpdated {myUplayId, myGameId, myState, myInstallDir, …}` per owned game.

Example: game 111 is "Prince of Persia: The Sands of Time™", space id `6a88e57b-9097-4625-add2-889fa050de9d`, `myExecutableList [{0, "Prince of Persia Sands of Time"}]`.

#### Art, descriptions and release dates: web services only

The native bridge returns **no** cover, background or logo URLs, no image ids and no descriptions. The ConnectView `library` micro-app (2.49.0) and `product-details` (2.60.1) fetch them from Ubisoft's GraphQL service, using the `mySpaceId` values from `QueryGetConnectGameStateInfo`:

- **Endpoint:** `POST https://public-ubiservices.ubi.com/v1/profiles/me/uplay/graphql` (an Apollo batched JSON array).
- **Operations:**
  - `GetOwnedGames($spaceIds, $shouldIncludeStatsFields = false)`;
  - `GetGame($spaceId)` on product pages;
  - `GetOwnedGamesStatsData($spaceIds)`, which gives play time and completion.
- **Auth:** the session itself (`Authorization: ubi_v1 t=<ticket>`, `Ubi-SessionId`, `Ubi-ProfileId`), plus `Ubi-AppId` and the locale, region and country headers.
- **Fields per game:** `name`, `description`, `releaseDate`, `lowBoxArtUrl`, `backgroundUrl`, `logoColorUrl`, `logoFlatUrl`, `lowThumbnailUrl`, `avatarUrl`.
  - The images are public files on `https://ubiservices.cdn.ubi.com/<spaceId>/…`, but their names vary per game (hashes, `boxArt_mobile.jpg`, `lowBoxArt.jpg`), so they can't be guessed from the space id.
  - `backgroundUrl` can be null.
  - Older titles use the title as their description.

Options for Platypus, none of which uses the session itself:
1. Platypus's own online art lookup by title.
2. Reading the stock shell's own `GetOwnedGames` response passively over CDP before the stage-1 swap. It only works if the shell makes that call in `-uplay_silent` mode, which isn't verified yet.

## 5. Stage 1 recipe (build this now)

Keep Ubisoft's shell for the ~10–15 s login, hidden, then swap ConnectView to a 2 KB bridge page.

### Steps

1. **Realign `libcef.dll`** (`realign.py`, section 9). Rewrite the PE so that:
   - FileAlignment = SectionAlignment = `0x1000`;
   - every section's raw data sits at **file offset = RVA** (file layout = memory layout), `SizeOfRawData` rounded to `0x1000`,
     `SizeOfHeaders` = first section RVA, debug-directory `PointerToRawData` = `AddressOfRawData`;
   - the Authenticode security directory is zeroed (it lay past the last section);
   - the checksum is zeroed;
   - **DYNAMIC_BASE is cleared**, so the DLL always loads at its preferred `0x10000000` without relocation.

   Wine then maps libcef file-backed and shared across all CEF processes. upc.exe and `UplayWebCore.exe` run it unchanged.
2. **Disable D3D for `UplayWebCore.exe` only**: under `HKCU\Software\Wine\AppDefaults\UplayWebCore.exe\DllOverrides`, set
   `d3d11`, `d3d9`, `d3d10core` and `d3d12` to `""` (disabled), **`dxgi` to `builtin`**, and
   `...\UplayWebCore.exe\Direct3D` `renderer` = `gdi`. The GPU process falls back to a software path.
   - Never disable `dxgi` (this recipe did until 2026-12-24). Chromium delay-loads it and crashes on purpose when it can't
     (`chrome::HandleDelayLoadFailureCommon`, exit code `0x80000003`). Each GPU process died that way, six times over ~20 s,
     until Chromium's last software fallback.
   - A renderer that asks for its GPU channel in that window gets none and asks again without a pause
     (`blink::WidgetBase::RequestNewLayerTreeFrameSink` / `FinishRequestNewLayerTreeFrameSink`), which starves the main thread's
     other tasks: the page stops answering DevTools, the "compositing is software now" notice never lands, and the login never
     finishes. Whether a run hit it was a race. Found with the public symbols of this stock CEF build (135.0.20).
2b. **Hide the GPU from upc.exe** whenever a real GPU is visible (always, when games run on the GPU):
    `HKCU\Software\Wine\AppDefaults\upc.exe\Direct3D`, value `renderer` = `gdi`.
    - Why: with NVIDIA OpenGL or Vulkan visible, upc.exe detects a hardware GPU and leaves the CEF GPU on. The D3D-off GPU
      process then falls back to software (`--use-gl=disabled`). The renderers started before the fallback loop at 100% CPU
      (in libcef native code, not JS), before or during login. Login may never finish. The loop's cause is the disabled
      `dxgi` of step 2: hiding the GPU here only made it rarer.
    - With llvmpipe (the Xvfb runs), upc.exe turns the CEF GPU off itself, which is why earlier runs never hit this.
    - With `renderer=gdi`, upc.exe reports "WineD3D DirectDraw Emulation". Login, swap and idle are normal under the full
      GPU environment.
    - No effect: `vulkan-1`/`winevulkan` = "" for upc.exe (Wine's Unix side still loads libvulkan), or starting the Wine
      desktop without Vulkan first.
3. **Start** `upc.exe -uplay_silent -upc_enable_dev_ui_tools` on a private Xvfb, under `nice -n 19`, **inside a private
   user+network namespace** (`unshare --user --map-current-user --net`, uid mapped to itself; mapping uid 0 breaks the client
   with `user.vdat (error 6)`). `pasta -f --config-net -t none -u none -T 53 -U 53` gives it outbound network with no inbound
   port forwards, and only DNS (port 53) reaches the host's loopback.
4. **Inside the namespace, attach to CDP** at `127.0.0.1:9222`, enable `Fetch` for
   `https://connect.cdn.ubisoft.com/overlay/platypus/*`, and watch the bridge for `QueryResultPassAuthenticate {myIsSuccess: true}`.
5. **About 1.5 s after that** (≈10–15 s after a cold start), `Page.navigate` the ConnectView target to
   `https://connect.cdn.ubisoft.com/overlay/platypus/min.html` and answer the paused request with `Fetch.fulfillRequest` serving
   the bridge page (`Content-Type: text/html; charset=utf-8`, `Cache-Control: no-store`). No DNS or hosts changes needed.
6. **Drive everything else** with `Runtime.evaluate` on that page (`pbSend`, `pbInbox`, `pbFind`), or with a
   `Runtime.addBinding` callback (`__platypus`) for push events.
7. **Stop** with `wineserver -k` for that prefix when the job is done; downloads persist and resume on the next start.

**Login can fail silently.** When the saved remember-me ticket is rejected, the shell sends
`QueryDeleteSecureStorageItem {myKey: "RememberMeTicket"}` about 0.3 s after `POST /v3/profiles/sessions`, opens
`upn-login-form`, and never sends `QueryPassAuthenticate`. Under `-uplay_silent` the hidden login form keeps one
renderer at ~100% CPU (888 MB PSS, 114% CPU, 20 procs measured on 13423). With no ticket stored at all, the shell shows the
form and sends nothing. So Platypus reads three things as "sign in again": that delete before any refreshed session was
written back, a failed `QueryResultPassAuthenticate`, or Ubisoft's password form visible on the page; it then stops the client
and points to Ubisoft's visible login. Silence, or a page that answers no ping, means the client **stalled** (try again), never
that the session expired: a slow but healthy login took ~2 min in some runs.
The self-update patch is only downloaded after login: a 13423 client stuck at the login form stayed on 13423.

**DXVK overrides vs the D3D-off override.** Proton puts `d3d11`, `d3d10core`, `d3d9`, `dxgi` and `d3d12` = `n` into
`WINEDLLOVERRIDES` for every process (`proton` script, `g_session.dlloverrides`). Wine applies environment overrides
before `AppDefaults`, so under umu/Proton the `UplayWebCore.exe` D3D-off override is likely undone. Under plain `wine`,
keep D3D DLLs out of the client's `WINEDLLOVERRIDES` and put each game's DXVK overrides under
`HKCU\Software\Wine\AppDefaults\<game exe>\DllOverrides`. The Proton-made prefix already has DXVK 3.0.2 DLLs in
`system32`/`syswow64` but no registry overrides. (From the proton source and Wine's load-order rules; not tested live.)

**Environment split (tested live).** Games inherit upc.exe's environment, so the client cannot keep a no-GPU environment.
Give the whole tree GPU access and keep the client off the GPU per exe:
- upc.exe: `Direct3D renderer=gdi`.
- UplayWebCore.exe: D3D DLLs disabled, Wine's builtin dxgi, `renderer=gdi`.
- Each game exe: DXVK under `AppDefaults\<exe>\DllOverrides` (`d3d9`/`dxgi` = `native`; the prefix's DXVK DLLs are in
  `syswow64`). This worked under plain `wine`: POP.EXE loaded the syswow64 DXVK d3d9 on NVIDIA Vulkan.
  Override both the wrapper and the real exe.
  The prefix has no DXVK `d3d8` (Wine builtin); GE-Proton ships one in `files/lib/wine/dxvk/i386-windows/`.

**Headless with gamescope.** `gamescope --backend headless` cannot run inside the user namespace (wlroots: "/tmp/.X11-unix
not owned by root or us"). Run gamescope on the host with an `nsenter` child. The client and game reach Xwayland through the
filesystem socket, and the DevTools port stays inside the namespace. Make the child a shell that waits on `wineserver -w`
after upc.exe, so killing upc.exe does not end gamescope (and the game).
Screenshot: `GAMESCOPE_WAYLAND_DISPLAY=gamescope-N gamescopectl screenshot <path>`.

### Keeping the client's windows unmapped

`-uplay_silent` doesn't keep the main window away (#236). Measured on a real client, 2026-12-29: mapped for 4.4–4.6 s at
sign-in, then again after a game (14 ms on gamescope; the client calls show, then hide, 33 ms apart), with the focus each time.
A hidden install also showed the client's "Installing …" window (714x454) for 12 s.
Platypus starts every hidden run through a small Windows program in the prefix, `platypus-hide.exe`
(`plugins/ubisoft-connect/cmd/platypus-hide`, pure Go, 32-bit), which starts `upc.exe` and keeps its windows unmapped.

- **Why the layered style.** Wine's X11 and Wayland drivers never map a window that has `WS_EX_LAYERED` but no layered
  attributes (Windows doesn't draw one either), however often its program shows it. The helper adds that style once, when a
  window is created, and the client goes on as if it were on screen. The real client leaves 744–836 ms between creating its main
  window and showing it; setting the style takes 32–39 ms. Hiding the window each time it shows is too late: it was mapped for
  7–9 ms, and took the focus, on every show.
- **Windows the client makes layered itself.** `uplay_download` (the "Installing …" window), `uplay_start`, its dialogs and its
  notifications are created with `WS_EX_LAYERED` and drawn with `UpdateLayeredWindow`, whose first call lets Wine map them.
  That call fails for a window that has layered attributes, so the helper sets some (`SetLayeredWindowAttributes`, alpha 0).
  Wine's drivers only note attributes set from the window's own process: the client's driver goes on waiting for them and never
  maps the window. The client shows `uplay_download` 390–570 ms after creating it, and the seal is in place within ~30 ms.
  No form of `MessageDownloadGame` avoids that window (`mySetActive` true, false or absent, or the shell's
  `myDownloadTriggerInfo`), and moving it under `HWND_MESSAGE` doesn't keep it unmapped.
- **What it matches.** Every top-level window whose process is `upc.exe`, owned or not, whatever its class: nobody needs to see
  or click one in a hidden run, which Platypus drives over the bridge. The first version matched the main window alone
  (unowned, `Chrome_WidgetWin_1`) and would have let the install window show. The helper hears of windows through an out-of-context WinEvent hook, so nothing is
  loaded into the client or a game.
- **What it must never hide.** Game windows, which belong to other processes, and anything of the visible client, which never
  starts through it.
- **The tray.** Wine's own tray window also showed (160x20 for ~1.7 s on xfwm4). Its explorer reads the policy
  `NoTrayItemsDisplay` once, when it starts, so the helper sets that value and removes it as soon as the tray is there.
- **Ending.** Wine gives the client a session of its own, so a stop signal only reaches the helper: a job object ends `upc.exe`
  with it, without the programs the client started (games, its updater). When the client exits and leaves a program of its own
  running, a second copy of the helper (`-watch`) goes on hiding until that is over.
- **Result.** With the first version, the main window was never mapped and never focused in 15 of 15 refreshes and launches (two
  games, xfwm4 and gamescope), for 12–14 MB PSS and 0.12 s of CPU a run. Games showed and took the focus normally. The wider
  match with the seal then ran against the real client (2026-12-29, GE-Proton11-3, xfwm4 and gamescope): no `upc.exe` window was
  mapped and the focus never moved in refreshes, launches of both test games, stops, three hidden installs (licence over the
  bridge included) and uninstalls. Without the seal, `uplay_download` was mapped for the whole install (28–37 s) and took the
  focus.
- **Risks.**
  - A client update that renames `upc.exe` shows its windows again: the "stays unmapped" log lines are then missing.
  - A window shown right after its creation is hidden late, after 3–30 ms, and may take the focus for that time.
  - A window that becomes layered by the client's hand only after its creation, or that the client itself gives layered
    attributes once shown, would still be mapped. None was seen to do either.
  - `uplay_start` was never seen shown, even with a faked required update, so its seal is proven only by `uplay_download`,
    which has the same style.
  - A question the client asks in one of these windows goes unseen, and the run then ends on its own timeouts.
  - It relies on what Wine's drivers do (read in GE-Proton11-3's source), so check it again on a new Wine.
  - A crash of the helper ends the client. In its first moments it would also leave the tray policy set: the plugin removes it
    before the client's next start.
- **Not measured yet:** updates and repairs through the helper, a real self-update of the client, KWin and Mutter, a Wayland session.
- **Rejected.** `Managed=N` still maps the window and gives it the focus; a Wine virtual desktop shows a desktop window; the null
  driver hides the games too; a private Xvfb is one more host dependency.

### Measured effect

PSS is the honest figure (RSS double-counts shared pages). CPU is % of one core, averaged over 20–30 s, idle unless stated.
PSS excludes the ~30–55 MB node recorder.

| Configuration | PSS MB | CPU % | Procs | Login / install / uninstall |
|---|---|---|---|---|
| Stock, window visible | 2437–2473 | 265–316 | 18 | yes / yes / yes |
| Stock, `-uplay_silent` (first spike) | 2284 | 3.8 | 17 | yes |
| Stock libcef, swapped to bridge page | 2338 | 1.4 | 18 | yes / yes / yes |
| Same, during a ~60 MB/s download | 2480 | 36.6 | 19 | – |
| Bridge page from the start, no login | 2130 | 1.4 | 18 | **no** / no / prompt only |
| Realigned libcef, bridge page from start, no login | 967 | 1.4 | 18 | no |
| Realigned + `-uplay_silent` + auto-swap | 1066 | 13.9 (just after login) | 18 | yes / yes / yes |
| Same, during download | 1146 | 71.7 | 19 | – |
| **Realigned + D3D off for UplayWebCore.exe + silent + auto-swap (stage 1)** | **~761** | **~2.5** | **18** | yes / not re-tested / not re-tested |
| `-upc_disable_ui` (no CEF, for reference) | 352 | 1.7 | 11 | **no login** |
| Stage 1 on client 13423, Xvfb, no GPU, idle | 817–820 | 4.8–5.4 | 18 | yes / yes / – |
| Same, during download (~40 MB/s) | 874 | 51.7 | 19 | – |
| Stage 1 + `renderer=gdi`, gamescope + GPU env, idle (+ gamescope/Xwayland ~150) | 773 | 4.6 | 18 | yes / – / yes |
| Same, client + game at its menu (+ gamescope/Xwayland 188) | 1079 | 36.6 | 22 | – |

Per-process in the stage-1 row: upc.exe ~340 MB, 3 renderers ~183 MB total, 2 utilities ~61 MB, GPU process ~37 MB (was
362 MB with D3D on, ~600 MB stock), Wine plumbing ~140 MB.

### Rejected options

| Option | Result | Why rejected |
|---|---|---|
| D3D off for `upc.exe` too | Client does not start (1 process left) | Breaks upc.exe |
| `--disable-gpu` (+ `--disable-gpu-compositing`), via proxy | 760–773 MB but 51–122% CPU | CPU burn |
| `--in-process-gpu --renderer-process-limit=1`, via proxy | 1007 MB, 1.1%, 15 procs | Bigger than stage 1 (GPU work lands in upc.exe, 630 MB) |
| `--renderer-process-limit=1` + D3D-off GPU process | 638–649 MB, renderer spins at ~100% CPU, startup hangs (also without DevTools) | Hangs |
| `--renderer-process-limit=2` + D3D-off GPU | 755 MB, 2.6%, 17 procs | No real gain, needs the proxy |
| Chromium switches via command line or `devargs.txt` without the proxy | No effect | `command_line_args_disabled=1` |
| Slim `settings.yaml` | 2.43–2.47 GB | No memory gain |
| Killing CEF processes | GPU process respawns; killing the main renderer makes upc.exe restart itself (`RESULT_CODE_KILLED` → restart) | Not controllable. A spare renderer stays dead (~200 MB saved), the local-views renderer comes back as two. |
| Kernel same-page merging for the libcef copies | Not tried | KSM off on this machine and needs root. Realign solves it anyway. |

## 6. Isolation: REQUIRED

**DevTools on `127.0.0.1:9222` has no authentication. Anything that can reach that port has full control of the logged-in
client:** it can run JS in the shell (read the session ticket, `RememberMeTicket`, cookies), send any bridge message
(install, uninstall, licence acceptance, launch), and navigate the browser. The port is also fixed, so it clashes with any
other Chromium debugger on 9222. **Never run `-upc_enable_dev_ui_tools` in the host's network namespace.**

How the namespace confines it:

- `unshare --net` gives the client its own loopback. Its `127.0.0.1:9222` is not the host's. Host processes, browser pages
  doing localhost or DNS-rebinding requests, and other users cannot connect to it.
- `pasta -t none -u none` forwards **no** inbound ports into the namespace. `-T 53 -U 53` only lets the namespace reach the
  host's DNS.
- The controller (CDP driver) runs inside the namespace via `nsenter -U -n --preserve-credentials`.
- **What it does not protect against:** code running as the same uid. The namespace's owner can `nsenter` it without root
  (that is how the controller gets in). That code can also read the prefix's `ConnectSecureStorage.dat` directly, so the
  namespace adds no new exposure there.

What Platypus must guarantee:

1. **No port forward** of 9222 (or anything) out of the namespace, ever: no `pasta -t`, no socat, no debug toggle.
2. **The namespace dies with the client.** The prototype's `sleep infinity` holder must become a supervisor that exits when
   upc.exe exits (and kills upc.exe and pasta if Platypus dies: `PR_SET_PDEATHSIG` or a process group Platypus owns).
3. **Short-lived client:** start it for a job (install, uninstall, launch, sync), stop it with `wineserver -k` afterwards.
   No idle client with an open DevTools port.
4. The CDP driver lives inside Platypus (or a helper it spawns inside the namespace), and logs **no** payloads that carry
   tickets, session ids or emails.

## 7. Zero-Chromium (wanted, deferred)

**Decision 2026-12-13:** stage 1 keeps the 10–15 s hidden shell render for login. Zero-Chromium is wanted by the user and
documented here so it can be built later.

**Goal:** no `UplayWebCore.exe` at all. A fake `libcef.dll` lets upc.exe believe CEF is running, Platypus does the session
refresh itself, and the bridge goes through the shim instead of a page. Estimated **~350 MB** (upc.exe ~216–330 MB + Wine
plumbing; the `-upc_disable_ui` run measured 352 MB with 11 processes) and ~1–2% CPU idle.

### The libcef shim

**Exports upc.exe actually calls** (live, logging proxy, first call per export, covering startup, stock login, swap and bridge
queries; install, uninstall and launch were not exercised with the proxy in place). Exactly **23**:

```
cef_api_hash                          cef_post_task
cef_browser_host_create_browser_sync  cef_register_scheme_handler_factory
cef_browser_view_create               cef_request_context_get_global_context
cef_browser_view_get_for_browser      cef_string_list_alloc / _free / _size / _value
cef_cookie_manager_get_global_manager cef_string_userfree_utf16_free
cef_currently_on                      cef_string_utf16_clear / _cmp / _set / _to_utf8
cef_dictionary_value_create           cef_string_utf8_clear / cef_string_utf8_to_utf16
cef_initialize                        cef_value_create
                                      cef_window_create_top_level
```

Everything else upc.exe does goes through CEF **struct vtables** (`cef_browser_t`, `cef_frame_t`, `cef_browser_host_t`, …).
Gemini's static RE counted ~72 libcef references in upc.exe; the live list is the one to build against, but the shim should
still export all 233 names (unused ones can `ExitProcess` with a log line, so a later client that starts using one fails
loudly). upc.exe reaches libcef through obfuscated thunks (no IAT-like table), and Wine `+snoop` recorded 0 calls on this
GE-Proton/wow64 build, so only the proxy method works for listing.

`UplayWebCore.exe` (all subprocess types) calls 18 at runtime (`cef_execute_process`, `cef_command_line_create`,
`cef_process_message_create`, `cef_v8_*` creators, `cef_v8_context_get_current_context`, string helpers, `cef_api_hash`).
These are irrelevant for the shim, since the shim never starts the subprocess.

**API-hash check:** both binaries carry the platform hash `ffc8882b60d50b68ef626e045f253b4e3e4ed94e`, and the wrapper
aborts with "API hashes for libcef and libcef_dll_wrapper do not match" on mismatch. `cef_api_hash` (CEF 135 signature
`const char* cef_api_hash(int version, int entry)`) must return byte-identical strings to the real 135.0.20 library for every
`entry`. Read them once from the real library with the proxy and embed them, and **refuse to load** (clear error) when the
client's embedded hash differs: that means a CEF upgrade.

**What each stub must return** (32-bit `__cdecl`, CEF C API structs with `size` fields and ref-counting):

| Export | Must do |
|---|---|
| `cef_api_hash` | The real library's strings (above). |
| `cef_initialize(args, settings, app, sandbox)` | Return `1`. Keep `app`; call `app->get_browser_process_handler()->on_context_initialized()` on the shim's UI thread, since upc.exe very likely creates its browsers there (unverified). |
| `cef_currently_on(tid)` | `1` when called on the shim thread that plays that CEF thread (UI, IO, FILE…), else `0`. Getting this wrong deadlocks or asserts. |
| `cef_post_task(tid, task)` | Queue `task->execute()` on the shim thread for `tid`, release the task, return `1`. |
| `cef_string_*`, `cef_string_list_*`, `cef_string_userfree_utf16_free` | **Real** implementations (allocation, UTF-8↔UTF-16, compare, list storage), not stubs. Copy CEF's semantics exactly, including the `dtor` field. |
| `cef_dictionary_value_create`, `cef_value_create` | Real, working value objects: upc.exe builds settings and messages with them. |
| `cef_register_scheme_handler_factory` | Return `1`; keep the `uplay://localhost` factory (only needed if local views are ever emulated). |
| `cef_request_context_get_global_context`, `cef_cookie_manager_get_global_manager` | Fake ref-counted objects; methods succeed and invoke completion callbacks asynchronously. |
| `cef_window_create_top_level`, `cef_browser_view_create`, `cef_browser_view_get_for_browser`, `cef_browser_host_create_browser_sync` | Fake `cef_window_t` / `cef_browser_view_t` / `cef_browser_t` / `cef_frame_t` / `cef_browser_host_t` whose vtable methods upc.exe calls return plausible values. Fire the client's `life_span_handler->on_after_created` and `load_handler` callbacks in the order Chromium would. Map `get_main_frame()->execute_java_script(code, …)` (native → page) to an event for Platypus. |

**Process model:** one process (upc.exe) plus Wine. The shim owns a few threads (UI, IO, FILE) and a pipe or socket to
Platypus. Native → page traffic arrives as JS source strings via `execute_java_script` (`window.umpMessage(name, obj, 1)`);
the shim parses name and JSON out and forwards them. Page → native traffic must arrive as the **CefProcessMessage** the real
renderer would send. The shim builds it and calls `client->on_process_message_received(browser, frame, PID_RENDERER, msg)`.

**Open questions for the shim:**

- The exact process-message name and argument list the renderer sends for `umpUiMessage(name, json, kind)` (probably the
  function name plus a list `[name, json, kind]`; see the `Wrong number of arguments for message request` error). Capture it
  by extending the proxy to wrap `cef_process_message_create` and the list setters in `UplayWebCore.exe`.
- Which vtable methods of browser/frame/host/window upc.exe really calls: fill unknown slots with logging traps and iterate.
- Whether upc.exe waits for `upc.OnInitialized` handshakes from the StartView (local view) before
  `MessageStartupWaitingForConnectViewInit`. The shim may have to emulate `UpcInit("StartView")`, `MessageStartViewUIInitialized`
  and `MessageAppReady` for it.
- What upc.exe does when a browser "crashes" or is closed (`upcCloseBrowser`), and the restart-on-renderer-death logic.

### The session refresh Platypus would do itself

Same steps as the shell (section 3), with Platypus standing in for it:

1. `QueryGetSecureStorageItem {myKey: "RememberMeTicket", myCallerSpaceId, myBucketSpaceId}` → parse `myValue`
   (`email`, `userId`, `ticket`).
2. `POST https://public-ubiservices.ubi.com/v3/profiles/sessions` with `Authorization: rm_v1 t=<rememberMeTicket>`,
   `Content-Type: application/json`, `Ubi-AppId`, `GenomeId`, `Ubi-RequestedPlatformType: uplay` (+ optional
   `Ubi-RememberDeviceTicket`), body `{"rememberMe": true}`.
3. Write back the rotated ticket and the session with `QuerySetSecureStorageItem` (`RememberMeTicket`, `SessionInfo`;
   `myExpirationTimeOffset: 0`, `myIsPrivate: true`). **Skipping this breaks the next start**, because the old remember-me
   ticket is spent.
4. `QueryPassAuthenticate {myUserId, myUbiTicket, mySpaceId, mySessionId, myProfileId, myClientIp, myServerTime, myExpiration, myIsOfflineSession: false}`,
   mapped from the sessions response (field mapping inferred from names, not verified).
5. Wait for `QueryResultPassAuthenticate {myIsSuccess: true}`.

**Risks:**

- Platypus would handle **session tokens** (remember-me ticket, session ticket, session id) and talk to Ubisoft **as the
  client**, with the client's app id. It never handles passwords. **First login and 2FA stay on Ubisoft's own page** (run the
  stock shell once, visibly).
- If Ubisoft changes the endpoint, headers or ticket rotation, a botched refresh can log the user out (spent ticket not saved).
- Account-flagging risk from a non-browser client calling ubiservices is unknown.
- The values must never reach logs, crash reports or the Platypus database.

**Open questions:** the `GenomeId` value and whether `Ubi-AppId` equals the bootstrap `applicationId`; the exact sessions
response fields and their mapping onto `QueryPassAuthenticate`; what `QueryGetPlatformAuthToken` and
`RememberDeviceAccounts` are needed for; how session expiry is renewed (`/v3/profiles/sessions` with `ubi_v1 t=`?); whether
native ever calls back into the shell for re-auth.

## 8. Open items

- **Saved session lost through prefix copies (2026-12-13).** A byte-identical copy of the real Platypus prefix
  (`ConnectSecureStorage.dat` last written 2026-11-28) had its remember-me ticket rejected. The likely cause is the earlier
  research copy logging in ~10 times, which rotated the ticket away from the one the real prefix holds. **Rule: never clone
  a logged-in client prefix**; the first copy to log in spends the other copies' tickets. A fresh password login in each
  prefix probably gives independent sessions (unverified).
- **C3/C4 done** (2026-12-13, client 13423, in a test copy the user logged into by hand). Install and uninstall were
  re-tested under D3D off. See §4 and §5.
- **Client self-update:** the patch is downloaded in the background after login (`MessageClientPatchDownloaded`) and staged as
  full files in `C:\ProgramData\Ubisoft\Ubisoft Game Launcher\patch\<build>\`. That includes a new libcef.dll (13459:
  different bytes, same CEF 135.0.20). Five later starts and a clean `MessageShutdown` did not apply it; the copy stayed on
  13423 with the realigned libcef in place. When it is applied, and whether `-uplay_silent` delays it, is still open.
  Keep checking the libcef hash at every start.
- **Unclean game exit:** after a kill, this game asks "Use safe mode settings?" on its next start. Platypus should not stop a
  running game with `wineserver -k` unless it has to.
- **umu/Proton vs the D3D-off override:** see section 5. Verify before shipping stage 1 through umu.
- **Session renewal after the swap:** once the shell is gone, no JS renews the session. Behaviour at expiry is untested.
  Fallback: navigate back to the stock shell briefly before an action, or keep each client run short.
- **Re-realign on every client update:** the client self-updates (13423 → 13459 on first start) and can replace `libcef.dll`.
  Platypus must check the libcef hash at each start and re-run the realign (keep the stock file as a backup). The D3D override
  is per-exe name and survives updates.
- **Message names are internal** to client 13459 and can change with any update. Detect a missing reply (timeout per
  `myDispatchId`) and fail cleanly.
- Not tested: `-upc_no_patching`, `-upc_no_restart`, `-uplay_offline`; umu/Proton instead of plain GE-Proton wine.

## 9. Appendix: tool sources

The prototype ran from `/tmp/ubi-bypass-opus/` against the copy prefix `~/.cache/platypus-ubi-spike/prefix`. Paths below
are the prototype's; Platypus will replace them.

### realign.py

```python
# realign.py <in.dll> <out.dll> [--keep-dynbase] : rewrite a PE so FileAlignment == SectionAlignment (0x1000) and every
# section's raw data sits at file offset == RVA (file layout == memory layout); strip the Authenticode table; clear DYNAMIC_BASE.
import struct, sys
src, dst = sys.argv[1], sys.argv[2]; keep_dyn = '--keep-dynbase' in sys.argv
d = bytearray(open(src, 'rb').read())
pe = struct.unpack_from('<I', d, 0x3c)[0]; ns = struct.unpack_from('<H', d, pe + 6)[0]; osz = struct.unpack_from('<H', d, pe + 20)[0]
oh = pe + 24; sa, fa = struct.unpack_from('<II', d, oh + 32); assert sa == 0x1000
is64 = struct.unpack_from('<H', d, oh)[0] == 0x20b; dd = oh + (112 if is64 else 96); st = oh + osz
secs = []
for i in range(ns):
    o = st + 40 * i; vs, va, rs, rp = struct.unpack_from('<IIII', d, o + 8); secs.append((o, va, vs, rs, rp))
first_va = min(s[1] for s in secs); assert first_va >= 0x1000
end = max(s[1] + ((s[3] + 0xfff) & ~0xfff) for s in secs)
out = bytearray(end)
out[:first_va] = (d[:first_va] if len(d) >= first_va else d) [:first_va].ljust(first_va, b'\0')
for (o, va, vs, rs, rp) in secs:
    out[va:va + rs] = d[rp:rp + rs]
    nrs = (rs + 0xfff) & ~0xfff
    struct.pack_into('<II', out, o + 16, nrs, va)        # SizeOfRawData, PointerToRawData
struct.pack_into('<I', out, oh + 36, 0x1000)             # FileAlignment
struct.pack_into('<I', out, oh + 60, first_va)           # SizeOfHeaders
struct.pack_into('<I', out, oh + 64, 0)                  # CheckSum
struct.pack_into('<II', out, dd + 8 * 4, 0, 0)           # Security directory (cert lived past the last section)
if not keep_dyn:
    dc = struct.unpack_from('<H', out, oh + 70)[0]; struct.pack_into('<H', out, oh + 70, dc & ~0x40)
dva, dsz = struct.unpack_from('<II', out, dd + 8 * 6)    # debug directory: fix PointerToRawData = AddressOfRawData
for k in range(dsz // 28):
    e = dva + 28 * k; arva = struct.unpack_from('<I', out, e + 20)[0]; struct.pack_into('<I', out, e + 24, arva)
open(dst, 'wb').write(out)
print('written', dst, len(out), 'dynbase kept' if keep_dyn else 'dynbase cleared')
```

### apply-light.sh

```bash
#!/bin/bash
# Apply the light setup to the COPY prefix (client must be stopped): realigned libcef.dll (file-backed, shared pages under Wine)
# and D3D disabled for UplayWebCore.exe only (GPU process falls back to a ~37 MB software path). Optional: PROXY=1 installs the
# logging/args proxy (libcef.dll = proxy, libcef_orig.dll = realigned) so CEFPROXY_ARGS=1 lets Chromium switches through.
set -e
UCDIR="$HOME/.cache/platypus-ubi-spike/prefix/drive_c/Program Files (x86)/Ubisoft/Ubisoft Game Launcher"
[ -f "$UCDIR/libcef.realigned.dll" ] || python3 -I /tmp/ubi-bypass-opus/scripts/realign.py "$UCDIR/libcef.dll" "$UCDIR/libcef.realigned.dll"
[ -f "$UCDIR/libcef.dll.orig-bypass" ] || cp -p "$UCDIR/libcef.dll" "$UCDIR/libcef.dll.orig-bypass"
if [ "$PROXY" = 1 ]; then cp "$UCDIR/libcef.realigned.dll" "$UCDIR/libcef_orig.dll"; cp /tmp/ubi-bypass-opus/shim/libcef.dll "$UCDIR/libcef.dll"
else cp "$UCDIR/libcef.realigned.dll" "$UCDIR/libcef.dll"; fi
/tmp/ubi-bypass-opus/tools/nsx.sh bash -c 'K="HKCU\\Software\\Wine\\AppDefaults\\UplayWebCore.exe\\DllOverrides"; for d in d3d11 d3d9 d3d10core d3d12; do "$WINE" reg add "$K" /v $d /t REG_SZ /d "" /f >/dev/null; done; "$WINE" reg add "$K" /v dxgi /t REG_SZ /d builtin /f >/dev/null; "$WINESERVER" -w'
echo applied
```

### revert-light.sh

```bash
#!/bin/bash
# Restore the copy prefix's stock libcef.dll and remove the UplayWebCore.exe D3D override (client must be stopped).
set -e
UCDIR="$HOME/.cache/platypus-ubi-spike/prefix/drive_c/Program Files (x86)/Ubisoft/Ubisoft Game Launcher"
[ -f "$UCDIR/libcef.dll.orig-bypass" ] && cp -p "$UCDIR/libcef.dll.orig-bypass" "$UCDIR/libcef.dll"
rm -f "$UCDIR/libcef_orig.dll"
/tmp/ubi-bypass-opus/tools/nsx.sh bash -c '"$WINE" reg delete "HKCU\\Software\\Wine\\AppDefaults\\UplayWebCore.exe" /f >/dev/null 2>&1 || true; "$WINESERVER" -w'
echo reverted
```

### Namespace launcher: ns-start.sh, nsx.sh, run-upc.sh, stop-upc.sh

`nsx.sh` originally hard-coded the local login name in `USER=`; it is `$USER` here.

```bash
#!/bin/bash
# ns-start.sh: private user+net namespace with the current uid mapped to itself; pasta gives it outbound network, only DNS
# reaches host loopback.
cd /tmp/ubi-bypass-opus
nohup unshare --user --map-current-user --net -- sleep infinity > logs/holder.log 2>&1 &
H=$!; echo $H > holder.pid; sleep 0.5
nohup pasta -f --config-net -t none -u none -T 53 -U 53 $H > logs/pasta.log 2>&1 &
echo $! > pasta.pid; sleep 1; echo "holder $H pasta $(cat pasta.pid)"
```

```bash
#!/bin/bash
# nsx.sh: run a command inside the private namespace (same uid as host), with the spike wine env.
H=$(cat /tmp/ubi-bypass-opus/holder.pid)
exec nsenter -t "$H" -U -n --preserve-credentials -- env USER=$USER HOME=$HOME bash -c 'source /tmp/ubi-spike/env.sh; export WINEDEBUG=${WD:--all}; "$@"' nsx "$@"
```

```bash
#!/bin/bash
# run-upc.sh LABEL [upc args...] : start upc.exe inside the private ns (nice 19), plus the CDP recorder if dev tools are on.
LABEL=$1; shift
cd /tmp/ubi-bypass-opus
UCL="$HOME/.cache/platypus-ubi-spike/prefix/drive_c/Program Files (x86)/Ubisoft/Ubisoft Game Launcher/logs"
nohup tools/nsx.sh bash -c 'cd "$UCDIR"; exec nice -n 19 "$WINE" upc.exe "$@"' x "$@" > logs/$LABEL.wine.log 2>&1 &
echo $! > upc-launch.pid
if [[ " $* " == *" -upc_enable_dev_ui_tools "* ]]; then
  nohup env SWAP=$SWAP AUTOSWAP=$AUTOSWAP tools/nsx.sh node /tmp/ubi-bypass-opus/tools/cdp-rec.mjs /tmp/ubi-bypass-opus/logs/$LABEL.cdp.jsonl > logs/$LABEL.rec.log 2>&1 &
  echo $! > rec.pid
fi
echo "started $LABEL launcher pid $(cat upc-launch.pid)"
```

```bash
#!/bin/bash
# stop-upc.sh: stop everything wine in the ns: wineserver -k inside the ns, then kill recorder.
cd /tmp/ubi-bypass-opus
tools/nsx.sh bash -c '"$WINESERVER" -k; sleep 2; "$WINESERVER" -w' ;
[ -f rec.pid ] && kill $(cat rec.pid) 2>/dev/null
sleep 1; python3 -I tools/procs.py | tail -1
```

The spike environment (`env.sh`, sourced by `nsx.sh`):

```bash
# Source me. Isolated env for the spike client: invisible display, no sound, no GPU, copy prefix.
export G=$HOME/.local/share/Steam/compatibilitytools.d/GE-Proton11-3/files
export WINE=$G/bin/wine WINESERVER=$G/bin/wineserver
export WINEPREFIX=$HOME/.cache/platypus-ubi-spike/prefix
export DISPLAY=:97
unset WAYLAND_DISPLAY XDG_SESSION_TYPE
export PULSE_SERVER=unix:/nonexistent ALSA_CONFIG_PATH=/nonexistent SDL_AUDIODRIVER=dummy
export VK_ICD_FILENAMES=/nonexistent.json VK_DRIVER_FILES=/nonexistent.json
export __GLX_VENDOR_LIBRARY_NAME=mesa __EGL_VENDOR_LIBRARY_FILENAMES=/usr/share/glvnd/egl_vendor.d/50_mesa.json
export CUDA_VISIBLE_DEVICES=
export WINEDEBUG=-all WINEFSYNC=1 WINEESYNC=1
export WINEDLLOVERRIDES="winemenubuilder.exe=d"
export UC="C:\\Program Files (x86)\\Ubisoft\\Ubisoft Game Launcher"
export UCDIR="$WINEPREFIX/drive_c/Program Files (x86)/Ubisoft/Ubisoft Game Launcher"
```

Xvfb was started separately (`Xvfb :97 -screen 0 800x600x24 -nolisten tcp`).

### Bridge page: min.html

Served at `https://connect.cdn.ubisoft.com/overlay/platypus/min.html`. `min-init.html` is the same page without the `#init=1`
condition (it always sends the three startup messages); it is used when the page replaces the shell from the first request.
After a login swap, use `min.html` without `#init=1`.

```html
<!doctype html>
<html><head><meta charset="utf-8"><title>platypus-bridge</title></head>
<body>
<script>
// Minimal ConnectView replacement: no framework, no rendering work. It only relays bridge traffic.
// Native -> page arrives via window.umpMessage / window.uplayMessage (CefFrame::ExecuteJavaScript).
// Page -> native goes through window.umpUiMessage(name, json, contextId) (V8 native function injected by upc.exe).
(function () {
  var inbox = []; var seq = 0;
  function recv(name, payload, ctx) {
    var e = { n: ++seq, t: Date.now(), name: String(name), payload: payload, ctx: ctx };
    inbox.push(e); if (inbox.length > 2000) inbox.shift();
    try { if (window.__ubiLog) window.__ubiLog(JSON.stringify({ dir: 'native>ui', fn: 'min', at: 'min', args: [name, payload, ctx] })); } catch (x) {}
    try { if (window.__platypus) window.__platypus(JSON.stringify(e)); } catch (x) {}
  }
  window.umpMessage = recv; window.uplayMessage = recv;
  var dispatch = 1000;
  window.pbSend = function (name, obj, ctx) {
    var p = obj || {};
    if (name.indexOf('Query') === 0) { p.myQueryName = p.myQueryName || name; if (p.myDispatchId == null) p.myDispatchId = ++dispatch; }
    else { p.myMessageName = p.myMessageName || name; }
    var c = ctx == null ? (name.indexOf('Query') === 0 ? 1 : -1) : ctx;
    try { if (window.__ubiLog) window.__ubiLog(JSON.stringify({ dir: 'ui>native', fn: 'min', at: 'min', args: [name, p, c] })); } catch (x) {}
    window.umpUiMessage(name, JSON.stringify(p), c);
    return p.myDispatchId || null;
  };
  window.pbInbox = function (since) { return inbox.filter(function (e) { return e.n > (since || 0); }); };
  window.pbFind = function (name, since) { return inbox.filter(function (e) { return e.name === name && e.n > (since || 0); }); };
  window.pbReady = typeof window.umpUiMessage === 'function';
  if (/[#&]init=1/.test(location.hash) && window.pbReady) {
    pbSend('MessageAppInfo', { myVersion: '12.7.1' });
    pbSend('MessageAppReady', {});
    pbSend('MessageConnectViewUIInitialized', {});
  }
})();
</script>
</body></html>
```

### cdp-swap.mjs (one-shot swap)

```js
// cdp-swap.mjs <targetUrlSubstring> <htmlFile> <url> [port] : navigate a page target to <url>, serving <htmlFile> for it via Fetch interception.
import fs from 'node:fs';
const [sub, file, url, port = '9222'] = process.argv.slice(2);
const body = fs.readFileSync(file).toString('base64');
const list = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
const t = list.find((x) => x.type === 'page' && x.url.includes(sub));
if (!t) { console.log('no target', sub); process.exit(1); }
const ws = new WebSocket(t.webSocketDebuggerUrl);
let id = 0; const pend = new Map();
const send = (method, params = {}) => new Promise((r) => { const i = ++id; pend.set(i, r); ws.send(JSON.stringify({ id: i, method, params })); });
ws.onmessage = async (m) => {
  const d = JSON.parse(m.data);
  if (d.id) { pend.get(d.id)?.(d); return; }
  if (d.method === 'Fetch.requestPaused') {
    const u = d.params.request.url;
    if (u.split('#')[0] === url.split('#')[0]) {
      const r = await send('Fetch.fulfillRequest', { requestId: d.params.requestId, responseCode: 200, responseHeaders: [{ name: 'Content-Type', value: 'text/html; charset=utf-8' }, { name: 'Cache-Control', value: 'no-store' }], body });
      console.log('fulfilled', u, r.error?.message ?? 'ok');
    } else {
      await send('Fetch.failRequest', { requestId: d.params.requestId, errorReason: 'BlockedByClient' });
      console.log('blocked', u);
    }
  }
  if (d.method === 'Page.loadEventFired') {
    const r = await send('Runtime.evaluate', { expression: 'JSON.stringify({href:location.href, ready:window.pbReady, ump:typeof umpUiMessage, uplay:typeof uplayUiMessage})', returnByValue: true });
    console.log('loaded', r.result?.result?.value);
    await send('Fetch.disable'); process.exit(0);
  }
};
ws.onopen = async () => {
  const base = url.split('#')[0].replace(/[^/]*$/, '');
  console.log('fetch', (await send('Fetch.enable', { patterns: [{ urlPattern: base + '*', requestStage: 'Request' }] })).error?.message ?? 'ok');
  await send('Page.enable');
  const r = await send('Page.navigate', { url });
  console.log('navigate', JSON.stringify(r.result ?? r.error));
};
setTimeout(() => { console.log('timeout'); process.exit(2); }, 30000);
```

### pb.mjs (evaluate on the bridge page)

```js
// pb.mjs <expression> [urlSub] [port] : evaluate on the minimal bridge page, print JSON value.
const [expr, sub = 'overlay/platypus', port = '9222'] = process.argv.slice(2);
const list = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
const t = list.find((x) => x.type === 'page' && x.url.includes(sub));
if (!t) { console.log('no target'); process.exit(1); }
const ws = new WebSocket(t.webSocketDebuggerUrl);
ws.onopen = () => ws.send(JSON.stringify({ id: 1, method: 'Runtime.evaluate', params: { expression: `JSON.stringify((()=>{ return (${expr}); })())`, returnByValue: true } }));
ws.onmessage = (m) => { const d = JSON.parse(m.data); if (d.id === 1) { const r = d.result?.result; console.log(r?.value ?? JSON.stringify(d.result?.exceptionDetails ?? d.error).slice(0, 800)); process.exit(0); } };
setTimeout(() => { console.log('timeout'); process.exit(2); }, 15000);
```

Example: `node pb.mjs "pbSend('QueryDownloadProgress', {myGameId: 111})"`, then `node pb.mjs "pbFind('QueryResultDownloadProgress')"`.

### cdp-rec.mjs (recorder and auto-swap driver)

Waits for DevTools, auto-attaches to every target (pausing new ones), injects `hook.js` before page scripts, logs bridge
traffic, navigations, request URLs and console output as JSON lines. With `AUTOSWAP=<html>` it navigates ConnectView to the
bridge page 1.5 s after `QueryResultPassAuthenticate {myIsSuccess: true}` (the stage-1 swap). With `SWAP=<html>` it replaces
the shell from the first request (the no-login test). Its logs contain tickets and must never be kept.

```js
// cdp-rec.mjs <outfile.jsonl> [port] : waits for CEF DevTools, auto-attaches to every target
// (pausing new ones), injects bridge hooks before page scripts run, logs bridge traffic,
// navigations, network request URLs, console messages and target lifecycle as JSON lines.
import fs from 'node:fs';
const [outfile, port = '9222'] = process.argv.slice(2);
const out = fs.createWriteStream(outfile, { flags: 'a' });
const T0 = Date.now();
const w = (o) => out.write(JSON.stringify({ t: ((Date.now() - T0) / 1000).toFixed(3), ...o }) + '\n');

const HOOK = fs.readFileSync(new URL('./hook.js', import.meta.url), 'utf8');

async function waitVersion() {
  for (let i = 0; i < 6000; i++) {
    try { const r = await fetch(`http://127.0.0.1:${port}/json/version`); if (r.ok) return r.json(); } catch {}
    await new Promise((r) => setTimeout(r, 50));
  }
  throw new Error('no devtools');
}
const ver = await waitVersion();
w({ kind: 'version', ver });
const ws = new WebSocket(ver.webSocketDebuggerUrl);
let id = 0; const pend = new Map(); const sessUrl = new Map();
const send = (method, params = {}, sessionId) => new Promise((res) => {
  const i = ++id; pend.set(i, res); ws.send(JSON.stringify({ id: i, method, params, ...(sessionId ? { sessionId } : {}) }));
});
async function setup(sessionId, info) {
  sessUrl.set(sessionId, info.url);
  const isPage = info.type === 'page' || info.type === 'iframe';
  // Commands are processed in order per session: queue them all, resume last, never block on replies.
  send('Runtime.addBinding', { name: '__ubiLog' }, sessionId);
  send('Page.enable', {}, sessionId);
  send('Page.addScriptToEvaluateOnNewDocument', { source: HOOK, runImmediately: true }, sessionId).then((r) => w({ kind: 'addscript', sid: sessionId, ok: !r.error, e: r.error?.message }));
  send('Runtime.enable', {}, sessionId);
  if (process.env.NONET !== '1') send('Network.enable', {}, sessionId);
  if (process.env.SWAP) send('Network.setBypassServiceWorker', { bypass: true }, sessionId).then((r) => w({ kind: 'bypass-sw', sid: sessionId, ok: !r.error, e: r.error?.message }));
  send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true }, sessionId);
  send('Runtime.runIfWaitingForDebugger', {}, sessionId).then((r) => w({ kind: 'resumed', sid: sessionId, ok: !r.error, e: r.error?.message }));
  if (isPage) send('Runtime.evaluate', { expression: HOOK }, sessionId);
  if (isPage) send('Debugger.enable', {}, sessionId);
}
// Logpoint on the remote bundle's window.umpUiMessage call (native function is non-writable, so it cannot be wrapped).
async function onScript(sessionId, s) {
  if (!/^https:\/\/connect\.cdn\.ubisoft\.com\/.*\.js/.test(s.url) || s.length < 1000) return;
  const r = await send('Debugger.getScriptSource', { scriptId: s.scriptId }, sessionId);
  const src = r.result?.scriptSource ?? '';
  const re = /(\w+)!==void 0\?window\.umpUiMessage\((\w+),(\w+),\1\)/g; let m;
  while ((m = re.exec(src))) {
    const before = src.slice(0, m.index); const line = (before.match(/\n/g) || []).length; const col = m.index - (before.lastIndexOf('\n') + 1);
    const cond = `(window.__ubiLog&&window.__ubiLog(JSON.stringify({dir:'ui>native',fn:'umpUiMessage',at:location.pathname,args:[${m[2]},${m[3]},${m[1]}]})),false)`;
    const b = await send('Debugger.setBreakpoint', { location: { scriptId: s.scriptId, lineNumber: line, columnNumber: col }, condition: cond }, sessionId);
    w({ kind: 'logpoint', sid: sessionId, url: s.url, line, col, ok: !b.error, actual: b.result?.actualLocation, e: b.error?.message });
  }
}
ws.onmessage = async (m) => {
  const d = JSON.parse(m.data);
  if (d.id && pend.has(d.id)) { pend.get(d.id)(d); pend.delete(d.id); return; }
  const { method, params, sessionId } = d;
  switch (method) {
    case 'Target.attachedToTarget':
      w({ kind: 'attached', sid: params.sessionId, type: params.targetInfo.type, url: params.targetInfo.url, waiting: params.waitingForDebugger });
      setup(params.sessionId, params.targetInfo).catch((e) => w({ kind: 'err', e: String(e) }));
      break;
    case 'Target.targetCreated': case 'Target.targetDestroyed': case 'Target.targetInfoChanged':
      w({ kind: method.split('.')[1], type: params.targetInfo?.type, url: params.targetInfo?.url, id: params.targetInfo?.targetId ?? params.targetId });
      break;
    case 'Runtime.bindingCalled':
      try {
        const b = JSON.parse(params.payload); w({ kind: 'bridge', sid: sessionId, ...b });
        if (AUTOSWAP && b.dir && b.dir.startsWith('native>ui') && Array.isArray(b.args) && b.args[0] === 'QueryResultPassAuthenticate' && b.args[1]?.myIsSuccess) setTimeout(() => autoSwap(sessionId), 1500);
      } catch { w({ kind: 'bridge-raw', p: params.payload.slice(0, 4000) }); }
      break;
    case 'Fetch.requestPaused':
      onFetch(params).catch((e) => w({ kind: 'err', e: String(e) }));
      break;
    case 'Debugger.scriptParsed':
      onScript(sessionId, params).catch((e) => w({ kind: 'err', e: String(e) }));
      break;
    case 'Debugger.paused':
      send('Debugger.resume', {}, sessionId);
      break;
    case 'Page.frameNavigated':
      w({ kind: 'nav', sid: sessionId, url: params.frame.url, parent: params.frame.parentId ?? null });
      break;
    case 'Network.requestWillBeSent':
      w({ kind: 'net', sid: sessionId, m: params.request.method, type: params.type, url: params.request.url.slice(0, 300) });
      break;
    case 'Runtime.consoleAPICalled':
      w({ kind: 'console', sid: sessionId, level: params.type, text: params.args.map((a) => a.value ?? a.description ?? a.type).join(' ').slice(0, 500) });
      break;
    case 'Runtime.exceptionThrown':
      w({ kind: 'exception', sid: sessionId, text: (params.exceptionDetails.exception?.description ?? params.exceptionDetails.text).slice(0, 500) });
      break;
  }
};
const SWAP = process.env.SWAP ? fs.readFileSync(process.env.SWAP).toString('base64') : null;
const AUTOSWAP = process.env.AUTOSWAP ? fs.readFileSync(process.env.AUTOSWAP).toString('base64') : null;
const PLATYPUS_URL = 'https://connect.cdn.ubisoft.com/overlay/platypus/min.html';
let swapped = false;
const html = (body) => ({ responseCode: 200, responseHeaders: [{ name: 'Content-Type', value: 'text/html; charset=utf-8' }, { name: 'Cache-Control', value: 'no-store' }], body });
async function onFetch(params) {
  const u = params.request.url;
  if (AUTOSWAP && u.startsWith('https://connect.cdn.ubisoft.com/overlay/platypus/')) {
    const r = await send('Fetch.fulfillRequest', { requestId: params.requestId, ...html(AUTOSWAP) });
    w({ kind: 'autoswap-served', url: u, ok: !r.error, e: r.error?.message });
  } else if (SWAP && params.resourceType === 'Document' && u.startsWith('https://connect.cdn.ubisoft.com/overlay/default/')) {
    const r = await send('Fetch.fulfillRequest', { requestId: params.requestId, ...html(SWAP) });
    w({ kind: 'swap', url: u.split('?')[0], ok: !r.error, e: r.error?.message });
  } else if (SWAP) {
    await send('Fetch.failRequest', { requestId: params.requestId, errorReason: 'BlockedByClient' });
    w({ kind: 'blocked', type: params.resourceType, url: u.split('?')[0].slice(0, 200) });
  } else {
    await send('Fetch.continueRequest', { requestId: params.requestId });
  }
}
async function autoSwap(sessionId) {
  if (swapped) return; swapped = true;
  const r = await send('Page.navigate', { url: PLATYPUS_URL }, sessionId);
  w({ kind: 'autoswap-navigate', sid: sessionId, r: r.result ?? r.error });
}
ws.onopen = async () => {
  w({ kind: 'open' });
  if (AUTOSWAP && !SWAP) {
    const f = await send('Fetch.enable', { patterns: [{ urlPattern: 'https://connect.cdn.ubisoft.com/overlay/platypus/*', requestStage: 'Request' }] });
    w({ kind: 'autoswap-setup', fetch: f.error?.message ?? 'ok' });
  }
  if (SWAP) {
    const c = await send('Storage.clearDataForOrigin', { origin: 'https://connect.cdn.ubisoft.com', storageTypes: 'service_workers,cache_storage' });
    const f = await send('Fetch.enable', { patterns: [{ urlPattern: 'https://connect.cdn.ubisoft.com/*', requestStage: 'Request' }] });
    w({ kind: 'swap-setup', clear: c.error?.message ?? 'ok', fetch: f.error?.message ?? 'ok' });
  }
  await send('Target.setDiscoverTargets', { discover: true });
  await send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true });
  const { result } = await send('Target.getTargets');
  for (const t of result.targetInfos) if (!t.attached && ['page', 'iframe', 'service_worker', 'worker', 'shared_worker'].includes(t.type)) {
    send('Target.attachToTarget', { targetId: t.targetId, flatten: true });
  }
};
ws.onclose = () => { w({ kind: 'closed' }); setTimeout(() => process.exit(0), 200); };
ws.onerror = (e) => w({ kind: 'wserr', e: String(e.message) });
```

### hook.js (bridge logger injected by the recorder)

```js
(function () {
  if (window.__ubiHooked) return; window.__ubiHooked = true;
  const log = (o) => { try { window.__ubiLog(JSON.stringify(o)); } catch (e) {} };
  const ser = (a) => Array.from(a).map((x) => { try { return typeof x === 'string' ? x : JSON.parse(JSON.stringify(x)); } catch (e) { return String(x); } });
  const where = location.href.replace(/^uplay:\/\/localhost\//, '').slice(0, 90);
  const wrapFn = (label, dir, f) => {
    if (typeof f !== 'function' || f.__ubiW) return f;
    const g = function () { log({ dir, fn: label, at: where, args: ser(arguments) }); return f.apply(this, arguments); };
    g.__ubiW = true; return g;
  };
  const patchMethods = (obj, label, specs) => {
    if (!obj || obj.__ubiP) return; try { obj.__ubiP = true; } catch (e) {}
    for (const [m, dir] of specs) { try { if (typeof obj[m] === 'function') obj[m] = wrapFn(label + '.' + m, dir, obj[m]); } catch (e) { log({ note: 'patch-fail', m, e: String(e) }); } }
  };
  // Legacy local views: window.LegacyUPC = class ... (assignment -> setter fires)
  let legacy = window.LegacyUPC;
  try {
    Object.defineProperty(window, 'LegacyUPC', { configurable: true, get() { return legacy; }, set(v) {
      legacy = v; patchMethods(v && v.prototype, 'Legacy', [['SendMessage', 'ui>native'], ['DispatchIncomingMessage', 'native>ui'], ['OnInitialized', 'native>ui:init']]);
    } });
  } catch (e) { log({ note: 'legacy-defprop-fail', e: String(e) }); }
  // v2 / remote apps: constructor does window.upc = this before binding umpMessage
  let upcInst = window.upc;
  try {
    Object.defineProperty(window, 'upc', { configurable: true, get() { return upcInst; }, set(v) {
      upcInst = v;
      if (v && v.constructor && v.constructor.name !== 'LegacyUPC') patchMethods(v, 'Upc', [['privSendMessage', 'ui>native'], ['onIncomingMessage', 'native>ui'], ['OnInitialized', 'native>ui:init']]);
    } });
  } catch (e) { log({ note: 'upc-defprop-fail', e: String(e) }); }
  // Raw native->ui entry points (in case a page does not use the libraries above)
  for (const n of ['umpMessage', 'uplayMessage']) {
    let cur = window[n];
    try {
      Object.defineProperty(window, n, { configurable: true, enumerable: true, get() { return cur; }, set(v) { cur = wrapFn(n, 'native>ui:raw', v); } });
    } catch (e) {}
  }
  const t = setInterval(() => {
    for (const n of ['umpMessage', 'uplayMessage']) {
      try { const d = Object.getOwnPropertyDescriptor(window, n); if (d && 'value' in d && d.writable && typeof d.value === 'function' && !d.value.__ubiW) window[n] = wrapFn(n, 'native>ui:raw', d.value); } catch (e) {}
    }
  }, 250);
  setTimeout(() => clearInterval(t), 120000);
  const d = Object.getOwnPropertyDescriptor(window, 'uplayUiMessage');
  log({ note: 'hooked', at: where, uplayUiMessage: d ? { w: d.writable, c: d.configurable, type: typeof d.value } : null });
})();
```

### Front/proxy library: cefproxy.c

A logging forwarder plus the `cef_initialize` wrapper that clears `command_line_args_disabled`. Install it as `libcef.dll`
with the realigned real library renamed `libcef_orig.dll`. It writes `C:\users\steamuser\cefproxy.log` (export names, the
settings line and upc.exe's command line, no secrets).

```c
// Logging forwarder for libcef.dll: every export jumps to the same function in libcef_orig.dll; the first call
// of each export per process is appended to C:\users\steamuser\cefproxy.log ("pid exe name").
#include <windows.h>
#include "names.h"
static HMODULE g_orig; static void *g_tab[N_EXPORTS]; static volatile LONG g_seen[N_EXPORTS];
static HANDLE g_log = INVALID_HANDLE_VALUE; static char g_exe[64];
static void logline(const char *s) {
  if (g_log == INVALID_HANDLE_VALUE) return;
  char buf[256]; DWORD n = wsprintfA(buf, "%lu %s %s\r\n", GetCurrentProcessId(), g_exe, s), w; WriteFile(g_log, buf, n, &w, NULL);
}
void * __cdecl proxy_resolve(int i) {
  if (!g_orig) {
    char p[MAX_PATH]; HMODULE self; GetModuleHandleExA(GET_MODULE_HANDLE_EX_FLAG_FROM_ADDRESS | GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, (LPCSTR)&proxy_resolve, &self);
    DWORD l = GetModuleFileNameA(self, p, MAX_PATH); while (l && p[l - 1] != '\\') l--; lstrcpyA(p + l, "libcef_orig.dll");
    g_orig = LoadLibraryA(p); if (!g_orig) { logline("LOAD-FAILED libcef_orig.dll"); ExitProcess(3); }
  }
  if (!g_tab[i]) g_tab[i] = (void *)GetProcAddress(g_orig, k_names[i]);
  if (!InterlockedExchange(&g_seen[i], 1)) logline(k_names[i]);
  return g_tab[i];
}
BOOL WINAPI DllMain(HINSTANCE h, DWORD r, LPVOID v) {
  if (r == DLL_PROCESS_ATTACH) {
    char m[MAX_PATH]; DWORD l = GetModuleFileNameA(NULL, m, MAX_PATH); const char *b = m + l; while (b > m && b[-1] != '\\') b--; lstrcpynA(g_exe, b, sizeof g_exe);
    g_log = CreateFileA("C:\\users\\steamuser\\cefproxy.log", FILE_APPEND_DATA, FILE_SHARE_READ | FILE_SHARE_WRITE, NULL, OPEN_ALWAYS, 0, NULL);
    logline("ATTACH");
  }
  return TRUE;
}

// cef_initialize wrapper: validate the 32-bit cef_settings_t layout, log it, and clear command_line_args_disabled when
// CEFPROXY_ARGS=1 is set in the environment, so Chromium switches on upc.exe's own command line reach the browser process.
typedef struct { unsigned short *str; size_t length; void *dtor; } cef_string16;
typedef int (__cdecl *init_fn)(const void *, void *, void *, void *);
static int idx_of(const char *n) { for (int i = 0; i < N_EXPORTS; i++) if (!lstrcmpA(k_names[i], n)) return i; return -1; }
__declspec(dllexport) int __cdecl cef_initialize(const void *args, void *settings, void *app, void *sandbox) {
  init_fn real = (init_fn)proxy_resolve(idx_of("cef_initialize"));
  unsigned char *s = (unsigned char *)settings; char line[200];
  size_t size = *(size_t *)s; cef_string16 *sub = (cef_string16 *)(s + 8);
  int *args_disabled = (int *)(s + 56), *no_sandbox = (int *)(s + 4), *mtml = (int *)(s + 44), *ext = (int *)(s + 48), *osr = (int *)(s + 52);
  char subp[64] = "?"; int ok = 0;
  if (sub->str && sub->length > 16 && sub->length < 400) {
    int j = 0; for (size_t k = sub->length - 16; k < sub->length && j < 63; k++) subp[j++] = (char)sub->str[k]; subp[j] = 0;
    ok = !lstrcmpiA(subp, "UplayWebCore.exe");
  }
  wsprintfA(line, "SETTINGS size=%u no_sandbox=%d mtml=%d extpump=%d osr=%d args_disabled=%d subprocess_tail=%s layout_ok=%d", (unsigned)size, *no_sandbox, *mtml, *ext, *osr, *args_disabled, subp, ok);
  logline(line);
  char env[8]; if (ok && GetEnvironmentVariableA("CEFPROXY_ARGS", env, sizeof env) && env[0] == '1') { *args_disabled = 0; logline("SETTINGS command_line_args_disabled -> 0"); }
  { WCHAR *cl = GetCommandLineW(); char a[300]; int j = 0; for (; cl[j] && j < 299; j++) a[j] = (char)cl[j]; a[j] = 0; wsprintfA(line, "CMDLINE %.180s", a); logline(line); }
  int r = real(args, settings, app, sandbox);
  wsprintfA(line, "cef_initialize -> %d", r); logline(line);
  return r;
}
```

**Generated files** (`names.h`, `stubs.S`, `libcef.def`; ~1,950 lines, not reproduced). Generate them from the stock
library with `pefile`:

- Take every named export except the two C++-mangled `simdutf` ones (names starting with `?`): 243 names.
- `names.h`: `static const char *k_names[] = {…}; #define N_EXPORTS 243`.
- `stubs.S`: one stub per name, `.globl _<name>` / `_<name>: pushl $<index>; call _proxy_resolve; addl $4, %esp; jmp *%eax`.
  **Delete the `cef_initialize` stub** (it is implemented in C).
- `libcef.def`: `LIBRARY libcef.dll`, `EXPORTS`, then `<name> @<original ordinal>` for each.

Build:

```
i686-w64-mingw32-gcc -O2 -shared -o libcef.dll proxy.c stubs.S libcef.def -nostartfiles \
  -Wl,--entry,_DllMain@12 -Wl,--enable-stdcall-fixup -lkernel32 -luser32
```

The jump-stub design preserves the caller's stack and arguments, so it works for every export without knowing its signature;
only wrapped exports (here `cef_initialize`) need real prototypes. The same skeleton is the starting point for the
zero-Chromium shim in section 7: replace `proxy_resolve` targets with real implementations one by one.

### Other prototype helpers (not reproduced)

- `procs.py`: lists the processes of the copy prefix (by `WINEPREFIX` in `/proc/<pid>/environ`), classifies CEF
  subprocesses by `--type=` / `--utility-sub-type=`, and measures PSS (from `smaps_rollup`) and CPU % per kind over an
  interval. This produced every footprint row above.
- `smapsby.py`: PSS of one process grouped by mapped file (how the anonymous libcef copies were spotted).
- `cpu.sh`, `res.sh`: CPU per process kind over an interval; machine load snapshots (uptime, free, df, GPU, top processes).
- `cdp-eval.mjs`, `cdp-cmd.mjs`: one-shot CDP `Runtime.evaluate` (with `awaitPromise`) / raw command on a target.
- `unpak.py`, `unpb.py`, `paktree.py`: unpack `ui.pak`/`uicommon.pak`/`uicr.pak` (gzip + a protobuf directory tree:
  1 = name, 2 = subdir, 3 = file {1 = name, 2 = data}) to read the local views.
- `seq.py`: prints the bridge sequence (both directions) from a recorder log.
- `cdp-search.mjs`: `Debugger.searchInContent` across a target's scripts.
- `memstr.py`: read-only string scan of a live process's memory (how the ~130 client switches and pipe names were found in the
  packed upc.exe). Its output contains tickets; never keep it.
- `lspipe.c`: a Windows named-pipe lister (Wine could not list pipes).
