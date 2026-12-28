// The core answers a launch only once the game's saves are downloaded, which
// can take minutes: the game page shows the launch as pending until then, and
// a second press starts nothing.
import { afterEach, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { Effect } from 'effect';
import type { Notice } from '../../types';

const h = vi.hoisted(() => ({
  launches: [] as { id: string; answer: (n: Notice) => void }[],
  sessions: new Set<(e: object) => void>(),
  notice: (_: Notice) => {},
  queueNotice: { message: '' } as Notice,
  settings: null as object | null,
}));

vi.mock('../../effect/runtime', () => {
  const mk = (id: string, title: string) => ({
    id, source: 'steam', store: 'steam', store_app_id: id, title, cover_url: '', banner_url: '', hero_url: '',
    install_dir: '/games', executable: 'game.exe', is_installed: true, settings: {}, last_played_at: 1700000000,
  });
  const answers: Record<string, unknown> = {
    getLibrary: { games: [mk('alpha', 'Alpha Quest')], warnings: [] },
    getProtonVersions: [], listPlugins: [], socialViews: [], getGameSettings: {}, getSessions: [], getTweaks: [],
    listCollections: [], chatUnread: [], listJobs: [], listSaveBackups: [], listActivity: [], getLauncherSettings: null,
    getLaunchChoices: { choices: [], pick: { kind: 'ask' } },
  };
  const launchGame = (g: { id: string }) =>
    Effect.promise(() => new Promise<Notice>((answer) => { h.launches.push({ id: g.id, answer }); }));
  const none = () => () => {};
  return {
    LauncherApi: new Proxy({}, {
      get: (_t, k: string) => (k === 'launchGame' ? launchGame : k === 'queueNotice' ? () => Effect.succeed(h.queueNotice) : k === 'getLauncherSettings' ? () => Effect.succeed(h.settings) : () => Effect.succeed(answers[k])),
    }),
    onJobs: none, onLibrary: none, onLibraryPartial: none, onPlaytime: none, onNotice: (cb: (n: Notice) => void) => { h.notice = cb; return () => {}; }, onActivity: none,
    onSession: (cb: (e: object) => void) => { h.sessions.add(cb); return () => h.sessions.delete(cb); },
    onSocial: none, onChat: none, onCloud: none, onFamily: none, onAuth: none,
  };
});

vi.mock('../../lib/theme', async (importOriginal) => {
  const mod = await importOriginal<typeof import('../../lib/theme')>();
  return { ...mod, useVariant: (axis: string) => (axis === 'game.structure' ? 'tabs' : mod.useVariant(axis as never)) };
});

import { App } from '../../App';
import i18n from '../../lib/i18n';

afterEach(() => {
  cleanup();
  window.location.hash = '';
  h.queueNotice = { message: '' };
  h.settings = null;
});

it('shows a launch as pending until the core answers, and ignores a second press', async () => {
  window.location.hash = '#/game/alpha';
  render(<App />);
  fireEvent.click(await screen.findByRole('button', { name: 'Play' }, { timeout: 5000 }));
  const pending = await screen.findByRole('button', { name: /Launching/ });
  expect(pending).toBeDisabled();
  fireEvent.click(pending);
  await waitFor(() => expect(h.launches.map((l) => l.id)).toEqual(['alpha']));
  // The core's coded notice is what the toast says, not its English text.
  await act(async () => h.launches[0].answer({ message: 'core text', code: 'launch.started', params: { title: 'Alpha Quest', pid: '42' } }));
  expect(await screen.findByRole('button', { name: 'Play' })).toBeEnabled();
  expect(await screen.findByText('Started Alpha Quest (PID 42)')).toBeInTheDocument();
});

it('counts a crash as a session, but not a launch that failed or was stopped before the game ran', async () => {
  window.location.hash = '#/game/alpha';
  render(<App />);
  await screen.findByRole('button', { name: 'Play' }, { timeout: 5000 });
  const session = (state: string) => act(() => h.sessions.forEach((cb) => cb({ game_id: 'alpha', state, message: 'x' })));
  session('starting');
  session('failed');
  session('starting');
  session('stopped');
  expect(screen.getByRole('tab', { name: /Activity.*0/ })).toBeInTheDocument();
  session('running');
  session('failed');
  expect(await screen.findByRole('tab', { name: /Activity.*1/ })).toBeInTheDocument();
});

it('shows a notice of the core as an error, in the UI language', async () => {
  render(<App />);
  await act(async () => h.notice({ message: 'core text', code: 'jobs.unsaved', params: { error: 'no space left on device' } }));
  const text = await screen.findByText('The download queue couldn\'t be saved, so it may be lost when Platypus closes: no space left on device');
  expect(text.closest('[role="alert"]')).not.toBeNull();
});

it('says a queue problem from before the window opened once, in the user\'s language', async () => {
  h.queueNotice = { message: 'core text', code: 'jobs.unsaved', params: { error: 'read-only file system', failure: '1' } };
  h.settings = { language: 'fr' };
  render(<App />);
  expect(await screen.findByText(/risque d'être perdue à la fermeture de Platypus : read-only file system/)).toBeInTheDocument();
  // Neither its own event nor another language says it again.
  await act(async () => { h.notice(h.queueNotice); await i18n.changeLanguage('en'); });
  expect(screen.getAllByText(/read-only file system/)).toHaveLength(1);
  // The next failure is said.
  await act(async () => h.notice({ ...h.queueNotice, params: { error: 'no space left on device', failure: '2' } }));
  expect(screen.getByText(/no space left on device/)).toBeInTheDocument();
  // One from before it that arrives late isn't.
  await act(async () => h.notice({ ...h.queueNotice, params: { error: 'an older reason', failure: '1' } }));
  expect(screen.queryByText(/an older reason/)).toBeNull();
});