import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { Effect } from 'effect';
import i18n from '../../lib/i18n';

// What the app says about finished jobs (deep review F9): the Activity page
// shows the saved feed, and each kind of job has its own toast.
const h = vi.hoisted(() => ({
  api: {} as Record<string, unknown>,
  jobs: undefined as undefined | ((list: unknown[]) => void),
  toasts: [] as string[],
}));

vi.mock('../../effect/runtime', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../effect/runtime')>()),
  LauncherApi: new Proxy({}, { get: (_t, name: string) => h.api[name] ?? (() => Effect.succeed(null)) }),
  onJobs: (f: (list: unknown[]) => void) => { h.jobs = f; return () => {}; },
}));
vi.mock('../../lib/notify', () => ({
  notify: { error: () => {}, info: () => {}, success: (m: string) => { h.toasts.push(m); } },
}));

import { App } from '../../App';
import { applyTheme } from '../../lib/theme';
import { DEFAULT_THEME } from '../../gen/defaultTheme';

const ok = <T,>(v: T) => () => Effect.succeed(v);
const game = {
  id: 'g1', source: 'steam', store: 'steam', store_app_id: '10', title: 'Test Game',
  cover_url: '', banner_url: '', install_dir: '/g', executable: '', is_installed: true, settings: {},
};

beforeEach(() => {
  h.toasts.length = 0;
  h.api = {
    socialViews: ok([]), chatUnread: ok([]), chatAlerts: ok({}),
    getLibrary: ok({ games: [game], warnings: [] }),
    getProtonVersions: ok([]), listPlugins: ok([]), getGameSettings: ok({}), getSessions: ok([]),
    getTweaks: ok([]), listJobs: ok([]),
    listActivity: ok([{ id: 1, ts: Date.now() - 86_400_000, kind: 'install', game_id: 'gone', text_key: 'activity:log.jobDone', args: { title: 'Yesterday Game', store: 'gog' } }]),
  };
});
afterEach(async () => {
  window.location.hash = '';
  await i18n.changeLanguage('en');
});

const finish = async (kind: string, extra: Record<string, unknown> = {}) => {
  const job = { id: kind, kind, game_id: 'g1', title: 'Test Game', source: 'steam', percent: 1, ...extra };
  await act(async () => { h.jobs?.([{ ...job, state: 'running' }]); });
  await act(async () => { h.jobs?.([{ ...job, state: 'done' }]); });
};

describe('finished jobs', () => {
  it('shows the saved feed on the Activity page', async () => {
    window.location.hash = '#/activity';
    render(<App />);
    await waitFor(() => expect(screen.getByText(/Yesterday Game/)).toBeInTheDocument(), { timeout: 5000 });
  });

  it.each([
    ['en', ['Moved Test Game', 'Verified Test Game', 'Removed Test Game', 'Installed Test Game', 'Set up Test Game', 'Synced the Workshop items of Test Game', 'Uninstalled Test Game']],
    ['fr', ['Test Game déplacé', 'Test Game vérifié', 'Test Game retiré', 'Test Game installé', 'Test Game configuré', 'Objets du Workshop de Test Game synchronisés', 'Test Game désinstallé']],
  ])('names what each job did (%s)', async (lang, want) => {
    render(<App />);
    await waitFor(() => expect(screen.getAllByText('Test Game').length).toBeGreaterThan(0), { timeout: 5000 });
    // After the startup, which applies the launcher's own language setting.
    await act(async () => { await i18n.changeLanguage(lang); });
    for (const kind of ['move', 'verify', 'remove', 'runner-install', 'client-setup', 'workshop', 'uninstall']) await finish(kind);
    expect(h.toasts).toEqual(want);
  });

  // A repair is a verify job with `repair` set (issue #240).
  it.each([
    ['en', ['Repaired Test Game', 'Verified Test Game']],
    ['fr', ['Test Game réparé', 'Test Game vérifié']],
  ])('tells a repair from a check (%s)', async (lang, want) => {
    render(<App />);
    await waitFor(() => expect(screen.getAllByText('Test Game').length).toBeGreaterThan(0), { timeout: 5000 });
    await act(async () => { await i18n.changeLanguage(lang); });
    await finish('verify', { id: 'repair', repair: true });
    await finish('verify');
    expect(h.toasts).toEqual(want);
  });
});

describe('the Downloads page', () => {
  // One core call each: the core pauses queued downloads before the running
  // one, so the next download never starts in between.
  it('pauses and resumes every download with one call', async () => {
    const pauseAllJobs = vi.fn(ok(undefined));
    const resumeAllJobs = vi.fn(ok(undefined));
    const pauseJob = vi.fn(ok(undefined));
    const resumeJob = vi.fn(ok(undefined));
    const job = (id: string, state: string) => ({ id, state, kind: 'install', game_id: 'g1', title: 'Test Game', source: 'steam', percent: 1 });
    const listJobs = ok([job('a', 'running'), job('b', 'queued'), job('c', 'paused')]);
    Object.assign(h.api, { listJobs, pauseAllJobs, resumeAllJobs, pauseJob, resumeJob });
    applyTheme(DEFAULT_THEME);
    window.location.hash = '#/downloads';
    render(<App />);
    fireEvent.click(await screen.findByRole('button', { name: 'Pause all' }));
    expect(pauseAllJobs).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole('button', { name: 'Resume all' }));
    expect(resumeAllJobs).toHaveBeenCalledTimes(1);
    expect(pauseJob).not.toHaveBeenCalled();
    expect(resumeJob).not.toHaveBeenCalled();
  });
});
