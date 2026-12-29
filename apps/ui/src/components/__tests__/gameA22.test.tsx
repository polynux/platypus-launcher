// Issue #137 (/22 game page + settings drawer): the strip renders per game
// state (installed, not installed, running, failed, conflict, multi-copy),
// the tabs carry counts, the hero back overlays the art, the launch notes row
// shows under the strip, and the drawer categories map to real settings.
import React from 'react';
import { describe, expect, it, vi, afterEach, beforeEach } from 'vitest';
import { act, fireEvent, render as rtlRender, cleanup, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Effect } from 'effect';

const cloudState = vi.hoisted(() => ({
  status: null as null | { state: string; conflicts: unknown[]; checkedAt: number },
  handlers: new Set<(e: unknown) => void>(),
  cancel: vi.fn(),
  busy: '',
}));

vi.mock('../../lib/theme', async (importOriginal) => {
  const mod = await importOriginal<typeof import('../../lib/theme')>();
  return {
    ...mod,
    useVariant: (axis: string) => {
      if (axis === 'shell.navigation') return 'sourcebar';
      if (axis === 'dashboard.presentation') return 'home';
      if (axis === 'fixes.presentation') return 'cards';
      if (axis === 'activity.presentation') return 'days';
      if (axis === 'runners.presentation') return 'table';
      if (axis === 'downloads.presentation') return 'cards';
      if (axis === 'storage.presentation') return 'cards';
      if (axis === 'plugins.presentation') return 'directory';
      if (axis === 'friends.presentation') return 'panel';
      if (axis === 'store.presentation') return 'storefronts';
      if (axis === 'settings-row.style') return 'srow';
      if (axis === 'toast.style') return 'pill';
      if (axis === 'game.structure') return 'tabs';
      if (axis === 'game-hero.logo') return 'title';
      if (axis === 'game-settings.presentation') return 'dialog';
      if (axis === 'game-hero.chips') return 'solid';
      if (axis === 'label.style') return 'plain';
      return 'page';
    },
    useThemeLayout: () => null,
  };
});

const details = {
  summary: 'A short summary',
  screenshots: ['s1.png', 's2.png'],
  genres: ['Adventure'],
  developers: ['Echo Software'],
  publishers: ['Echo Software'],
  release_date: '2024-01-01',
  hero_url: '',
  achievements: null,
  description_html: '<p>A long description.</p>',
  website: 'https://example.com/echo-tiny',
  store_url: 'https://example.com/store/echo-tiny',
};

vi.mock('../../effect/runtime', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../effect/runtime')>()),
  LauncherApi: {
    getGameDetails: () => Effect.succeed(details as never),
    getCrashHints: () => Effect.succeed(null),
    getInstallSize: () => Effect.succeed({ state: 'known', total: 1500000000, added: 0 } as never),
    getGameOptions: () => Effect.succeed({ groups: [], chosen: {} } as never),
    getRunnerOptions: () => Effect.succeed([] as never),
    getGameAchievements: () => Effect.fail(new Error('no achievements')),
    getCloudInfo: () => Effect.succeed({ mode: 'auto', plugin_mode: 'auto', game_mode: '', status: cloudState.status, running: false, busy: cloudState.busy } as never),
    checkCloudSaves: () => Effect.succeed({ mode: 'auto', plugin_mode: 'auto', game_mode: '', status: cloudState.status, running: false } as never),
    cancelCloudSync: (id: string) => { cloudState.cancel(id); return Effect.succeed(true as never); },
    listSaveBackups: () => Effect.succeed([] as never),
    getSavePaths: () => Effect.succeed([] as never),
    setGameStatus: () => Effect.succeed({ status: 'backlog', user_notes: '' } as never),
    setGameNotes: () => Effect.succeed(undefined as never),
    setPreferredCopy: () => Effect.succeed(undefined as never),
  },
  onCloud: (cb: (e: unknown) => void) => { cloudState.handlers.add(cb); return () => cloudState.handlers.delete(cb); },
}));

vi.mock('../../lib/compat', async (importOriginal) => {
  const mod = await importOriginal<typeof import('../../lib/compat')>();
  return { ...mod, gameCompat: () => Promise.resolve(null), setGameCompat: () => {} };
});

import { GamePage, invalidateGameDetailsCache } from '../GamePage';
import { atlasCategoryForTab, atlasGroups } from '../AtlasSettings';
import { TooltipProvider } from '../ds/tooltip';
import { useCloudProgress } from '../CloudSyncProgress';
import type { Game, StorePlugin } from '../../types';

afterEach(() => { cleanup(); cloudState.status = null; cloudState.busy = ''; });
beforeEach(() => invalidateGameDetailsCache());

const render = (ui: React.ReactElement) => rtlRender(ui, { wrapper: TooltipProvider });

const settings = {
  runner_id: 'auto', wine_prefix: '', launch_arguments: '', env_vars: {}, use_mangohud: false,
  use_gamemode: false, use_gamescope: false, gamescope_w: 0, gamescope_h: 0,
  gamescope_r: 0, gamescope_args: '', eac_runtime: false, battleye_runtime: false, working_dir: '',
} as unknown as Game['settings'];

const plugin = (): StorePlugin =>
  ({ id: 'echo', name: 'Echo', status: 'ready', capabilities: ['install'], declared: ['install'], install_folder: '/games' }) as StorePlugin;

let n = 0;
function game(o: Record<string, unknown> = {}): Game {
  n += 1;
  return {
    id: `a22-${n}`, source: 'echo', store: 'echo', store_app_id: `${n}`, title: `A22 Game ${n}`,
    cover_url: '', banner_url: '', hero_url: '', install_dir: '/games/echo', executable: 'game',
    is_installed: true, installable: true, features: [], settings,
    ...o,
  } as unknown as Game;
}

const base = {
  runners: [{ id: 'proton', name: 'Proton 9', path: '/proton', is_system: true, is_custom: false, is_default: true }],
  backLabel: 'Library', onBack() {}, onLaunch: async () => ({ message: '' }), onStop() {}, onForceStop() {},
  launching: false, tweaks: [], onChangeSettings() {}, onSaveSettings() { return Promise.resolve(); }, onJob() {}, onJobAction() {},
  onAllowFolder() {}, onNavigate() {}, jobs: [], onNotify() {},
};

function page(g: Game, extra: Record<string, unknown> = {}) {
  return render(
    <GamePage
      game={g}
      plugin={plugin()}
      runners={base.runners as never}
      activity={[]}
      {...base}
      collections={[]}
      onManageCollections={() => {}}
      {...extra}
    />,
  );
}

describe('/22 game strip states (issue #137)', () => {
  it('installed: Play + Tune + single store chip + sync state', async () => {
    page(game());
    expect(await screen.findByRole('button', { name: /^Play/ })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Tune/ })).toBeInTheDocument();
    expect(screen.getByText('Echo')).toBeInTheDocument();
    expect(await screen.findByText('Saves not checked')).toBeInTheDocument();
  });

  it('not installed: Install with size, no Play', async () => {
    page(game({ is_installed: false, installable: true }));
    expect(await screen.findByRole('button', { name: /Install/ })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Play/ })).toBeNull();
  });

  it('not installed: offers another folder, unless the store client picks it', async () => {
    const { unmount } = page(game({ is_installed: false }));
    expect(await screen.findByRole('button', { name: 'Change folder' })).toBeInTheDocument();
    unmount();
    const offers = [{ name: 'install', on: true, known: true, orchestrated: true, features: { clientOwnsLocation: true } }];
    page(game({ is_installed: false }), { plugin: { ...plugin(), offers } });
    expect(await screen.findByRole('button', { name: /Install/ })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Change folder' })).toBeNull();
  });

  it('running session: Stop with live elapsed, no Play', async () => {
    page(game(), { session: { game_id: 'x', state: 'running' }, sessionStartedAt: Date.now() - 65000 });
    expect(await screen.findByRole('button', { name: /Stop/ })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Play/ })).toBeNull();
    // Live elapsed mm:ss or hh:mm:ss.
    expect(screen.getByText(/\d+:\d\d(:\d\d)?/)).toBeInTheDocument();
  });

  it('stopping session: no Play, and no forced stop while the polite one is at it', async () => {
    page(game(), { session: { game_id: 'x', state: 'stopping' } });
    expect(await screen.findByRole('button', { name: /Stopping/ })).toBeDisabled();
    expect(screen.queryByRole('button', { name: /^Play/ })).toBeNull();
    expect(screen.queryByRole('button', { name: /Force stop/ })).toBeNull();
    expect(screen.queryByText(/Forcing the stop now/)).toBeNull();
  });

  it('stopping session: a forced stop, with its note, when the core offers it', async () => {
    const onForceStop = vi.fn();
    page(game(), { session: { game_id: 'x', state: 'stopping', can_force: true, message: 'raw', code: 'session.clientFinishing', params: { client: 'Ubisoft Connect' } }, onForceStop });
    fireEvent.click(await screen.findByRole('button', { name: /Force stop/ }));
    expect(onForceStop).toHaveBeenCalledTimes(1);
    expect(screen.getByText(/Forcing the stop now closes Ubisoft Connect too/)).toBeInTheDocument();
  });

  it('paused job: Paused strip button with resume, cancel one click away, no second Install (R4-11)', async () => {
    const user = userEvent.setup();
    const onJobAction = vi.fn();
    const g = game({ is_installed: false, installable: true });
    const job = {
      id: 'j-paused', kind: 'install', source: 'echo', game_id: g.id, store_game_id: '1', title: g.title,
      state: 'paused', bytes: 20950000, total: 41900000, speed: 0, percent: 50, attempts: 1, created_at: 0, updated_at: 0,
    };
    page(g, { job, onJobAction });
    const btn = await screen.findByRole('progressbar', { name: /Paused/ });
    expect(btn).toHaveTextContent('50%');
    expect(btn).toHaveAttribute('title', 'Resume');
    // The paused job stays offered: no duplicate "Install" queued from the page.
    expect(screen.queryByRole('button', { name: /^Install/ })).toBeNull();
    expect(screen.getByRole('button', { name: /Cancel install/ })).toBeInTheDocument();
    await user.click(btn);
    expect(onJobAction).toHaveBeenCalledWith('resume', 'j-paused');
  });

  it('failed job on an uninstalled game: Retry + last attempt', async () => {
    const g = game({ is_installed: false, installable: true });
    const job = {
      id: 'j1', kind: 'install', source: 'echo', game_id: g.id, store_game_id: '1', title: g.title,
      state: 'failed', bytes: 0, total: 0, speed: 0, percent: 0, attempts: 1, created_at: 0, updated_at: 0, error: '',
    };
    page(g, { job });
    expect(await screen.findByRole('button', { name: /Retry/ })).toBeInTheDocument();
    expect(await screen.findByText(/didn't finish/)).toBeInTheDocument();
  });

  it('cloud conflict: a button that opens the conflict dialog', async () => {
    const user = userEvent.setup();
    cloudState.status = { state: 'conflict', conflicts: [{ path: 'save1.dat', local: { mtime: 2, size: 10 }, remote: { mtime: 1, size: 10 } }], checkedAt: 0 };
    page(game());
    const btn = await screen.findByRole('button', { name: /Save conflict/ });
    await user.click(btn);
    expect(await screen.findByText('Saves changed on both sides')).toBeInTheDocument();
  });

  it('multi-copy: segmented chips + an icon compare button that opens the dialog', async () => {
    const user = userEvent.setup();
    const g = game({
      shared_by: { id: 'ana', name: 'Ana' },
      preferred_copy: 'ana',
      copies: [
        { owner_id: 'ana', owner_name: 'Ana', available: true },
        { owner_id: 'ben', owner_name: 'Ben', available: true },
      ],
      copy_compare: {
        baseline: 'ana',
        diffs: [{ owner_id: 'ben', only_here: 1, only_baseline: 0, shared: 3, soundtracks_only_here: 0, soundtracks_only_baseline: 0, soundtracks_shared: 0 }],
      },
    });
    page(g);
    expect(await screen.findByRole('radiogroup', { name: 'Launch from' })).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Compare copies' }));
    expect(await screen.findByRole('dialog', { name: /Compare copies of/ })).toBeInTheDocument();
  });

  it('update waiting: Update button in the strip and a launch note with Choose version', async () => {
    const g = game({ update_available: true });
    page(g);
    expect(await screen.findByRole('button', { name: 'Update' })).toBeInTheDocument();
    expect(await screen.findByText('An update is waiting.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Choose a version' })).toBeInTheDocument();
  });

  it('client launch: the launch notes name the store client', async () => {
    page(game({ client_launch: true }));
    expect(await screen.findByText(/Launches through Echo/)).toBeInTheDocument();
  });
});

describe('/22 hero, tabs and side (issue #137)', () => {
  it('caps the Tune flyout to the remaining space above its anchor', async () => {
    page(game());
    const anchor = await screen.findByRole('button', { name: /Tune/ });
    const parent = anchor.parentElement!;
    parent.style.overflowY = 'auto';
    parent.getBoundingClientRect = () => ({ bottom: 200 } as DOMRect);
    anchor.getBoundingClientRect = () => ({ left: 20, top: 100, bottom: 120 } as DOMRect);
    await userEvent.setup().click(anchor);
    const flyout = await screen.findByRole('dialog');
    expect(flyout).toHaveStyle({ maxHeight: '86px', overflowY: 'auto' });
  });

  it('keeps the artless game hero dark behind its white title in light scheme', async () => {
    const root = document.documentElement;
    const previousScheme = root.getAttribute('data-scheme');
    root.setAttribute('data-scheme', 'light');
    try {
      page(game());
      const title = await screen.findByRole('heading', { name: /^A22 Game/ });
      expect(root).toHaveAttribute('data-scheme', 'light');
      expect(title.closest('div.relative')).toHaveClass('bg-hero-backdrop');
      expect(title).toHaveClass('text-white');
    } finally {
      if (previousScheme === null) root.removeAttribute('data-scheme');
      else root.setAttribute('data-scheme', previousScheme);
    }
  });

  it('leaves bottom scroll room for the last compatibility Apply button', async () => {
    const g = game();
    page(g, { tweaks: [{ id: 'nvapi', title: 'Enable NVAPI', reason: 'Required by this game', kind: 'env', env: { DXVK_NVAPI: '1' } }] });
    await userEvent.setup().click(await screen.findByRole('tab', { name: /Compatibility/ }));
    const apply = await screen.findByRole('button', { name: 'Apply' });
    expect(apply.closest('section')?.parentElement).toHaveClass('pb-20');
  });

  it('the back button overlays the art, and hides on the list-detail stage', async () => {
    const first = page(game());
    const back = await screen.findByRole('button', { name: 'Library' });
    // Over the art: absolute positioning inside the hero frame.
    expect(back.className).toMatch(/absolute/);
    first.unmount();
    cleanup();
    page(game(), { hideBack: true });
    expect(await screen.findByRole('button', { name: /^Play/ })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Library' })).toBeNull();
  });

  const emitCloud = (id: string, e: object) => act(() => cloudState.handlers.forEach((cb) => cb({ game_id: id, ...e })));

  it('shows a running save download beside Play, and cancels it', async () => {
    const g = game();
    page(g);
    await screen.findByText('Saves not checked');
    emitCloud(g.id, { kind: 'progress', phase: 'download', done: 3, total: 12 });
    expect(screen.getByRole('status')).toHaveTextContent('Downloading saves3/12');
    fireEvent.click(screen.getByRole('button', { name: 'Cancel cloud sync' }));
    expect(cloudState.cancel).toHaveBeenCalledWith(g.id);
    emitCloud(g.id, { kind: 'canceled' });
    expect(await screen.findByText('Saves not checked')).toBeInTheDocument();
  });

  it('clears a progress line whose sync ended without another event', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const g = game();
      page(g);
      await screen.findByText('Saves not checked');
      emitCloud(g.id, { kind: 'canceled' });
      // A plugin slow to stop still reports, and the core holds the game for it.
      cloudState.busy = 'pull';
      emitCloud(g.id, { kind: 'progress', phase: 'download', done: 4, total: 12 });
      await act(() => vi.advanceTimersByTimeAsync(4100));
      expect(screen.getByRole('status')).toHaveTextContent('Downloading saves4/12');
      cloudState.busy = '';
      await act(() => vi.advanceTimersByTimeAsync(2100));
      expect(screen.queryByText('Downloading saves')).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it('shows the running sync in the strip and the Saves tab even with a known conflict', async () => {
    cloudState.status = { state: 'conflict', conflicts: [{ path: 'a.sav', local: { size: 1, mtime: 1 }, remote: { size: 1, mtime: 2 } }], checkedAt: 1 };
    const g = game({ features: ['install', 'cloud-saves'] });
    page(g, { plugin: { ...plugin(), capabilities: ['install', 'cloud-saves'], declared: ['install', 'cloud-saves'] } });
    expect(await screen.findByRole('button', { name: 'Save conflict, resolve' })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('tab', { name: /Saves/ }));
    await screen.findByRole('button', { name: 'Choose which saves to keep…' });
    emitCloud(g.id, { kind: 'progress', phase: 'download', done: 1, total: 2 });
    expect(screen.getAllByText('Downloading saves')).toHaveLength(2);
    expect(screen.getAllByRole('button', { name: 'Cancel cloud sync' })).toHaveLength(2);
    emitCloud(g.id, { kind: 'status' });
    expect(await screen.findByRole('button', { name: 'Save conflict, resolve' })).toBeInTheDocument();
  });

  it("never shows another game's sync", async () => {
    const seen: (string | undefined)[] = [];
    const Probe = ({ id }: { id: string }) => { const p = useCloudProgress({ id } as Game); seen.push(p && `${id}:${p.done}`); return null; };
    const { rerender } = render(<Probe id="a" />);
    emitCloud('a', { kind: 'progress', phase: 'download', done: 3, total: 12 });
    rerender(<Probe id="b" />);
    expect(seen).toContain('a:3');
    expect(seen).not.toContain('b:3');
    // It ended while another game was on the page: coming back shows nothing.
    emitCloud('a', { kind: 'status' });
    seen.length = 0;
    rerender(<Probe id="a" />);
    expect(seen).not.toContain('a:3');
  });

  it('drops the sync line when the core frees the game after its last event', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      cloudState.busy = 'push';
      page(game());
      expect(await screen.findByText('Syncing saves')).toBeInTheDocument();
      cloudState.busy = '';
      await act(() => vi.advanceTimersByTimeAsync(2100));
      expect(screen.queryByText('Syncing saves')).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it('lists finished runs only, and calls a short one ended', async () => {
    const g = game();
    const row = (id: number, phase: 'started' | 'ended' | 'failed', minutes: number, ageDays = 0) =>
      ({ id, ts: Date.now() - ageDays * 86_400_000, type: 'session' as const, game: g.id, detail: '', session: { phase, minutes } });
    // Six newer rows used to push older runs out of the tab.
    const installs = Array.from({ length: 6 }, (_, i) => ({ id: 100 + i, ts: Date.now(), type: 'download' as const, game: g.id, detail: '' }));
    const neverStarted = { id: 5, ts: Date.now(), type: 'session' as const, game: g.id, detail: 'failed to launch' };
    page(g, { activity: [neverStarted, ...installs, row(1, 'ended', 0), row(2, 'started', 0), row(3, 'failed', 90), row(4, 'ended', 30, 20)] });
    fireEvent.click(await screen.findByRole('tab', { name: /Activity.*2/ }));
    expect(screen.getAllByText('Ended')).toHaveLength(1);
    expect(screen.getAllByText('Crashed')).toHaveLength(1);
    expect(screen.getByText('2 sessions in the last two weeks, 1 h 30 min in all.')).toBeInTheDocument();
  });

  it('tabs carry counts: achievements, activity, saves, compat', async () => {
    const g = game();
    render(
      <GamePage
        game={g}
        plugin={plugin()}
        runners={base.runners as never}
        activity={[{ id: 1, ts: Date.now(), type: 'session', game: g.id, detail: 'played', session: { phase: 'ended', minutes: 5 } }]}
        {...base}
        collections={[]}
        onManageCollections={() => {}}
      />,
    );
    const tablist = await screen.findByRole('tablist', { name: 'Game page' });
    expect(within(tablist).getByRole('tab', { name: /Activity.*1/ })).toBeInTheDocument();
    expect(within(tablist).getByRole('tab', { name: /Saves/ })).toBeInTheDocument();
    expect(within(tablist).getByRole('tab', { name: /Compatibility/ })).toBeInTheDocument();
  });

  it('store side: Pictures, You facts, Details headings all render', async () => {
    page(game());
    expect(await screen.findByText('Pictures')).toBeInTheDocument();
    // The You block carries no heading of its own (the lab's YouPanel): the
    // facts, Status row, notes and collections read as one block.
    expect(screen.getByText('Last played')).toBeInTheDocument();
    expect(screen.getByText('Details')).toBeInTheDocument();
  });
});

describe('/22 drawer category mapping (issue #137)', () => {
  it('routes every game-settings tab into the drawer, defaulting to compat', () => {
    expect(atlasCategoryForTab('versions')).toBe('versions');
    expect(atlasCategoryForTab('options')).toBe('options');
    expect(atlasCategoryForTab('plugin')).toBe('plugin');
    expect(atlasCategoryForTab('tweaks')).toBe('fixes');
    expect(atlasCategoryForTab('customization')).toBe('customization');
    expect(atlasCategoryForTab('maintenance')).toBe('maintenance');
    expect(atlasCategoryForTab('cloud')).toBe('saves');
    expect(atlasCategoryForTab(undefined)).toBe('compat');
    expect(atlasCategoryForTab(null)).toBe('compat');
  });

  it('groups Everyday, Advanced and Game in drawer order', () => {
    const groups = atlasGroups(['general', 'cloud', 'versions', 'options', 'plugin', 'tweaks', 'customization', 'maintenance'] as never);
    expect(groups.map((g) => g.level)).toEqual(['everyday', 'advanced', 'game']);
    expect(groups[2].cats).toEqual(['versions', 'options', 'plugin', 'customization', 'maintenance']);
  });
});
