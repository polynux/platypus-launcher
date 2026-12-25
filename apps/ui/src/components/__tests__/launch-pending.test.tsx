// The core answers a launch only once the game's saves are downloaded, which
// can take minutes: the game page shows the launch as pending until then, and
// a second press starts nothing.
import { afterEach, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { Effect } from 'effect';

const h = vi.hoisted(() => ({ launches: [] as { id: string; answer: (msg: string) => void }[] }));

vi.mock('../../effect/runtime', () => {
  const mk = (id: string, title: string) => ({
    id, source: 'steam', store: 'steam', store_app_id: id, title, cover_url: '', banner_url: '', hero_url: '',
    install_dir: '/games', executable: 'game.exe', is_installed: true, settings: {}, last_played_at: 1700000000,
  });
  const answers: Record<string, unknown> = {
    getLibrary: { games: [mk('alpha', 'Alpha Quest')], warnings: [] },
    getProtonVersions: [], listPlugins: [], socialViews: [], getGameSettings: {}, getSessions: [], getTweaks: [],
    listCollections: [], chatUnread: [], listJobs: [], listSaveBackups: [], listActivity: [], getLauncherSettings: null,
  };
  const launchGame = (g: { id: string }) =>
    Effect.promise(() => new Promise<string>((answer) => { h.launches.push({ id: g.id, answer }); }));
  const none = () => () => {};
  return {
    LauncherApi: new Proxy({}, {
      get: (_t, k: string) => (k === 'launchGame' ? launchGame : () => Effect.succeed(answers[k])),
    }),
    onJobs: none, onLibrary: none, onLibraryPartial: none, onPlaytime: none, onActivity: none, onSession: none,
    onSocial: none, onChat: none, onCloud: none, onFamily: none, onAuth: none,
  };
});

import { App } from '../../App';

afterEach(() => { cleanup(); window.location.hash = ''; });

it('shows a launch as pending until the core answers, and ignores a second press', async () => {
  window.location.hash = '#/game/alpha';
  render(<App />);
  fireEvent.click(await screen.findByRole('button', { name: 'Play' }, { timeout: 5000 }));
  const pending = await screen.findByRole('button', { name: /Launching/ });
  expect(pending).toBeDisabled();
  fireEvent.click(pending);
  await waitFor(() => expect(h.launches.map((l) => l.id)).toEqual(['alpha']));
  await act(async () => h.launches[0].answer('Started'));
  expect(await screen.findByRole('button', { name: 'Play' })).toBeEnabled();
});
