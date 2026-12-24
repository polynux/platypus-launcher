# Testing (issue #40)

Machine: dev machine, `nproc` = 16. All measurements with `-count=1`
(no cache). Timing source: `go test -json ./...` and vitest's JSON reporter.

## Baseline (2026-10-13, before)

### Go: 279 s wall, 39 packages, 920 tests

Per-package wall time (packages run in parallel; `internal/app` dominates):

| Package | Wall |
|---|---|
| internal/app | 277.7 s |
| internal/plugtest | 80.0 s |
| plugins/steam-standalone | 85.9 s (incl. 1 load flake, see below) |
| internal/stores | 15.3 s |
| plugins/epic-legendary | 11.2 s |
| plugins/gog-gogdl | 10.9 s |
| internal/steamcm | 8.8 s |
| internal/session | 6.7 s |
| internal/plugins | 6.4 s |
| internal/depot | 4.2 s |
| internal/cloudsync | 3.1 s |
| plugins/amazon-nile | 1.8 s |
| everything else | < 1 s each |

Top 25 slowest tests:

| Test | Time | Cause |
|---|---|---|
| plugtest TestConformanceSteamStandalone | 41.3 s | full protocol suite vs real plugin processes + Python fake CM/CDN, chunk delays (8 extra files × 150 ms) |
| app TestTheStoreClientRunningMeansNoSync | 17.1 s | two echo fixtures → two cold `go build`s (see below) |
| app TestInstallSizeIsCachedAndUnknownWhenTheStoreCantSay | 17.0 s | same: two echo fixtures |
| steam-standalone TestSteamAuth | 15.7 s | full login flow vs Python fake CM (password + guard + polling) |
| steam-standalone TestSteamQRRefresh | 15.5 s | waited out its 15 s poll deadline under load; passes solo in 1.5 s (flake) |
| steam-standalone TestSteamPauseKeepsStagingAndFolder | 13.8 s | download simulation with real chunk pacing |
| steam-standalone TestSteamPasswordTwoStepTOTP | 10.6 s | 2FA login flow vs fake CM |
| steam-standalone TestSteamQRConcurrentBegin | 10.3 s | QR flows vs fake CM |
| app TestInstallGameWithOptionsToUsesTheChosenFolder … TestCloudModesPerPluginAndPerGame (18 tests) | 8.6–9.3 s each | one cold `go build` of `plugins/echo` per fixture (see below) |
| plugtest TestConformanceEpic / Echo / Amazon / Gog | 6.4–7.6 s each | full suite vs real (Python) plugin processes |
| plugtest TestConformanceScaffold | 5.2 s | scaffold build + install + restart |

Root cause of the ~8.6 s per app fixture: every helper (`cloudApp`,
`familyApp`, `versionsApp`, `installEchoApp`, …) runs
`go build platypus/plugins/echo` per test, after `t.Setenv("HOME",
t.TempDir())`. The overridden HOME gives the go command a cold GOCACHE,
so it recompiles echo and its dependencies (~8.2 s; the same build is
0.4 s warm). `internal/plugins` already builds echo once per run
(`buildEcho` with `sync.Once`); `internal/app` and `internal/stores`
do not. `internal/plugtest` and `plugins/steam-standalone` already
prebuild their Go helper binary in `TestMain` with the real
HOME/GOCACHE for exactly this reason.

Other real waits (1–5 s each): steamcm heartbeat intervals (2 s),
session stop-while-starting (4 s), depot CDN body timeout (2.4 s),
pause/resume download pacing (epic/gog/steam 2–3.5 s).

### Vitest (apps/ui): 29.1 s, 106 files, 642 tests

`Duration 29.07s (environment 38%, tests 27%, import 22%, setup 7%,
transform 6%)`. jsdom is created 106 times (149.8 s cumulative across
workers). Top 15 files by assertion time:

| File | Time |
|---|---|
| components/__tests__/maintenance.test.tsx | 11.1 s |
| components/__tests__/game-settings-modal.test.tsx | 7.4 s |
| components/__tests__/versions-gamepage.test.tsx | 4.0 s |
| components/__tests__/add-game-modal.test.tsx | 4.0 s |
| components/__tests__/versions-dialog.test.tsx | 3.6 s |
| components/__tests__/install-options-dialog.test.tsx | 3.6 s |
| components/__tests__/install-dialog.test.tsx | 2.2 s |
| components/__tests__/cloud-saves.test.tsx | 3.0 s |
| components/__tests__/family-settings.test.tsx | 2.7 s |
| components/__tests__/friends.test.tsx | 2.7 s |
| components/__tests__/library-sort.test.tsx | 2.4 s |
| components/__tests__/ui-home.test.tsx | 2.4 s |
| components/__tests__/online-art.test.tsx | 1.9 s |
| components/__tests__/settings-env-rows.test.tsx | 1.7 s |
| components/__tests__/custom-year.test.tsx | 3.3 s |

Cause: heavy component renders (GamePage, modals) with real timers —
`findBy*`/`waitFor` with real timeouts — plus a fresh jsdom per file.
Vitest itself suggests `pool: 'vmThreads'` (reuses one jsdom per
worker, keeps per-file isolation): 29.1 s → 13.0 s, same 642 tests.

Desktop shell (`bun run test:desktop`, `node --test`): 31 tests, 0.7 s.

### Network

No test in the default suite dials the real internet as far as reading
goes: onlineart/compat/gameinfo/artwork tests use `httptest` servers,
the gog/epic/amazon/steam plugins answer from fixture API files
(`PLATYPUS_*_API_FILE`), and the fake CM/CDN helpers bind localhost.
Nothing enforces this yet — see "Categories" below for the guard.

### Pre-existing failure under load

`plugins/steam-standalone TestSteamQRRefresh` failed in the full run
("auth.status never served the refreshed QR code" after its 15 s
deadline) and passes alone in 1.5 s: a load flake, not a logic failure.

## After (2026-10-13)

Default run, `nproc` = 16, `-count=1`: **Go 28 s wall + vitest ~13 s +
desktop 0.7 s ≈ 42 s serial, 0 failures** (was: Go 279 s wall with 1
load flake + vitest 29 s ≈ 310 s). No test in the default run touches
the network (refused by guards, see below).

### Go: 28 s wall (was 279 s)

| Package | Before | After | How |
|---|---|---|---|
| internal/app | 277.7 s | 25.1 s | echo binary built once per run, not per test (cold GOCACHE was the 8.6 s/fixture); build runs with the real HOME/GOCACHE |
| internal/plugtest | 80.0 s | 4.5–5.9 s | 6 full protocol conformance suites → slow (`RequireSlow`) |
| plugins/steam-standalone | 85.9 s | ~11 s | 8 slowest auth/QR/download-pacing tests → slow |
| internal/stores | 15.3 s | 9.6 s | echo binary built once per run |
| plugins/epic-legendary | 11.2 s | 10.6 s | unchanged (real Python plugin, kept in default) |
| plugins/gog-gogdl | 10.9 s | 10.6 s | unchanged (same) |
| internal/steamcm | 8.8 s | 8.8 s | unchanged (heartbeat intervals are the product's) |
| internal/session | 6.7 s | 6.7 s | unchanged |
| everything else | — | ≤ 6 s | — |

Slow suites, opt-in (`PLATYPUS_TEST_SLOW=1`, measured): plugtest 78 s,
steam-standalone 67 s — both pass.

### Vitest: ~13 s (was 29.1 s), same 642 tests, 0 errors

`pool: 'vmThreads'` (one jsdom per worker, per-file isolation kept):
29.1 s → 12.4–13.0 s. The pool switch exposed a leaked 300 ms debounce
timer in `versions-gamepage.test.tsx` (`previewCommand` missing from the
file's `LauncherApi` mock → unhandled error after teardown); the mock
now stubs it, like `game-settings-modal.test.tsx` does.

Desktop shell: 31 tests, 0.7 s, unchanged.

### Flakes

- `go test -race -count=5 ./internal/app/`: pass, 210 s.
- `TestSocialWithTheEchoPlugin` ("not connected to the store" under
  load): the friends session can flap between the connected-wait and
  `SetSocialStatus` (the manager reconnects on its own). The test now
  retries a transient "not connected" with a 15 s deadline instead of
  failing; wrong statuses and missing methods still fail at once. Same
  treatment for echo-b in `TestTwoStoresHaveTheirOwnFriends`.
- `TestSteamQRRefresh` (15 s deadline waited out under full-suite load;
  passes solo in 1.5 s) was moved to slow with the other QR/auth polling
  tests; its real cause turned up in #78: the helper polls right after
  `BeginQR`, so with `auth_qr_refresh` set before `auth.begin` the art
  `auth.begin` answered with could already be the refreshed one, and the
  test then waited out its deadline for a change that had happened. The
  knob is now flipped after the first art is captured (15 runs under CPU
  load: clean). `TestSteamLegacyInstallFolderKeepsWorking` varied
  0.9–10.9 s with load (paced downloads): moved to slow too.
- `TestSteamCMMultiAndHeartbeat` (#78) read the fake CM's log once for
  `heartbeat_reply`, but the fake writes that line only after it has sent
  the service response the plugin is waiting for, so the write lands after
  `library.list` returned under load (4 of 25 runs under CPU load). The
  tests now wait for the line (`env.waitCMLog`) instead of reading the log
  once; the same wait covers `logon` / `service …` / `logoff` in the cache
  test. `-count=20` under load, twice in parallel: clean.
- `atlas-22-shell.test.tsx` App tests (#167) hit the 5 s timeout in full
  runs on a loaded box. Two costs, measured: each test's
  `await import('../../App')` was billed to the test budget (0.5 s idle,
  1.5 s with 16 workers) — it is a static import now, like the other App
  tests — and the three tests then mount the whole App (router, shell,
  every view) and switch views four or five times each, 2.3–5.3 s per test
  at 16 workers and 9.4 s with the box at load 35. That is integration-test
  work, so the describe has a 15 s budget. userEvent's per-event delay was
  measured too (a click is 6–24 ms, timers 1–4 ms): not the cause, the
  setups keep the default. 20 of 20 `bun run test` runs with the UI at 16
  workers pass.
- UI tests timing out under load (#170, follow-up to #167): two causes,
  measured on this machine (`nproc` 12). Every axe test did
  `await import('vitest-axe')` inside the test, so the first one in each
  file paid that module's transform and the `axe-core` eval against the 5 s
  budget; the 12 files now import `axe` statically, which cut their first
  axe test by 22–50% (gameTileVariants 737 → 365 ms, gameTabs 1.5 → 1.2 s,
  launcherSettingsVariants 1.4 → 1.0 s) and moved the cost out of the
  budget. The last two in-test `await import('../../App')` calls
  (pagePresentationAxes, theme-mixed-axes) are static imports now, as in
  #167. `maxWorkers: '50%'` in `apps/ui/vitest.config.ts` (6 workers here)
  keeps one run from taking every core. Full suite: 44.5 s at the old 12
  workers, 47.4 s at 6 (idle); a run with four `yes > /dev/null` loops
  holding the box at load 12 passes (225 files, 1609 tests, 76.3 s). At 6
  workers the slowest test per named file was 0.26–2.84 s, so only the two
  describes that mount the game page or most of the shell got a measured
  budget (× 3): maintenance "Verify and move" 7 s and "Remove from
  library" 6 s, shellNavigation's sourcebar variant 9 s.

### Follow-ups (not done)

- `TestSteamAuth` takes ~15 s even solo against the fake CM; the wait
  is in the login polling path, not the test. Worth profiling separately.
- steamcm heartbeat tests (2 s each) and the 2 s "no duplicate refresh"
  stabilize windows in app auth/stats tests use the product's real
  intervals; shortening them means injecting test clocks.
- Mass `t.Parallel()` in `internal/app` is done (issue #41, below). Still
  serial: the `ECHO_*` plugin-knob tests (~20 `t.Setenv` sites; per-test
  values would need threading through `plugins.Manager.Env` at each call
  site) and the overlap-sensitive `TestAuthStatusRefreshSingleFlight`.

### Follow-up: XDG paths (issue #41, 2026-10-13)

Folders resolve from `PLATYPUS_*` / XDG variables (`internal/paths`), the
App takes explicit dirs (`app.Options`, resolved once in `cmd/platypus-core`
main), and all 43 `t.Setenv("HOME", …)` sites are explicit dirs (41 in
`internal/…`, 2 steam-standalone cell-id tests via `PLATYPUS_STEAM_ROOT`), so 230
env-free `internal/app` tests plus the `internal/settings` tests run with
`t.Parallel()` (`-parallel` caps at GOMAXPROCS = 16). Method as above,
`-count=1`, `nproc` = 16:

| Package | Before (#40) | After (#41) | How |
|---|---|---|---|
| internal/app | 25.1 s | ~8–9 s | parallel env-free tests (serial: `ECHO_*` knobs, singleflight overlap test) |
| default `go test ./...` wall | 28 s | ~13–30 s | app no longer dominates; wall is now `steam-standalone` (~11–29 s run variance, pre-existing pacing/polling waits) + epic/gog (~10 s) |
| everything else | — | unchanged | vitest ~13 s, desktop 0.7 s |

`go test -race -count=3 ./internal/app/ ./internal/settings/ ./internal/paths/`
passes (app ~45 s, settings/paths ~1 s). Full default `go test ./...`:
35 packages, 0 failures. Two flakes fixed along the way, not ignored:
`TestInstallLocationsListDefaultLibrariesAndRecents` encoded the old
temp-`HOME` quirk (a stale default lingering as a library); it now asserts
the clean list. `TestAuthStatusRefreshSingleFlight` needs all 8 readers to
overlap one flight, which load breaks (a straggler correctly starts another
refresh); it stays serial.

## Categories

- Default (`go test ./...`, `bun run test`): unit + in-process tests
  only. No network (refused by a test guard), no slow runtimes.
- Slow (`PLATYPUS_TEST_SLOW=1`, or `go test -short` where noted): real
  plugin processes, Python plugins, full protocol conformance suites,
  download pacing, polling timeouts.
- Network (`PLATYPUS_TEST_NETWORK=1`): tests that dial non-loopback
  hosts. None exist yet; the guard fails the default run if one appears.
- Scripts (root package.json): `test:fast` (default, no network, no
  slow), `test:slow`, `test:network`, `test:all`. `bun run test` keeps
  meaning what CI and agents use today (UI + desktop only, fast set) —
  deliberate: CI already runs Go separately, and agents keep a short
  command for the UI while iterating.

Helpers: `internal/testenv` (`RequireNetwork(t)`, `RequireSlow(t)`).
Go network guard: `internal/testenv` installs an `http.DefaultTransport`
+ dialer refusing non-loopback in `TestMain`-driven packages (or via the
helper). Vitest network guard: `apps/ui/src/test/setup.ts` stubs
`fetch` to refuse non-localhost.

### Isolated clients (`internal/clientns`)

These tests start the namespace helper, and the slow ones real namespaces
with `pasta`. Never run them on the host, where a teardown bug would signal
your own session's processes: run them in a throwaway user, network and mount
namespace.

```sh
go test -c -o /tmp/clientns.test ./internal/clientns
PLATYPUS_TEST_SLOW=1 podman unshare unshare --net --mount -- sh -ec '
  mount --make-rshared /                       # like a real host (stays in here)
  ip link set lo up
  ip link add dummy0 type dummy                # pasta copies a default route
  ip addr add 10.9.9.2/24 dev dummy0
  ip link set dummy0 up
  ip route add default via 10.9.9.1
  echo 0 > /proc/sys/net/ipv4/ip_unprivileged_port_start
  mount -t tmpfs -o uid=1000,gid=1000,mode=755 tmpfs /run/systemd/resolve
  echo "nameserver 127.0.0.53" > /run/systemd/resolve/stub-resolv.conf
  cd /tmp && HOME=/tmp exec setpriv --reuid 1000 --regid 1000 --clear-groups \
    /tmp/clientns.test -test.count=1 -test.v'
```

`setpriv` matters: as root the client keeps its capabilities, and the check
that they are dropped is skipped. The `tmpfs` stands in for
systemd-resolved's folder, for the DNS test, on a host whose
`/etc/resolv.conf` links there. Without a default route the slow tests skip.

## Fake programs (testbin/, issue #66)

`testbin/` holds shell fakes for `steam`, `winetricks`, `protontricks` and
`xdg-open`, plus a fake Proton build (`proton/proton` with
`files/bin/wine` and `files/bin/wineserver`) with a real layout, so runner
detection and the #46 Proton prefix logic see real files. Tests and the
later `dev:sandbox` script (#68) put it first on PATH instead of installing
system packages.

Each fake appends one line per call (argv plus `WINEPREFIX`, `WINE`,
`WINESERVER`, `STEAM_COMPAT_DATA_PATH`) to the call log named by
`PLATYPUS_TESTBIN_LOG`, and behaves as told by env: `PLATYPUS_TESTBIN_EXIT`
(exit code), `PLATYPUS_TESTBIN_SLEEP` (seconds to run),
`PLATYPUS_TESTBIN_STDERR_FILE` (canned stderr file).

Go helper: `testenv.SetupTestBin(t)` puts testbin first on PATH and points
the log at a temp file (`TestBin.Read`/`Lines` read it back,
`ProtonDir`/`Proton` locate the fake build). The steam-standalone tests and
the plugtest steam conformance suite call it, so they pass on a machine
without Steam; `TestRunWinetricksVerbRunsInTheProtonPrefix` drives
`RunWinetricksVerb` for a Proton game and checks the log shows
`WINEPREFIX=<prefix>/pfx` and the build's wine.

## Dev sandbox (`bun run dev:sandbox`, issue #68)

One command that starts the real app in a throwaway sandbox on the
headless server, on top of `testbin/` and the echo knobs above:

```sh
bun run dev:sandbox          # the app on Xvfb, sandbox kept under /tmp afterwards
bun run dev:sandbox --vnc    # also x11vnc + noVNC, prints the browser URL
bun run dev:sandbox --clean  # delete the sandbox dir on exit instead of keeping it
```

What it sets up (`apps/desktop/scripts/sandbox.sh`, in the style of
`headless.sh`, plus the tiny `sandbox-setup.mjs` next to it):

- A fresh dir under /tmp with an isolated HOME and `PLATYPUS_DATA_DIR` /
  `CONFIG_DIR` / `CACHE_DIR` / `PLUGINS`: never your library or logins.
- `testbin/` first on PATH (every fake logs to `testbin-calls.log` in the
  sandbox dir) and the fake Proton build registered as a runner where the
  app discovers runners (`compatibilitytools.d/FakeProton-Sandbox`, like a
  real custom Proton).
- echo installed from the working tree, approved and logged in (code
  `letmein`) through the Plugins view's own RPCs — no new core surface —
  with `ECHO_GAMES=30`, `ECHO_SEED=7` and one `ECHO_FIXTURES` game per
  behaviour (run / clean exit / fail / crash).
- Vite on 5193 and remote debugging (loopback only) on a free port from
  9233, both printed, so the app is driven over CDP with curl
  (`/json/list`) or a small Node WebSocket script — no Playwright. Two
  sandboxes started together claim distinct displays/ports (atomic
  reservations under /tmp, random fallback), so both run at once.
- Everything started stops with it, by PID; Ctrl-C (or app exit) leaves no
  Xvfb, Electron, Vite, core or plugin behind. The dir is kept for
  inspection unless `--clean` was given.

`PLATYPUS_VITE_PORT` pins the Vite port when set (`run.mjs` honours it,
else a free one is picked as before); the sandbox sets it per run.

## End-to-end scenarios (`bun run test:e2e`, issue #69)

Scripted runs of the real app in the sandbox above, driven over CDP with a
hand-written driver (Node's built-in WebSocket, no new dependency). Slow:
needs `PLATYPUS_TEST_SLOW=1`, like the Go and vitest slow suites; without it
the command skips instead of failing.

```sh
PLATYPUS_TEST_SLOW=1 bun run test:e2e   # ~50 s on msi headless, all four scenarios
```

What it does (`apps/desktop/e2e/run.mjs`): owns a sandbox dir, starts
`sandbox.sh --sandbox-dir <dir>` in its own process group, connects the
driver (`apps/desktop/e2e/cdp.mjs`) to the printed debugging port, runs the
scenarios (`apps/desktop/e2e/scenarios.mjs`), stops everything by PID
(leader SIGTERM for the ordered cascade, group SIGKILL plus by-PID for
stragglers), and lists leftover PIDs (should be none). The restart scenario
stops the app and starts it again on the same dir (`--sandbox-dir` is the
only sandbox.sh option added for this: a given dir is reused instead of a
fresh mktemp, nothing else changed), so a collection added from a game page
is still there afterwards.

The four scenarios, in run order:

- `library-smart`: the library loads the seeded games (30 bulk with
  `ECHO_SEED=7` plus the four `sandbox-*` fixtures); a smart collection
  (`played=true`, #45) filters them.
- `collection-restart`: a manual collection takes `sandbox-ok` from its game
  page ("Add to collection"); it still lists the game after the restart.
- `crash-winetricks`: `sandbox-crash` (a wine fixture, so it runs through a
  runner) is put on FakeProton-Sandbox through the app's own per-game runner
  setting; launching it shows the vcruntime crash hints (#46); the
  winetricks fix calls the fake with `WINEPREFIX=<prefix>/pfx` and the
  build's own wine (`vcrun2022`). The fake Proton runs the game like real
  Proton does (first executable arg is exec'd, so its output and exit reach
  the core) and creates `<prefix>/pfx` on first run, like the real build.
- `playtime-stop`: `sandbox-run` launches (Play shows Stop), stops, and its
  `last_played_at` advances with a session in `play-sessions.json` (short
  runs keep last-played but add no minutes: `playlog.MinSessionSec=10`).

Each scenario is a step list; a failing step throws with its
`scenario/step` name and keeps a screenshot at
`$SANDBOX/e2e-<scenario>-<step>.png` (the sandbox dir path prints at the
start, and is kept afterwards for inspection).

## Writing a new scenario

Append `{ name, steps: [{ name, run }] }` to `SCENARIOS` in
`apps/desktop/e2e/scenarios.mjs`. Keep each step to one visible action plus
one check:

- Prefer words users read: `waitForText`, `clickText`, and the exact-match
  helpers (`gotoLibrary`, `openGamePage`, `clickHero`) — text matching is
  case-insensitive because CSS uppercases headings. Use selectors
  (`click`, `type` with `aria-label`) only for inputs, and add a
  `data-testid` only where nothing else is stable.
- Exact beats includes for short words: "Install" also matches "Installed",
  "Play" also matches "Echo Player" — the helpers match trimmed equality
  for hero buttons for exactly this reason.
- Setup through the page's own backend (`invoke(driver, method, args)` — the
  same RPCs `apps/ui/src/effect/runtime.ts` uses) is fine for what the step
  is not testing (creating a collection, saving a runner); verify the
  feature itself through the UI. After mutating collections behind the UI's
  back, `reloadAndGotoLibrary` so the dropdowns and game page pick it up.
- The grid is virtualized: filter or search before asserting on a game far
  down the list, or it is not in the DOM yet.
- Live state the UI hides is on disk: `testbin-calls.log` (every fake call
  with argv plus `WINEPREFIX`/`WINE`/`WINESERVER`), `data/play-sessions.json`
  (local sessions), `readFileSync/existsSync` from `node:fs` with the
  step's `{ sandboxDir }`.

Run it the same way (`PLATYPUS_TEST_SLOW=1 bun run test:e2e`); while
iterating, a temporary `timeoutMs: 8000` and a wrong expected string fails
a step fast to check its name and screenshot, then revert before committing.
