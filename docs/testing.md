# Testing (issue #40)

Rules for new tests:

- Tests that set `ECHO_*` variables, and `TestAuthStatusRefreshSingleFlight`,
  stay serial. `internal/app` tests that set no environment use `t.Parallel()`.
- UI tests import `App` and `axe` statically, at the top of the file: a cold
  dynamic import can use up the test timeout.

Still slow: `TestSteamAuth` takes about 15 s, and the steamcm heartbeat tests
wait for real intervals because they have no test clock.

## Categories

- Default (`go test ./...`, `bun run test`): unit + in-process tests
  only. No network (refused by a test guard), no slow runtimes.
- Slow (`PLATYPUS_TEST_SLOW=1`, or `go test -short` where noted): real
  plugin processes, Python plugins, full protocol conformance suites,
  download pacing, polling timeouts.
- Network (`PLATYPUS_TEST_NETWORK=1`): tests that dial non-loopback
  hosts; the guard fails such a test in the default run.
- Scripts (root package.json): `test:fast` (default, no network, no
  slow), `test:slow`, `test:network`, `test:all`. `bun run test` keeps
  meaning what CI and agents use today (UI + desktop only, fast set) —
  deliberate: CI already runs Go separately, and agents keep a short
  command for the UI while iterating.

Helpers: `internal/testenv` (`RequireNetwork(t)`, `RequireSlow(t)`, and
`Build(t, pkg)` for a Go program a test runs, compiled once per run).
Go network guard: importing `internal/testenv` makes `http.DefaultTransport`
refuse non-loopback hosts. Vitest network guard: `apps/ui/src/test/setup.ts` stubs
`fetch` to refuse non-localhost.

### Stopping games on Windows (`internal/session`)

`stop_windows.go` has tests of its own, some with a real window. They also run
on Linux, under Wine with a virtual display:

```sh
T=$(mktemp -d); export WINEPREFIX=$T/prefix WINEDEBUG=-all
GOOS=windows go test -c -o $T/session.test.exe ./internal/session
(cd $T && xvfb-run -a wine ./session.test.exe -test.run TestWindows -test.v; wineserver -k)
```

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
  with `ECHO_GAMES=30` (set it to 3000 to measure a large library), `ECHO_SEED=7` and one `ECHO_FIXTURES` game per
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

- Prefer words users read: `waitForText`, `press` (a real mouse click on the
  control with that name) and the helpers (`gotoLibrary`, `openGamePage`) —
  `waitForText` is
  case-insensitive because CSS uppercases headings. Use selectors
  (`click`, `type` with `aria-label`) only for inputs, and add a
  `data-testid` only where nothing else is stable.
- `press` and `find` compare the control's whole visible text or `aria-label`:
  "Play" doesn't match "Echo Player". Give a RegExp when the text carries a
  count or a size (`/^Install\b/` for "Install 6.3 MB"), and `within` when the
  same name appears twice.
- Setup through the page's own backend (`invoke(driver, method, args)` — the
  same RPCs `apps/ui/src/effect/runtime.ts` uses) is fine for what the step
  is not testing (creating a collection, saving a runner); verify the
  feature itself through the UI. After mutating collections behind the UI's
  back, `reloadAndGotoLibrary` so the dropdowns and game page pick it up.
- Live state the UI hides is on disk: `testbin-calls.log` (every fake call
  with argv plus `WINEPREFIX`/`WINE`/`WINESERVER`), `data/play-sessions.json`
  (local sessions), `readFileSync/existsSync` from `node:fs` with the
  step's `{ sandboxDir }`.

Run it the same way (`PLATYPUS_TEST_SLOW=1 bun run test:e2e`); while
iterating, a temporary `timeoutMs: 8000` and a wrong expected string fails
a step fast to check its name and screenshot, then revert before committing.
