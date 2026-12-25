// E2E scenarios (issue #69): four step lists against the sandbox app.
// Each scenario is { name, steps: [{ name, run(ctx) }] }. A failing step
// names itself and keeps a screenshot; run.mjs enforces that. Steps drive
// the UI through the CDP driver where the words are stable (text, roles,
// aria labels) and use the page's own backend (window.platypus.invoke, the
// same RPCs the UI uses) for setup and strict checks. No new abstraction:
// a scenario is just data plus small async functions.
//
// Adding one: append { name, steps } to SCENARIOS, keep each step to one
// visible action plus one check, and prefer waiting for words the user sees
// (waitForText) over selectors. See docs/testing.md.
import { readFileSync, existsSync } from 'node:fs';

// The backend the page itself uses: window.platypus.invoke(method, args).
// Same RPCs, same args as apps/ui/src/effect/runtime.ts.
async function invoke(driver, method, args = []) {
  return driver.evaluate(async (m, a) => {
    // @ts-ignore: page global from the desktop preload
    return await window.platypus.invoke(m, a).catch((e) => { throw new Error(e.message); });
  }, [method, args]);
}

async function library(driver) {
  const lib = await invoke(driver, 'GetLibrary', []);
  return lib?.games ?? lib ?? [];
}

async function collections(driver) {
  try {
    return await invoke(driver, 'ListCollections', []);
  } catch {
    return [];
  }
}

function findGame(games, idPart) {
  return games.find((g) => g.id === idPart || g.id?.endsWith?.('.' + idPart) || g.title?.includes(idPart));
}

const STAGE = '[data-nav-region="stage"]';
const SEARCH = 'input[data-search]';

/** The titles in the library list, in order (the list view shows every row). */
const shownTitles = (driver) => driver.evaluate(() =>
  [...document.querySelectorAll('[data-game-row]')].map((r) => (r.querySelector('.truncate')?.textContent ?? '').trim()));

// A menu or dialog that is still closing swallows the next click.
const gone = (driver, selector) =>
  driver.waitFor((s) => !document.querySelector(s), [selector], { pollMs: 100, label: `${selector} closed` });

// Open the library through the top bar, on every owned game and with an empty
// search: both persist from one scenario to the next.
async function gotoLibrary(driver) {
  await driver.press('Library', { within: 'nav[aria-label="Main"]', timeoutMs: 60000 });
  await driver.press('List');
  await driver.press(/^All games\b/);
  await driver.type(SEARCH, '');
}

// The UI loads collections once and updates them through its dialogs: a
// collection created behind its back (invoke, the same RPC the dialog uses)
// reaches the Collections menu and the game page only after a reload.
async function reloadAndGotoLibrary(driver) {
  await driver.evaluate(() => location.reload());
  await gotoLibrary(driver);
}

// Open a game's page: find it in the library list and select its row; the
// game fills the stage beside the list.
async function openGamePage(driver, title) {
  await gotoLibrary(driver);
  await driver.type(SEARCH, title);
  await driver.press(new RegExp(`^${title}\\b`), { within: 'aside:has([data-search])' });
  await driver.waitFor((t, s) => document.querySelector(s)?.textContent?.trim() === t, [title, `${STAGE} h1`], { label: `${title} on the stage` });
}

// Pick a filter from the Collections menu, or open its Manage dialog. The
// menu's button carries the name of the collection that filters the library.
async function collectionsMenu(driver, item, active = 'Collections') {
  await driver.press(active, { within: '[data-region="sourcebar"]' });
  await driver.press(item, { within: '[role=menu]' });
  await gone(driver, '[role=menu]');
}

/** Changes the Played condition of the smart collection that filters the library. */
async function editPlayed(driver, name, value) {
  await collectionsMenu(driver, 'Manage', name);
  await driver.press(`Edit conditions for ${name}`, { within: '[role=dialog]' });
  await driver.press('Played', { within: '[role=dialog]' });
  await driver.press(value, { within: '[role=listbox]' });
  await driver.press('Save changes', { within: '[role=dialog]' });
  await driver.press('Close', { within: '[role=dialog]' });
  await gone(driver, '[role=dialog]');
}

// Install through the page's Install button and its options dialog, unless the
// game already is.
async function ensureInstalled(driver, gameId, title) {
  if (findGame(await library(driver), gameId)?.is_installed) return;
  await openGamePage(driver, title);
  await driver.press(/^Install\b/, { within: STAGE });
  await driver.press(/^Install\b/, { within: '[role=dialog]' });
  await driver.waitFor(async (id) => {
    // @ts-ignore: page global from the desktop preload
    const lib = await window.platypus.invoke('GetLibrary', []);
    return (lib?.games ?? []).some((x) => (x.id === id || x.id.endsWith(`.${id}`)) && x.is_installed);
  }, [gameId], { timeoutMs: 120000, label: `${title} installed` });
}

export const SCENARIOS = [
  {
    name: 'library-smart',
    steps: [
      {
        name: 'library-loads-seeded-games',
        run: async ({ driver }) => {
          await gotoLibrary(driver);
          await driver.type(SEARCH, 'sandbox');
          await driver.waitForText('Echo sandbox-run', { timeoutMs: 60000 });
          const games = await library(driver);
          if (games.length < 30) throw new Error(`library has ${games.length} games, want >= 30 seeded`);
          const ids = new Set(games.map((g) => g.id));
          for (const fx of ['sandbox-run', 'sandbox-ok', 'sandbox-fail', 'sandbox-crash']) {
            if (![...ids].some((id) => id === fx || id.endsWith('.' + fx))) {
              throw new Error(`fixture ${fx} missing from library (${games.length} games)`);
            }
          }
        },
      },
      {
        // Only the real shell loses it: the page translates a refusal by its code.
        name: 'refusal-keeps-its-code',
        run: async ({ driver }) => {
          const code = await driver.evaluate(() =>
            window.platypus.invoke('StopGame', ['p.echo.sandbox-run']).then(() => 'no refusal', (e) => e.data?.code ?? null));
          if (code !== 'game.notRunning') throw new Error(`stopping a game that isn't running: ${code}, want game.notRunning`);
        },
      },
      {
        name: 'smart-collection-filters',
        run: async ({ driver }) => {
          // A smart filter on the seeded facts (#45, ECHO_SEED=7): played
          // games are ~3/5 of the bulk library, so the filtered view is
          // smaller but non-empty. Created through the app's own RPC, the
          // same one the manager dialog uses.
          const list = await invoke(driver, 'CreateCollection', ['e2e-played', { played: true }]);
          const smart = list.find((c) => c.name === 'e2e-played');
          if (!smart || !smart.smart) throw new Error('smart collection was not created');
          await reloadAndGotoLibrary(driver);
          const all = (await shownTitles(driver)).length;
          const shows = (n, label) => driver.waitFor((n) => document.querySelectorAll('[data-game-row]').length === n, [n], { label });
          await collectionsMenu(driver, /^e2e-played\b/);
          await driver.waitFor((n) => document.querySelectorAll('[data-game-row]').length < n, [all], { label: 'smart collection filters the list' });
          const played = await shownTitles(driver);
          // The fixtures were never played; some seeded games were.
          if (played.length === 0) throw new Error('played=true matches nothing; ECHO_SEED=7 not active?');
          if (played.some((t) => t.startsWith('Echo sandbox-'))) throw new Error(`played=true shows a game never played: ${played.join(', ')}`);
          // Editing the condition updates the selected collection at once.
          await editPlayed(driver, 'e2e-played', 'No');
          await shows(all - played.length, 'played=false shows the other games');
          await editPlayed(driver, 'e2e-played', 'Yes');
          await shows(played.length, 'played=true shows the first list again');
          // Clean up so reruns start fresh (delete is idempotent here).
          try { await invoke(driver, 'DeleteCollection', [smart.id]); } catch {}
        },
      },
    ],
  },
  {
    name: 'collection-restart',
    steps: [
      {
        name: 'add-game-to-collection',
        run: async ({ driver }) => {
          await ensureInstalled(driver, 'sandbox-ok', 'Echo sandbox-ok');
          await openGamePage(driver, 'Echo sandbox-ok');
          await driver.press('Add to collection', { within: STAGE });
          await driver.waitForText('Collections for', { timeoutMs: 15000 });
          // Make a manual collection taking this game (same RPC the dialog uses).
          let list = await collections(driver);
          let manual = list.find((c) => c.name === 'e2e-keep' && !c.smart);
          if (!manual) {
            list = await invoke(driver, 'CreateCollection', ['e2e-keep', {}]);
            manual = list.find((c) => c.name === 'e2e-keep');
          }
          if (!manual) throw new Error('manual collection e2e-keep missing');
          const games = await library(driver);
          const g = findGame(games, 'sandbox-ok');
          await invoke(driver, 'AddCollectionGame', [manual.id, g.id]);
          // Close the picker, reload so the game page picks up the new
          // membership, and check the page names the collection.
          await driver.press('Done', { within: '[role=dialog]' });
          await gone(driver, '[role=dialog]');
          await reloadAndGotoLibrary(driver);
          await openGamePage(driver, 'Echo sandbox-ok');
          await driver.waitForText('e2e-keep', { timeoutMs: 15000 });
        },
      },
      {
        name: 'collection-survives-restart',
        // The runner stops the app and starts it again on the same sandbox
        // dir (see run.mjs); this step only verifies the collection is still
        // there. It runs twice: before and after the restart.
        run: async ({ driver }) => {
          // Straight invoke, not collections(): a failing call must fail
          // the step with its own error, not read as "no collections".
          const list = await invoke(driver, 'ListCollections', []);
          const manual = list.find((c) => c.name === 'e2e-keep' && !c.smart);
          if (!manual) throw new Error('e2e-keep gone (before or after restart)');
          const games = await library(driver);
          const g = findGame(games, 'sandbox-ok');
          if (!g) throw new Error('sandbox-ok gone after restart');
          if (!manual.games?.includes(g.id)) {
            throw new Error(`e2e-keep no longer lists ${g.id}: ${(manual.games ?? []).join(',')}`);
          }
        },
      },
    ],
  },
  {
    name: 'crash-winetricks',
    steps: [
      {
        name: 'put-crash-game-on-fake-proton',
        run: async ({ driver }) => {
          await ensureInstalled(driver, 'sandbox-crash', 'Echo sandbox-crash');
          // The crash game is a wine fixture (sandbox.sh wine:true), so the
          // runner picker applies. Set it through the app's own per-game
          // setting, like the settings modal does.
          const runners = await invoke(driver, 'GetProtonVersions', []);
          const fake = runners.find((r) => (r.name ?? '').includes('FakeProton-Sandbox'))
            ?? runners.find((r) => (r.id ?? '').includes('FakeProton'));
          if (!fake) throw new Error(`FakeProton-Sandbox missing from runners: ${JSON.stringify(runners.map((r) => r.id ?? r.name))}`);
          const settings = await invoke(driver, 'GetGameSettings', []);
          const games = await library(driver);
          const g = findGame(games, 'sandbox-crash');
          const cur = settings[g.id] ?? settings[g.id?.split?.('.')?.pop?.()] ?? {};
          await invoke(driver, 'SaveGameSettings', [g.id, { ...cur, runner_id: fake.id }]);
          const after = await invoke(driver, 'GetGameSettings', []);
          const saved = after[g.id];
          if (saved?.runner_id !== fake.id) {
            throw new Error(`runner not saved: want ${fake.id}, got ${saved?.runner_id}`);
          }
        },
      },
      {
        name: 'launch-crash-hints-appear',
        run: async ({ driver }) => {
          await openGamePage(driver, 'Echo sandbox-crash');
          await driver.press('Play', { within: STAGE });
          // The fixture sleeps 200 ms, writes vcruntime lines, exits 1: the
          // Compatibility tab explains it and offers the winetricks fix (#46).
          await driver.press(/^Compatibility/, { within: STAGE });
          await driver.waitForText('The last launch ended early', { timeoutMs: 60000 });
          await driver.waitForText('vcruntime140_1.dll is missing');
        },
      },
      {
        name: 'winetricks-fix-hits-fake-with-prefix',
        run: async ({ driver, sandboxDir }) => {
          await driver.press('Install vcrun2022 with winetricks', { within: STAGE });
          await new Promise((r) => setTimeout(r, 3000));
          const logPath = `${sandboxDir}/testbin-calls.log`;
          if (!existsSync(logPath)) throw new Error('testbin log missing: ' + logPath);
          const log = readFileSync(logPath, 'utf8');
          const lines = log.split('\n').filter((l) => l.startsWith('winetricks'));
          if (lines.length === 0) throw new Error('fake winetricks never called; log:\n' + log.slice(-2000));
          const last = lines[lines.length - 1];
          // Proton prefix layout (#46): WINEPREFIX=<prefix>/pfx and the
          // build's own wine, not the system one.
          if (!/\/pfx/.test(last)) throw new Error('winetricks missed the pfx: ' + last);
          if (!/FakeProton-Sandbox/.test(last) && !/files\/bin\/wine/.test(last)) {
            throw new Error('winetricks missed the fake wine: ' + last);
          }
          // The vcruntime log maps to the vcrun2022 verb (internal/crashhints).
          if (!/vcrun|vcredist|vcruntime/.test(last)) throw new Error('winetricks missed the verb: ' + last);
        },
      },
    ],
  },
  {
    name: 'playtime-stop',
    steps: [
      {
        name: 'launch-long-running-game',
        run: async ({ driver }) => {
          await ensureInstalled(driver, 'sandbox-run', 'Echo sandbox-run');
          await openGamePage(driver, 'Echo sandbox-run');
          await driver.press('Play', { within: STAGE });
          // Running state offers Stop with a clock; the fixture sleeps until stopped.
          await driver.find(/^Stop/, { within: STAGE, timeoutMs: 60000 });
        },
      },
      {
        name: 'stop-and-playtime-updates',
        run: async ({ driver, sandboxDir }) => {
          const beforeList = await library(driver);
          const before = findGame(beforeList, 'sandbox-run');
          const beforeLast = before?.last_played_at ?? 0;
          await driver.press(/^Stop/, { within: STAGE });
          await driver.find('Play', { within: STAGE, timeoutMs: 60000 });
          await new Promise((r) => setTimeout(r, 2000));
          const afterList = await library(driver);
          const after = findGame(afterList, 'sandbox-run');
          if (!after) throw new Error('sandbox-run missing after stop');
          // Last played is the fast signal (short sessions keep it but add
          // no minutes: playlog.MinSessionSec=10, minutes round down).
          if (!after.last_played_at || after.last_played_at < beforeLast) {
            throw new Error(`last_played_at did not advance: ${beforeLast} -> ${after.last_played_at}`);
          }
          // The local session log is the minutes behind the UI.
          const sessionsPath = `${sandboxDir}/data/play-sessions.json`;
          if (existsSync(sessionsPath)) {
            const raw = readFileSync(sessionsPath, 'utf8');
            if (!raw.includes('sandbox-run')) throw new Error('play-sessions.json misses sandbox-run');
          }
        },
      },
    ],
  },
];
