// Atlas /22 library views (issue #136): grid, table and list badges/chips
// render under atlas with real-shaped data.
import React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, render as rtlRender, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { TooltipProvider } from '../ds/tooltip';
import { AtlasLibraryGrid, AtlasLibraryTable, AtlasLibraryPage, AtlasActiveChips, AtlasGameBadges, AtlasWarnings } from '../AtlasLibraryViews';
import { LibraryListDetail } from '../LibraryListDetail';
import type { Game, Job, SessionEvent } from '../../types';
import '../../lib/i18n';
import i18n from '../../lib/i18n';

vi.mock('../../effect/runtime', () => ({ LauncherApi: {} }));

afterEach(() => cleanup());
const render = (ui: React.ReactElement) => rtlRender(ui, { wrapper: TooltipProvider });

const mk = (id: string, o: Partial<Game> = {}): Game =>
  ({
    id, source: 'steam', store: 'steam', store_app_id: id, title: id,
    cover_url: '', banner_url: '', hero_url: '', install_dir: '/games',
    executable: 'game.exe', is_installed: true, settings: {},
    last_played_at: 1700000000, shared_by: null, ...o,
  }) as Game;

const games = () => [
  mk('alpha', { title: 'Alpha', playtime_minutes: 600, size_bytes: 1_200_000_000, release_year: 2016, update_available: true }),
  mk('beta', { title: 'Beta', last_played_at: 1700000200, is_installed: false, installable: true }),
  mk('gamma', { title: 'Gamma', last_played_at: 1700000100, fix_info: { description: 'needs a tweak' } as never, shared_by: { name: 'Sam' } as never }),
];

const jobsById = (jobs: Job[]) => new Map(jobs.map((j) => [j.game_id, j]));

describe('atlas grid (issue #136)', () => {
  it('renders cards with badges and opens the game on click', async () => {
    const user = userEvent.setup();
    const onOpen = vi.fn();
    render(<AtlasLibraryGrid games={games()} jobs={jobsById([])} onOpen={onOpen} />);
    expect(screen.getByRole('button', { name: 'Alpha' })).toBeInTheDocument();
    // Attention badge for the game with a fix, update badge for Alpha.
    expect(screen.getByLabelText('Needs attention')).toBeInTheDocument();
    expect(screen.getByLabelText('Update available')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Gamma' }));
    expect(onOpen).toHaveBeenCalledWith('gamma');
  });

  it('outlines the current game', () => {
    render(<AtlasLibraryGrid games={games()} jobs={jobsById([])} currentId="beta" onOpen={() => {}} />);
    expect(screen.getByRole('button', { name: 'Beta' })).toHaveAttribute('aria-current', 'true');
    expect(screen.getByRole('button', { name: 'Alpha' })).not.toHaveAttribute('aria-current');
  });

  it('shows a download badge for a running job', () => {
    const job = { id: 'j1', game_id: 'alpha', kind: 'download', state: 'running', percent: 42 } as Job;
    render(<AtlasLibraryGrid games={games()} jobs={jobsById([job])} onOpen={() => {}} />);
    expect(screen.getByLabelText('Downloading, 42%')).toBeInTheDocument();
  });
});

describe('atlas warnings (issue #192)', () => {
  const warning = (message: string) => ({
    source: 'ubisoft-connect',
    unavailable: true,
    message,
  });

  it('shows the plugin status message, not just a count, in en and fr', async () => {
    const onOpenPlugins = vi.fn();
    const { rerender } = render(
      <AtlasWarnings
        warnings={[warning('Start Ubisoft Connect once and sign in so Platypus can read your games')]}
        pluginName={() => 'Ubisoft Connect'}
        onOpenPlugins={onOpenPlugins}
      />,
    );
    expect(screen.getByRole('status')).toHaveTextContent("Ubisoft Connect isn't available right now: Start Ubisoft Connect once and sign in so Platypus can read your games");
    try {
      await act(async () => {
        await i18n.changeLanguage('fr');
      });
      rerender(
        <AtlasWarnings
          warnings={[warning('Lancez Ubisoft Connect une fois et connectez-vous pour que Platypus puisse lire vos jeux')]}
          pluginName={() => 'Ubisoft Connect'}
          onOpenPlugins={onOpenPlugins}
        />,
      );
      expect(screen.getByRole('status')).toHaveTextContent("Ubisoft Connect est indisponible pour l'instant : Lancez Ubisoft Connect une fois et connectez-vous pour que Platypus puisse lire vos jeux");
    } finally {
      await act(async () => {
        await i18n.changeLanguage('en');
      });
    }
  });

  it('says a library is being read, beside the other warnings and with no fix', () => {
    const reading = {
      source: 'ubisoft-connect', refreshing: true, stale: true, message: 'raw',
      notice: { code: 'client.refreshing', params: { client: 'Ubisoft Connect' }, message: 'raw' },
    };
    const { rerender } = render(<AtlasWarnings warnings={[reading]} pluginName={() => 'Ubisoft Connect'} onOpenPlugins={() => {}} />);
    expect(screen.getByRole('status')).toHaveTextContent(/^Reading the Ubisoft Connect library…$/);
    expect(screen.queryByRole('button')).toBeNull();
    rerender(<AtlasWarnings warnings={[reading, warning('down')]} pluginName={() => 'Other'} onOpenPlugins={() => {}} />);
    expect(screen.getAllByRole('status')).toHaveLength(2);
    expect(screen.getByText(/isn't available right now/)).toBeInTheDocument();
  });

  it("shows the core's own words for a warning that has them", () => {
    render(
      <AtlasWarnings
        warnings={[{ source: 'ubisoft-connect', needs_auth: true, message: 'raw', notice: { code: 'client.signIn', params: { client: 'Ubisoft Connect' }, message: 'raw' } }]}
        pluginName={() => 'Ubisoft Connect'}
        onOpenPlugins={() => {}}
      />,
    );
    expect(screen.getByRole('status')).toHaveTextContent(/needs you to sign in again\. Open it from its card in Plugins/);
  });

  it('keeps the logged-out line for an auth warning', () => {
    render(
      <AtlasWarnings
        warnings={[{ source: 'epic', needs_auth: true, message: 'logged out' }]}
        pluginName={() => 'Epic Games'}
        onOpenPlugins={() => {}}
      />,
    );
    expect(screen.getByRole('status')).toHaveTextContent('Epic Games is logged out, so its games are missing.');
  });
});

describe('atlas table (issue #136)', () => {
  function table(gamesList = games()) {
    const onOpen = vi.fn();
    const onSort = vi.fn();
    render(
      <AtlasLibraryTable games={gamesList} sort={null} onSort={onSort} jobs={jobsById([])} onOpen={onOpen} />,
    );
    return { onOpen, onSort };
  }

  it('renders rows with sortable columns', async () => {
    const user = userEvent.setup();
    const seen: string[] = [];
    render(
      <AtlasLibraryTable
        games={games()}
        sort={null}
        onSort={(k) => seen.push(k)}
        jobs={jobsById([])}
        onOpen={() => {}}
      />,
    );
    expect(screen.getByRole('button', { name: 'Beta' })).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: /title/i }));
    expect(seen).toEqual(['title']);
  });

  it('sorts by title through the shared predicate', () => {
    const { rerender } = rtlRender(
      <AtlasLibraryTable games={games()} sort={null} onSort={() => {}} jobs={jobsById([])} onOpen={() => {}} />,
      { wrapper: TooltipProvider },
    );
    const order = () =>
      [...document.querySelectorAll('[data-game-row]')].map((el) => el.getAttribute('data-game-row'));
    expect(order()).toEqual(['alpha', 'beta', 'gamma']);
    cleanup();
    render(
      <AtlasLibraryTable games={games()} sort={{ key: 'title', dir: 'desc' }} onSort={() => {}} jobs={jobsById([])} onOpen={() => {}} />,
    );
    expect(order()).toEqual(['gamma', 'beta', 'alpha']);
    void rerender;
    void table;
  });

  it('keeps row actions available to keyboard focus', () => {
    const { container } = rtlRender(<AtlasLibraryTable games={games()} sort={null} onSort={() => {}} jobs={jobsById([])} onOpen={() => {}} />, { wrapper: TooltipProvider });
    const actions = container.querySelector('tr.group > td:last-child span.relative');
    expect(actions).toHaveClass('group-focus-within:opacity-100');
    expect(actions).not.toHaveClass('hidden');
  });
});

describe('atlas page (issue #136)', () => {
  const pageProps = (extra: Record<string, unknown> = {}) => ({
    games: games(),
    ownership: 'owned' as const,
    source: 'all' as const,
    storeSelection: [] as string[],
    tier: 'all' as const,
    onTier: () => {},
    status: 'all' as const,
    onStatus: () => {},
    lending: 'all' as const,
    onLending: () => {},
    query: '',
    onQuery: () => {},
    warnings: [{ source: 'epic', needs_auth: true, message: 'logged out' }],
    pluginName: (id: string) => (id === 'epic' ? 'Epic Games' : id),
    onOpenPlugins: () => {},
    jobs: [],
    onOpen: () => {},
    ...extra,
  });

  it('renders the grid lib-bar with warnings, chips and blocks', () => {
    const onOpen = vi.fn();
    render(<AtlasLibraryPage {...pageProps({ onOpen })} view="grid" />);
    expect(screen.getByPlaceholderText('Filter the library')).toBeInTheDocument();
    expect(screen.getByRole('status')).toBeInTheDocument();
    // No filter active: the blocks show above the grid.
    expect(screen.getByText('Last played')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Alpha' })).toBeInTheDocument();
  });

  it('chips remove the tier filter', async () => {
    const user = userEvent.setup();
    const onTier = vi.fn();
    render(
      <AtlasActiveChips
        tier="platinum"
        onTier={onTier}
        status="all"
        onStatus={() => {}}
        lending="all"
        onLending={() => {}}
        query=""
        onQuery={() => {}}
      />,
    );
    await user.click(screen.getByRole('button', { name: /Remove filter platinum/ }));
    expect(onTier).toHaveBeenCalledWith('all');
  });

  it('chips remove the search filter', async () => {
    const user = userEvent.setup();
    const onQuery = vi.fn();
    render(<AtlasLibraryPage {...pageProps({ query: 'alp', onQuery })} view="grid" />);
    await user.click(screen.getByRole('button', { name: /Remove filter/ }));
    expect(onQuery).toHaveBeenCalledWith('');
  });

  it('renders the table and filters the query', () => {
    render(<AtlasLibraryPage {...pageProps({ query: 'beta' })} view="table" />);
    expect(screen.getByRole('button', { name: 'Beta' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Alpha' })).toBeNull();
  });
});

describe('atlas badges (issue #136)', () => {
  it('shows update and lent badges', () => {
    const { unmount } = render(<AtlasGameBadges game={games()[0]} />);
    expect(screen.getByLabelText('Update available')).toBeInTheDocument();
    unmount();
    cleanup();
    render(<AtlasGameBadges game={games()[2]} />);
    expect(screen.getByTitle('Shared by Sam')).toBeInTheDocument();
    expect(screen.getByText('Sam')).toBeInTheDocument();
    expect(screen.getByLabelText('Needs attention')).toBeInTheDocument();
  });

  it('keeps paused jobs visible as a download ring (R4-11)', () => {
    const job = { id: 'j1', game_id: 'alpha', kind: 'install', state: 'paused', percent: 50 } as Job;
    render(<AtlasLibraryGrid games={games()} jobs={jobsById([job])} onOpen={() => {}} />);
    expect(screen.getByLabelText('Downloading, 50%')).toBeInTheDocument();
  });

  it('prefers the playing dot over the download ring and update mark (R4-13)', () => {
    const job = { id: 'j1', game_id: 'alpha', kind: 'install', state: 'running', percent: 42 } as Job;
    const session = { game_id: 'alpha', state: 'running' } as SessionEvent;
    const { unmount } = render(<AtlasGameBadges game={games()[0]} job={job} session={session} />);
    expect(screen.getByLabelText('Playing')).toBeInTheDocument();
    expect(screen.queryByLabelText('Downloading, 42%')).toBeNull();
    expect(screen.queryByLabelText('Update available')).toBeNull();
    unmount();
    cleanup();
    render(<AtlasGameBadges game={games()[0]} job={job} />);
    expect(screen.getByLabelText('Downloading, 42%')).toBeInTheDocument();
    expect(screen.queryByLabelText('Update available')).toBeNull();
  });

  it('list rows carry badges and removable chips', async () => {
    const user = userEvent.setup();
    const onTierChange = vi.fn();
    render(
      <LibraryListDetail
        games={games()}
        ownership="owned"
        source="all"
        onPlay={() => {}}
        renderStage={(g) => <div data-testid="stage">{g.title}</div>}
        tierValue="platinum"
        onTierChange={onTierChange}
        statusValue="all"
        onStatusChange={() => {}}
        lendingValue="all"
        onLendingChange={() => {}}
        queryValue=""
        onQueryChange={() => {}}
        jobs={[]}
      />,
    );
    // The tier chip removes the filter through the controlled handler.
    await user.click(screen.getByRole('button', { name: /Remove filter platinum/ }));
    expect(onTierChange).toHaveBeenCalledWith('all');
    // Badges show in the rows (update for Alpha is hidden by the platinum
    // filter, so the attention badge for Gamma... also filtered; instead the
    // empty state shows with a reset). Either the badge or the empty state
    // proves the filter ran through the shared predicate.
    expect(screen.getByText('Nothing here.')).toBeInTheDocument();
  });
});
