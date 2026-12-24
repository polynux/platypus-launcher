// The core changes saved game settings on its own: a new Wine prefixes folder
// pins each existing prefix, a prefix preset fills in several keys. Every save
// sends the whole object, so the UI must hold the core's settings by then or
// the save erases what the core wrote.
import React from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Effect } from 'effect';

type Settings = Record<string, unknown>;
const core = vi.hoisted(() => ({
  saved: {} as Record<string, Record<string, unknown>>,
  saves: [] as Record<string, unknown>[],
  folderError: false,
  /** Set while a test holds the next library read back. */
  hold: null as null | Promise<void>,
  reads: 0,
  toasts: [] as { action?: { onClick: () => void } }[],
}));

vi.mock('../../effect/runtime', () => {
  const settings = { prefixes_folder: '', default_prefixes_folder: '/old' };
  const game = () => ({
    id: 'g1', source: 'echo', store: 'echo', store_app_id: '1', title: 'Alpha Quest',
    cover_url: '', banner_url: '', hero_url: '', install_dir: '/games/alpha', executable: 'alpha.exe',
    is_installed: true, settings: { runner_id: '', wine_prefix: '', env_vars: {} }, shared_by: null,
  });
  const api: Record<string, (...a: never[]) => unknown> = {
    getLibrary: async () => {
      core.reads += 1;
      if (core.hold) await core.hold;
      return { games: [game()], warnings: [] };
    },
    rescanLibrary: () => api.getLibrary(),
    getProtonVersions: () => [{ id: 'ge', name: 'GE-Proton', path: '/r/ge', is_default: true }],
    listPlugins: () => [], getSessions: () => [], getTweaks: () => [], listCollections: () => [],
    migrationNotice: () => null, socialViews: () => [], chatUnread: () => [], listJobs: () => [],
    getGameSettings: () => structuredClone(core.saved),
    getLauncherSettings: () => settings,
    pickFolder: () => '/new',
    // Like App.SetPrefixesFolder: existing prefixes are pinned before the new
    // folder is checked, so the pins stay even when the folder is refused.
    setPrefixesFolder: (path: string) => {
      core.saved.g1 = { ...core.saved.g1, wine_prefix: '/old/g1' };
      if (core.folderError) throw new Error('a folder must be an absolute path');
      return { ...settings, prefixes_folder: path };
    },
    saveGameSettings: (id: string, s: Settings) => {
      core.saved[id] = s;
      core.saves.push(s);
    },
  };
  return {
    LauncherApi: new Proxy({}, {
      get: (_t, k: string) => (...a: never[]) => Effect.tryPromise({
        try: async () => api[k]?.(...a),
        catch: (e) => e as Error,
      }),
    }),
    onJobs: () => () => {}, onLibrary: () => () => {}, onLibraryPartial: () => () => {},
    onPlaytime: () => () => {}, onActivity: () => () => {}, onSession: () => () => {},
    onSocial: () => () => {}, onChat: () => () => {}, onCloud: () => () => {}, onFamily: () => () => {},
  };
});

vi.mock('../../lib/notify', () => {
  const push = (_msg: string, o: { action?: { onClick: () => void } } = {}) => { core.toasts.push(o); };
  return { notify: { success: push, info: push, error: push } };
});

vi.mock('../../lib/theme', async (importOriginal) => {
  const mod = await importOriginal<typeof import('../../lib/theme')>();
  const variants: Record<string, string> = {
    'shell.navigation': 'sourcebar', 'fixes.presentation': 'cards', 'settings-row.style': 'srow', 'library.presentation': 'list-detail',
  };
  return { ...mod, useVariant: (axis: string) => variants[axis] ?? 'page', useThemeLayout: () => null, loadTheme: () => Promise.resolve() };
});

import { App } from '../../App';

const go = (hash: string) => act(async () => { window.location.hash = hash; });
const useDefaultRunner = () => screen.findByRole('button', { name: 'Use GE-Proton' });

async function changePrefixesFolder(user: ReturnType<typeof userEvent.setup>) {
  await go('#/settings');
  const section = await waitFor(() => {
    const el = document.getElementById('settings-block-prefixes');
    expect(el).not.toBeNull();
    return el!;
  });
  const change = within(section).getByRole('button', { name: /Change/ });
  await waitFor(() => expect(change).toBeEnabled());
  await user.click(change);
  await waitFor(() => expect(core.saved.g1.wine_prefix).toBe('/old/g1'));
}

beforeEach(() => {
  core.saved = { g1: { runner_id: 'gone', wine_prefix: '', env_vars: {} } };
  core.saves = [];
  core.folderError = false;
  core.hold = null;
  core.reads = 0;
  core.toasts = [];
  window.location.hash = '';
});
afterEach(() => { cleanup(); window.localStorage.clear(); window.location.hash = ''; });

describe('a save never erases what the core wrote', () => {
  it('keeps the prefix pinned by a new prefixes folder', async () => {
    const user = userEvent.setup();
    render(<App />);
    await changePrefixesFolder(user);
    await go('#/fixes');
    await user.click(await useDefaultRunner());
    await waitFor(() => expect(core.saves).toHaveLength(1));
    expect(core.saves[0]).toMatchObject({ runner_id: 'ge', wine_prefix: '/old/g1' });
  }, 20_000);

  it('keeps the pin when the new folder is refused', async () => {
    const user = userEvent.setup();
    core.folderError = true;
    render(<App />);
    await changePrefixesFolder(user);
    await go('#/fixes');
    await user.click(await useDefaultRunner());
    await waitFor(() => expect(core.saves).toHaveLength(1));
    expect(core.saves[0]).toMatchObject({ runner_id: 'ge', wine_prefix: '/old/g1' });
  }, 20_000);

  it('keeps the pin when an earlier runner change is undone', async () => {
    const user = userEvent.setup();
    render(<App />);
    await go('#/fixes');
    await user.click(await useDefaultRunner());
    await waitFor(() => expect(core.toasts.some((x) => x.action)).toBe(true));
    await changePrefixesFolder(user);
    await act(async () => { core.toasts.find((x) => x.action)!.action!.onClick(); });
    await waitFor(() => expect(core.saves).toHaveLength(2));
    expect(core.saves[1]).toMatchObject({ runner_id: 'gone', wine_prefix: '/old/g1' });
  }, 20_000);

  it('keeps a change made while a slow library read is out', async () => {
    const user = userEvent.setup();
    render(<App />);
    await go('#/runners');
    let release = () => {};
    core.hold = new Promise((r) => { release = r; });
    const before = core.reads;
    await user.click(await screen.findByRole('button', { name: /rescan/i }));
    await waitFor(() => expect(core.reads).toBeGreaterThan(before));
    await go('#/fixes');
    await user.click(await useDefaultRunner());
    await waitFor(() => expect(core.saves).toHaveLength(1));
    await act(async () => { release(); await core.hold; });
    await waitFor(() => expect(core.toasts.length).toBeGreaterThan(1));
    expect(screen.queryByRole('button', { name: 'Use GE-Proton' })).toBeNull();
  }, 20_000);
});
