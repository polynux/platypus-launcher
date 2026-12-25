// A store's library read by its own client (protocol 1.27): the app follows
// the run through the core's "client" event, from "being read" to the games.
import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, render, screen, waitFor } from '@testing-library/react';
import { Effect } from 'effect';
import type { Game, SourceWarning } from '../../types';

const core = vi.hoisted(() => ({
  library: { games: [], warnings: [] } as { games: unknown[]; warnings: unknown[] },
  /** When set, getProtonVersions waits for it: a read whose other calls are slow. */
  slow: null as null | Promise<void>,
}));
const events = vi.hoisted(() => new Map<string, Set<(data: unknown) => void>>());

vi.mock('../../effect/bridge', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../effect/bridge')>()),
  onEvent: (name: string, cb: (data: unknown) => void) => {
    const subs = events.get(name) ?? new Set();
    events.set(name, subs.add(cb));
    return () => subs.delete(cb);
  },
}));

vi.mock('../../effect/runtime', () => {
  const api: Record<string, (...a: never[]) => unknown> = {
    getLibrary: () => core.library,
    getProtonVersions: async () => { await core.slow; return []; },
    listPlugins: () => [], getSessions: () => [], getTweaks: () => [], listCollections: () => [],
    socialViews: () => [], chatUnread: () => [], listJobs: () => [], getGameSettings: () => ({}), getLauncherSettings: () => ({}),
  };
  return {
    LauncherApi: new Proxy({}, {
      get: (_t, k: string) => (...a: never[]) => Effect.tryPromise({ try: async () => api[k]?.(...a), catch: (e) => e as Error }),
    }),
    onJobs: () => () => {}, onLibrary: () => () => {}, onLibraryPartial: () => () => {},
    onPlaytime: () => () => {}, onActivity: () => () => {}, onSession: () => () => {},
    onSocial: () => () => {}, onChat: () => () => {}, onCloud: () => () => {}, onFamily: () => () => {},
  };
});

vi.mock('../../lib/theme', async (importOriginal) => {
  const mod = await importOriginal<typeof import('../../lib/theme')>();
  const variants: Record<string, string> = { 'shell.navigation': 'sourcebar', 'library.presentation': 'list-detail' };
  return { ...mod, useVariant: (axis: string) => variants[axis] ?? 'page', useThemeLayout: () => null, loadTheme: () => Promise.resolve() };
});

import { App } from '../../App';

const reading: SourceWarning = {
  source: 'ubisoft-connect', message: 'raw', refreshing: true,
  notice: { code: 'client.refreshing', params: { client: 'Ubisoft Connect' }, message: 'raw' },
};
const game = {
  id: 'p.ubisoft-connect.1', source: 'ubisoft-connect', store: 'ubisoft', store_app_id: '1', title: 'Beyond Good',
  cover_url: '', banner_url: '', hero_url: '', install_dir: '', executable: '', is_installed: false,
  settings: { runner_id: '', wine_prefix: '', env_vars: {} }, shared_by: null,
} as unknown as Game;

const clientEvent = () => act(async () => { for (const cb of events.get('client') ?? []) cb('ubisoft-connect'); });

afterEach(() => { cleanup(); core.library = { games: [], warnings: [] }; core.slow = null; window.localStorage.clear(); window.location.hash = ''; });

describe('a library read by its client', () => {
  it('shows it being read, then its games', async () => {
    window.localStorage.setItem('platypus.ownership', 'owned');
    window.location.hash = '#/library';
    render(<App />);
    await screen.findByRole('button', { name: 'Every store' });
    core.library = { games: [], warnings: [reading] };
    await clientEvent();
    expect(await screen.findByText('Reading the Ubisoft Connect library…')).toBeInTheDocument();
    core.library = { games: [game], warnings: [] };
    await clientEvent();
    await waitFor(() => expect(screen.queryByText('Reading the Ubisoft Connect library…')).toBeNull());
    // Its store has a tab now, with the game.
    expect(screen.getByRole('button', { name: /^(U )?Ubisoft/ })).toBeInTheDocument();
  }, 20_000);

  it('never goes back to an older read that answers last', async () => {
    window.location.hash = '#/library';
    render(<App />);
    await screen.findByRole('button', { name: 'Every store' });
    let release = () => {};
    core.slow = new Promise((r) => { release = r; });
    core.library = { games: [], warnings: [reading] };
    await clientEvent(); // this read hangs on a slow call
    core.slow = null;
    core.library = { games: [game], warnings: [] };
    await clientEvent();
    await screen.findByRole('button', { name: /^(U )?Ubisoft/ });
    await act(async () => { release(); });
    await act(async () => { await new Promise((r) => setTimeout(r, 50)); });
    expect(screen.queryByText('Reading the Ubisoft Connect library…')).toBeNull();
    expect(screen.getByRole('button', { name: /^(U )?Ubisoft/ })).toBeInTheDocument();
  }, 20_000);
});
