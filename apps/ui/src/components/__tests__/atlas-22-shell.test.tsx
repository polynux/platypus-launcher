// The /22 shell (issue #135): top bar, library bar, banners, status footer
// and friends side panel. One test per control: each renders under atlas and
// calls the right handler; the panel toggles with Escape; the view switch
// persists like the classic library mode.
import React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render as rtlRender, screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Effect } from 'effect';
import * as matchers from 'vitest-axe/matchers';
import 'vitest-axe/extend-expect';
import { Shell } from '../Shell';
// Static, not `await import()` inside a test (issue #167): the whole-App module
// graph is a large cost under load, and an in-test import is billed to the 5 s
// test budget, where it timed out in full runs. Loaded with the other App tests
// instead, before any test starts.
import { App } from '../../App';
import { TooltipProvider } from '../ds/tooltip';
import i18n from '../../lib/i18n';
import type { Game, StorePlugin } from '../../types';

const shellState = vi.hoisted(() => ({ navigation: 'sourcebar' }));
const toneSpy = vi.hoisted(() => vi.fn());
vi.mock('../../lib/theme', async (importOriginal) => {
  const mod = await importOriginal<typeof import('../../lib/theme')>();
  return {
    ...mod,
    useVariant: (axis: string) => {
      if (axis === 'shell.navigation') return shellState.navigation;
      if (axis === 'library.presentation') return 'list-detail';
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
      return 'page';
    },
    useThemeLayout: () => null,
    loadTheme: () => Promise.resolve(),
  };
});

vi.mock('../../lib/gameTone', async (importOriginal) => {
  const mod = await importOriginal<typeof import('../../lib/gameTone')>();
  return {
    ...mod,
    useGameTone: (url?: string | null, active?: boolean) => {
      toneSpy(url, active);
    },
  };
});

expect.extend(matchers);
afterEach(() => { cleanup(); shellState.navigation = 'sourcebar'; toneSpy.mockClear(); window.localStorage.setItem('platypus.atlas.view', 'list'); });

const render = (ui: React.ReactElement) => rtlRender(ui, { wrapper: TooltipProvider });
const storePlugin = (id: string, status = 'ready') => ({ id, name: id, store: id, status, declared: ['library'] }) as StorePlugin;

const baseProps = {
  onNavigate: () => {},
  onSettingsOpen: () => {},
  search: '',
  onSearch: () => {},
  storeCounts: {},
  onPickSource: () => {},
  sourceLogos: {},
  gameCount: 3,
  loading: false,
  downloadCount: 0,
  authNeeded: false,
  fixCount: 0,
  runnerCount: 0,
  lastScan: null,
  sessions: [],
  onStop: () => {},
  friends: [],
  friendLabels: {},
  onOpenFriends: () => {},
  canRedeem: false,
  onRedeem: () => {},
  friendsUnread: 0,
  stores: [],
  activeStore: null,
  onOpenStore: () => {},
  collections: [],
  collectionCounts: {},
  onOpenCollection: () => {},
  onManageCollections: () => {},
  ownership: 'installed' as const,
  onOwnership: () => {},
  ownedCount: 10,
  storeSelection: [] as string[],
  onSelectStores: () => {},
  jobs: [],
  sessionStartedAt: {},
};

describe('/22 library bar controls (issue #135)', () => {
  it('switches ownership through All/Installed and clears the store selection', async () => {
    const user = userEvent.setup();
    const owned: string[] = [];
    const selected: string[][] = [];
    render(
      <Shell
        {...baseProps}
        view={{ name: 'library' }}
        onOwnership={(o) => owned.push(o)}
        onSelectStores={(s) => selected.push([...s])}
      />
    );
    await user.click(screen.getByRole('button', { name: /All games/ }));
    expect(owned).toEqual(['owned']);
    expect(selected).toEqual([[]]);
  });

  it('Every store clears a store selection', async () => {
    const user = userEvent.setup();
    const selected: string[][] = [];
    render(
      <Shell
        {...baseProps}
        view={{ name: 'library' }}
        storeCounts={{ steam: 4 }}
        storeSelection={['steam']}
        onSelectStores={(s) => selected.push([...s])}
      />
    );
    await user.click(screen.getByRole('button', { name: 'Every store' }));
    expect(selected).toEqual([[]]);
  });

  it('dots a store tab when its plugin needs attention', () => {
    render(
      <Shell
        {...baseProps}
        view={{ name: 'library' }}
        storeCounts={{ steam: 4 }}
        plugins={[storePlugin('steam', 'changed'), storePlugin('gog')]}
      />
    );
    expect(screen.getByRole('button', { name: /Steam/ }).querySelector('[aria-label="needs attention"]')).toBeTruthy();
    expect(screen.getByRole('button', { name: /GOG/ }).querySelector('[aria-label="needs attention"]')).toBeNull();
  });

  // The names and counts of the store tabs, in order.
  const storeTabs = () => {
    const strip = screen.getByRole('button', { name: 'Every store' }).parentElement!;
    return [...strip.querySelectorAll('button[title]')].map((b) => [...b.childNodes].slice(1).map((n) => n.textContent).join('')); // past the logo
  };

  it('lists every enabled store, known storefronts first, then stores with games, then sideloaded', () => {
    render(
      <Shell
        {...baseProps}
        view={{ name: 'library' }}
        storeCounts={{ custom: 2, itch: 1, steam: 4 }}
        plugins={[
          storePlugin('ubisoft'),
          storePlugin('epic'),
          { ...storePlugin('steam'), id: 'steam-standalone' },
          storePlugin('steam'),
          storePlugin('gog', 'disabled'), // turned off
          storePlugin('amazon', 'unapproved'), // never turned on
          { ...storePlugin('compat'), store: '', declared: ['compat-facts'] }, // not a store
        ]}
      />
    );
    expect(storeTabs()).toEqual(['Steam4', 'Epic0', 'Ubisoft0', 'Itch1', 'Sideloaded2']);
  });

  it('counts what the ownership switch shows', () => {
    const props = {
      ...baseProps,
      view: { name: 'library' as const },
      storeCounts: { steam: 24 },
      ownedStoreCounts: { steam: 1037, gog: 3 },
      plugins: [storePlugin('steam')],
    };
    const { rerender } = render(<Shell {...props} ownership="owned" />);
    expect(storeTabs()).toEqual(['Steam1037', 'GOG3']);
    rerender(<Shell {...props} ownership="installed" />);
    expect(storeTabs()).toEqual(['Steam24', 'GOG0']);
  });

  it('scrolls the store tabs sideways only, with room for the active underline', () => {
    render(<Shell {...baseProps} view={{ name: 'library' }} plugins={[storePlugin('steam')]} />);
    const strip = screen.getByRole('button', { name: 'Every store' }).parentElement!;
    // jsdom has no layout: the row takes the bar's whole height (borders
    // included, which the underline covers) and clips what is past it.
    expect(strip).toHaveClass('overflow-x-auto', 'overflow-y-hidden', 'self-stretch', '-my-px');
  });

  it('leaves the store tabs the room of the Collections and Filters labels on a narrow window', () => {
    render(
      <Shell
        {...baseProps}
        view={{ name: 'library', collection: 'c1' }}
        collections={[{ id: 'c1', name: 'Couch co-op' }] as never}
      />
    );
    // jsdom has no layout: the label shows from the wide breakpoint up, and
    // the button keeps its name and tooltip without it.
    for (const [name, label] of [['Couch co-op', 'Couch co-op'], ['Library filters', 'Filters']]) {
      const button = screen.getByRole('button', { name });
      expect(button).toHaveAttribute('title', name);
      expect(button).toHaveAttribute('aria-label', name);
      expect(within(button).getByText(label)).toHaveClass('hidden', 'xl:inline');
    }
  });

  it('toggles Sideloaded when custom games exist', async () => {
    const user = userEvent.setup();
    const selected: string[][] = [];
    render(
      <Shell
        {...baseProps}
        view={{ name: 'library' }}
        storeCounts={{ custom: 2 }}
        storeSelection={[]}
        onSelectStores={(s) => selected.push([...s])}
      />
    );
    await user.click(screen.getByRole('button', { name: /Sideloaded/ }));
    expect(selected).toEqual([['custom']]);
  });

  it('opens the filters popover and writes through the tier', async () => {
    const user = userEvent.setup();
    const tiers: string[] = [];
    render(
      <Shell
        {...baseProps}
        view={{ name: 'library' }}
        tier="all"
        onTier={(v) => tiers.push(v)}
        statusFilter="all"
        onStatusFilter={() => {}}
      />
    );
    await user.click(screen.getByRole('button', { name: 'Library filters' }));
    expect(document.body.textContent).toContain('Runs on Linux');
    await user.click(screen.getByRole('checkbox', { name: 'Platinum on ProtonDB' }));
    expect(tiers).toEqual(['platinum']);
  });

  it('shows the lent row only when a family lends a game', async () => {
    const user = userEvent.setup();
    render(<Shell {...baseProps} view={{ name: 'library' }} hasBorrowed={false} />);
    await user.click(screen.getByRole('button', { name: 'Library filters' }));
    expect(screen.queryByRole('checkbox', { name: 'Lent to me' })).not.toBeInTheDocument();
    cleanup();
    render(<Shell {...baseProps} view={{ name: 'library' }} hasBorrowed lending="all" onLending={() => {}} />);
    await user.click(screen.getByRole('button', { name: 'Library filters' }));
    expect(screen.getByRole('checkbox', { name: 'Lent to me' })).toBeInTheDocument();
  });

  it('switches the library view through list, covers and table', async () => {
    const user = userEvent.setup();
    const seen: string[] = [];
    render(<Shell {...baseProps} view={{ name: 'library' }} atlasView="list" onAtlasView={(v) => seen.push(v)} />);
    expect(screen.getByRole('button', { name: 'List' })).toHaveAttribute('aria-pressed', 'true');
    await user.click(screen.getByRole('button', { name: 'Covers' }));
    await user.click(screen.getByRole('button', { name: 'Table' }));
    expect(seen).toEqual(['grid', 'table']);
  });

  it('marks the avatar active while the panel is open', () => {
    render(<Shell {...baseProps} view={{ name: 'library' }} friendsOpen friendsUnread={2} />);
    const avatar = screen.getByRole('button', { name: /Friends, 2 unread/ });
    expect(avatar).toHaveAttribute('aria-expanded', 'true');
  });
});

const h = vi.hoisted(() => ({ api: {} as Record<string, ReturnType<typeof vi.fn>> }));

vi.mock('../../effect/runtime', () => {
  const pick = (name: string) => h.api[name] ?? (() => Effect.succeed(null));
  return {
    LauncherApi: new Proxy({}, { get: (_t, name: string) => pick(name as string) }),
    onJobs: () => () => {},
    onLibrary: () => () => {},
    onLibraryPartial: () => () => {},
    onPlaytime: () => () => {}, onNotice: () => () => {},
    onActivity: () => () => {},
  onSession: () => () => {},
    onSocial: () => () => {},
    onChat: () => () => {},
    onCloud: () => () => {},
    onFamily: () => () => {},
  };
});

const ok = <T,>(v: T) => vi.fn(() => Effect.succeed(v));

const mkGame = (id: string, o: Partial<Game> = {}): Game =>
  ({
    id, source: 'steam', store: 'steam', store_app_id: id, title: id,
    cover_url: '', banner_url: '', hero_url: '', logo_url: '',
    install_dir: '/games', executable: 'game.exe', is_installed: true,
    settings: {}, last_played_at: 1700000000, shared_by: null,
    ...o,
  }) as Game;

function mockApp(games: Game[] = []) {
  for (const k of Object.keys(h.api)) delete h.api[k];
  Object.assign(h.api, {
    socialViews: ok([]),
    chatUnread: ok([]),
    chatAlerts: ok({}),
    getLibrary: ok({ games, warnings: [] }),
    getProtonVersions: ok([]),
    listPlugins: ok([]),
    getGameSettings: ok({}),
    getSessions: ok([]),
    getTweaks: ok([]),
    listCollections: ok([]),
    listJobs: ok([]),
    getLauncherSettings: ok(null),
  });
}

// These three mount the whole App — router, shell, every view — and switch
// views four or five times each, which is integration-test work: measured
// 2.3–5.3 s per test with 16 vitest workers on a loaded box (under 2 s idle),
// against the 5 s unit-test default (issue #167). The in-test
// `import('../../App')` that used to be billed to this budget is gone; what is
// left is the App's own render cost, so the budget matches it.
describe('/22 friends panel and banners in App (issue #135)', { timeout: 15_000 }, () => {
  it('limits game colour to the game page and Library list stage', async () => {
    const user = userEvent.setup();
    mockApp([mkGame('alpha', { title: 'Alpha' })]);
    render(<App />);
    await waitFor(() => expect(toneSpy).toHaveBeenLastCalledWith(undefined, false));
    await user.click(await screen.findByRole('button', { name: 'Library' }));
    await waitFor(() => expect(toneSpy).toHaveBeenLastCalledWith(undefined, true));
    await user.click(screen.getByRole('button', { name: 'Table' }));
    await waitFor(() => expect(toneSpy).toHaveBeenLastCalledWith(undefined, false));
  });

  it('toggles the side panel from the avatar and closes it with Escape', async () => {
    const user = userEvent.setup();
    mockApp([mkGame('alpha', { title: 'Alpha' })]);
    render(<App />);
    await user.click(await screen.findByRole('button', { name: 'Library' }));
    await screen.findByRole('button', { name: /Installed/ });
    expect(screen.queryByRole('complementary', { name: 'Friends' })).toBeNull();
    await user.click(screen.getByRole('button', { name: 'Friends' }));
    const panel = await screen.findByRole('complementary', { name: 'Friends' });
    expect(panel.textContent).toMatch(/Friends/);
    // No modal for Atlas: the dialog stays shut.
    expect(screen.queryByRole('dialog')).toBeNull();
    await user.keyboard('{Escape}');
    await waitFor(() => expect(screen.queryByRole('complementary', { name: 'Friends' })).toBeNull());
  });

  it('shows the Atlas grid under Atlas and keeps it across navigation', async () => {
    const user = userEvent.setup();
    mockApp([mkGame('alpha', { title: 'Alpha' }), mkGame('beta', { title: 'Beta' })]);
    render(<App />);
    await user.click(await screen.findByRole('button', { name: 'Library' }));
    await screen.findByRole('button', { name: /Installed/ });
    // List-detail first: the filter field, not the grid lib-bar.
    expect(screen.getByPlaceholderText('Filter')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Covers' }));
    // The Atlas grid lib-bar (issue #136), not the classic grid search.
    expect(await screen.findByPlaceholderText('Filter the library')).toBeInTheDocument();
    // The choice persists like the classic library mode.
    await user.click(screen.getByRole('button', { name: 'Home' }));
    await user.click(screen.getByRole('button', { name: 'Library' }));
    expect(screen.getByPlaceholderText('Filter the library')).toBeInTheDocument();
    await i18n.changeLanguage('en');
  });
});
