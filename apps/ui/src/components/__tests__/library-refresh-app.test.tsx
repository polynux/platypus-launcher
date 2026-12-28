// A store's library read by its own client (protocol 1.27): the app follows
// the run through the core's "client" event, from "being read" to the games.
import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, render, screen, waitFor } from '@testing-library/react';
import { Effect } from 'effect';
import type { Game, SourceWarning } from '../../types';

const core = vi.hoisted(() => ({
  library: { games: [], warnings: [] } as { games: unknown[]; warnings: unknown[] },
  /** When set, getLibrary waits for it, then answers what it was at the call. */
  slow: null as null | Promise<void>,
  /** The same for getGameSettings. */
  slowSettings: null as null | Promise<void>,
  jobs: [] as unknown[],
  runnersRead: 0,
  pluginsRead: 0,
  partial: null as null | ((lib: unknown) => void),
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

vi.mock('../../effect/runtime', async (importOriginal) => {
  const api: Record<string, (...a: never[]) => unknown> = {
    getLibrary: async () => { const lib = core.library; await core.slow; return lib; },
    getProtonVersions: () => { core.runnersRead++; return []; },
    listPlugins: () => { core.pluginsRead++; return []; }, getSessions: () => [], getTweaks: () => [], listCollections: () => [],
    socialViews: () => [], chatUnread: () => [], listJobs: () => core.jobs, getGameSettings: async () => { await core.slowSettings; return {}; }, getLauncherSettings: () => ({}),
  };
  return {
    ...(await importOriginal<typeof import('../../effect/runtime')>()),
    LauncherApi: new Proxy({}, {
      get: (_t, k: string) => (...a: never[]) => Effect.tryPromise({ try: async () => api[k]?.(...a), catch: (e) => e as Error }),
    }),
    onLibraryPartial: (cb: (lib: unknown) => void) => { core.partial = cb; return () => {}; },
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

afterEach(() => { cleanup(); core.library = { games: [], warnings: [] }; core.slow = null; core.slowSettings = null; core.jobs = []; core.runnersRead = 0; core.pluginsRead = 0; window.localStorage.clear(); window.location.hash = ''; });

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
    await clientEvent(); // this read hangs
    core.slow = null;
    core.library = { games: [game], warnings: [] };
    await clientEvent();
    await screen.findByRole('button', { name: /^(U )?Ubisoft/ });
    await act(async () => { release(); });
    await act(async () => { await new Promise((r) => setTimeout(r, 50)); });
    expect(screen.queryByText('Reading the Ubisoft Connect library…')).toBeNull();
    expect(screen.getByRole('button', { name: /^(U )?Ubisoft/ })).toBeInTheDocument();
  }, 20_000);

  it('reads the library only, and leaves a startup scan its partial listings', async () => {
    window.localStorage.setItem('platypus.ownership', 'owned');
    window.location.hash = '#/library';
    let release = () => {};
    core.slow = new Promise((r) => { release = r; });
    render(<App />);
    await waitFor(() => expect(core.runnersRead).toBe(1));
    await clientEvent();
    await act(async () => { core.partial?.({ games: [game], warnings: [] }); });
    expect(await screen.findByRole('button', { name: /^(U )?Ubisoft/ })).toBeInTheDocument();
    core.library = { games: [game], warnings: [] };
    await act(async () => { release(); });
    await clientEvent();
    expect(core.runnersRead).toBe(1);
  }, 20_000);

  // A plugin says what it offers once started, which the listing does.
  it('reads the plugins after the library', async () => {
    let release = () => {};
    core.slow = new Promise((r) => { release = r; });
    render(<App />);
    await waitFor(() => expect(core.runnersRead).toBe(1));
    expect(core.pluginsRead).toBe(0);
    await act(async () => { release(); });
    await waitFor(() => expect(core.pluginsRead).toBe(1));
  }, 20_000);

  it('never puts a partial startup listing over a newer full read', async () => {
    window.localStorage.setItem('platypus.ownership', 'owned');
    window.location.hash = '#/library';
    core.slow = new Promise(() => {}); // the startup scan hangs
    render(<App />);
    await waitFor(() => expect(core.runnersRead).toBe(1));
    let release = () => {};
    core.slowSettings = new Promise((r) => { release = r; });
    const older = { games: [{ ...game, id: 'p.gog.1', source: 'gog', store: 'gog' }], warnings: [] };
    const tab = (name: RegExp) => screen.queryByRole('button', { name });
    await act(async () => { core.partial?.(older); }); // waits for the settings
    core.slow = core.slowSettings = null;
    core.library = { games: [game], warnings: [] };
    await clientEvent();
    await screen.findByRole('button', { name: /^(U )?Ubisoft/ });
    await act(async () => { release(); await new Promise((r) => setTimeout(r, 50)); });
    expect(tab(/GOG/)).toBeNull();
    await act(async () => { core.partial?.(older); await new Promise((r) => setTimeout(r, 50)); });
    expect(tab(/GOG/)).toBeNull();
    expect(tab(/^(U )?Ubisoft/)).toBeInTheDocument();
  }, 20_000);

  it('says in Downloads what its queued jobs wait for, while the startup scan still runs', async () => {
    const job = {
      id: 'j1', kind: 'install', source: 'ubisoft-connect', game_id: game.id, store_game_id: '1', title: 'Beyond Good',
      state: 'queued', bytes: 0, total: 0, speed: 0, percent: -1, attempts: 0, created_at: 0, updated_at: 0,
    };
    const other = { ...job, id: 'j2', source: 'gog', game_id: 'p.gog.1', title: 'Other' };
    const jobsEvent = (list: unknown[]) => act(async () => { for (const cb of events.get('jobs') ?? []) cb(list); });
    core.jobs = [job, other];
    core.slow = new Promise(() => {}); // a store that never answers: no library read ends
    window.location.hash = '#/downloads';
    render(<App />);
    await waitFor(() => expect(core.runnersRead).toBe(1));
    await act(async () => { core.partial?.({ games: [game], warnings: [] }); }); // the stores that did
    expect((await screen.findAllByText(/Beyond Good/)).length).toBeGreaterThan(0);
    expect(screen.queryByText(/Reading the Ubisoft Connect library…/)).toBeNull();
    await jobsEvent([{ ...job, waiting: reading.notice }, other]);
    expect(screen.getAllByText(/Reading the Ubisoft Connect library…/)).toHaveLength(1); // its own job only
    await jobsEvent([job, other]);
    expect(screen.queryByText(/Reading the Ubisoft Connect library…/)).toBeNull();
  }, 20_000);

  it("logs a store's warning in the user's language", async () => {
    core.library = { games: [], warnings: [{
      source: 'ubisoft-connect', message: 'raw', needs_auth: true,
      notice: { code: 'client.signIn', params: { client: 'Ubisoft Connect' }, message: 'raw' },
    } satisfies SourceWarning] };
    window.location.hash = '#/activity';
    render(<App />);
    expect(await screen.findByText(/^Ubisoft Connect needs you to sign in again\./)).toBeInTheDocument();
    expect(screen.queryByText('raw')).toBeNull();
  }, 20_000);
});
