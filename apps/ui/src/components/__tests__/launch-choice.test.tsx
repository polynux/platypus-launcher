// Launch choices (protocol 1.28): Play asks which entry to start when a game
// has several and none is remembered, and the game's settings change the pick.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Effect } from 'effect';
import type { Game, LaunchChoices, Notice } from '../../types';

const h = vi.hoisted(() => ({
  choices: { choices: [], pick: { kind: 'ask' } } as LaunchChoices,
  saveFails: '',
  api: { getLaunchChoices: vi.fn(), setLaunchPick: vi.fn(), launchGame: vi.fn(), launchGameAnyway: vi.fn() },
  cloud: new Set<(e: object) => void>(),
  settings: null as object | null,
}));

vi.mock('../../effect/runtime', () => {
  const game = {
    id: 'p.echo.renderers', source: 'echo', store: 'echo', store_app_id: 'renderers', title: 'Echo Renderers', cover_url: '', banner_url: '', hero_url: '',
    install_dir: '/games', executable: '', is_installed: true, settings: {}, last_played_at: 1700000000,
  };
  const answers: Record<string, unknown> = {
    getLibrary: { games: [game], warnings: [] },
    getProtonVersions: [], listPlugins: [], socialViews: [], getGameSettings: {}, getSessions: [], getTweaks: [],
    listCollections: [], chatUnread: [], listJobs: [], listSaveBackups: [], listActivity: [], queueNotice: { message: '' },
  };
  const none = () => () => {};
  return {
    LauncherApi: new Proxy({}, { get: (_t, k: string) => (h.api as Record<string, unknown>)[k] ?? (() => Effect.succeed(k === 'getLauncherSettings' ? h.settings : answers[k])) }),
    onJobs: none, onLibrary: none, onLibraryPartial: none, onPlaytime: none, onNotice: none, onActivity: none, onSession: none,
    onSocial: none, onChat: none, onFamily: none, onAuth: none,
    onCloud: (cb: (e: object) => void) => { h.cloud.add(cb); return () => h.cloud.delete(cb); },
  };
});

vi.mock('../../lib/theme', async (importOriginal) => {
  const mod = await importOriginal<typeof import('../../lib/theme')>();
  return { ...mod, useVariant: (axis: string) => (axis === 'game.structure' ? 'tabs' : mod.useVariant(axis as never)) };
});

import { App } from '../../App';
import i18n from '../../lib/i18n';
import { widgetOf } from '../../lib/spatialNav';
import { LaunchChoiceSelect, useLaunchChoices } from '../LaunchChoiceSelect';

const three = {
  choices: [
    { id: 'dx11', label: 'Echo Renderers', detail: 'DirectX 11' },
    { id: 'dx12', label: 'Echo Renderers (DX12)', detail: 'DirectX 12' },
    { id: 'vulkan', label: 'Echo Renderers (Vulkan)' },
  ],
  default: 'dx11',
};
const dx12 = { kind: 'entry', id: 'dx12' } as const;

beforeEach(() => {
  h.saveFails = '';
  h.settings = null;
  h.choices = { ...three, pick: { kind: 'ask' } };
  h.api.getLaunchChoices.mockImplementation(() => Effect.succeed(h.choices));
  h.api.setLaunchPick.mockImplementation(() => (h.saveFails ? Effect.fail(new Error(h.saveFails)) : Effect.void));
  h.api.launchGame.mockImplementation(() => Effect.succeed({ message: 'started' } as Notice));
  h.api.launchGameAnyway.mockImplementation(() => Effect.succeed({ message: 'started' } as Notice));
});
afterEach(async () => {
  cleanup();
  vi.clearAllMocks();
  window.location.hash = '';
  await act(() => i18n.changeLanguage('en'));
});

const launched = () => h.api.launchGame.mock.calls.map(([g]) => (g as Game).launch_pick);
const entry = (id: string) => ({ kind: 'entry', id });

async function pressPlay(name = 'Play') {
  window.location.hash = '#/game/p.echo.renderers';
  render(<App />);
  fireEvent.click(await screen.findByRole('button', { name }, { timeout: 5000 }));
}

describe('Play', () => {
  it('asks once, the store default first and picked, and remembers the pick', async () => {
    await pressPlay();
    const dialog = await screen.findByRole('dialog', { name: 'Which version do you want to launch?' });
    const entries = within(dialog).getAllByRole('radio');
    expect(entries.map((e) => e.textContent)).toEqual(['Echo RenderersDirectX 11Store default', 'Echo Renderers (DX12)DirectX 12', 'Echo Renderers (Vulkan)']);
    expect(entries[0]).toBeChecked();
    expect(entries[0]).toHaveFocus();
    expect(within(dialog).getByRole('checkbox', { name: /Remember my choice/ })).toBeChecked();
    expect(h.api.launchGame).not.toHaveBeenCalled();
    fireEvent.click(entries[1]);
    // Pressing the picked entry again keeps it: one is always picked.
    fireEvent.click(entries[1]);
    fireEvent.click(within(dialog).getByRole('button', { name: 'Launch' }));
    await waitFor(() => expect(launched()).toEqual([dx12]));
    expect(h.api.setLaunchPick.mock.calls).toEqual([['p.echo.renderers', dx12]]);
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  it('remembers the store default as such, not as the entry it is today', async () => {
    await pressPlay();
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Launch' }));
    await waitFor(() => expect(launched()).toEqual([entry('dx11')]));
    expect(h.api.setLaunchPick.mock.calls).toEqual([['p.echo.renderers', { kind: 'default' }]]);
  });

  it('marks no entry when the store names no default, and remembers the first one as itself', async () => {
    h.choices = { choices: three.choices, pick: { kind: 'ask' } };
    await pressPlay();
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).queryByText('Store default')).toBeNull();
    expect(within(dialog).getAllByRole('radio')[0]).toBeChecked();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Launch' }));
    await waitFor(() => expect(launched()).toEqual([entry('dx11')]));
    expect(h.api.setLaunchPick.mock.calls).toEqual([['p.echo.renderers', { kind: 'entry', id: 'dx11' }]]);
  });

  it('starts the pick for this launch alone when the box is not checked', async () => {
    await pressPlay();
    const dialog = await screen.findByRole('dialog');
    fireEvent.click(within(dialog).getByRole('radio', { name: /Vulkan/ }));
    fireEvent.click(within(dialog).getByRole('checkbox'));
    fireEvent.click(within(dialog).getByRole('button', { name: 'Launch' }));
    await waitFor(() => expect(launched()).toEqual([entry('vulkan')]));
    expect(h.api.setLaunchPick).not.toHaveBeenCalled();
    // The launch runs into a cloud prompt: its answer starts the same entry. A
    // later launch of the game (an invite's Join) brings no pick, and gets none.
    for (const pick of [entry('vulkan'), undefined]) {
      act(() => h.cloud.forEach((cb) => cb({ game_id: 'p.echo.renderers', kind: 'prompt', prompt: 'offline', message: 'offline', launch_pick: pick })));
      fireEvent.click(await screen.findByRole('button', { name: /launch anyway/i }));
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    }
    expect(h.api.launchGameAnyway.mock.calls.map(([g]) => (g as Game).launch_pick)).toEqual([entry('vulkan'), undefined]);
  });

  it('is one vertical list for the arrow keys and the pad, which otherwise jump over its entries', async () => {
    await pressPlay();
    const entries = within(await screen.findByRole('dialog')).getAllByRole('radio');
    const list = widgetOf(entries[1]);
    expect([list?.axis, list?.index, list?.items.length]).toEqual(['vertical', 1, 3]);
  });

  it('launches nothing on Cancel, and Play is back', async () => {
    await pressPlay();
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Cancel' }));
    expect(await screen.findByRole('button', { name: 'Play' })).toBeEnabled();
    expect(h.api.launchGame).not.toHaveBeenCalled();
    expect(h.api.setLaunchPick).not.toHaveBeenCalled();
    expect(screen.queryByText(/Launching Echo Renderers/)).toBeNull();
  });

  it('says so when the pick could not be saved, and launches without saving', async () => {
    h.saveFails = 'disk full';
    await pressPlay();
    const dialog = await screen.findByRole('dialog');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Launch' }));
    expect(await within(dialog).findByRole('alert')).toBeInTheDocument();
    expect(h.api.launchGame).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole('checkbox'));
    fireEvent.click(within(dialog).getByRole('button', { name: 'Launch' }));
    await waitFor(() => expect(launched()).toEqual([entry('dx11')]));
  });

  it.each<[string, () => Effect.Effect<LaunchChoices, Error>, unknown]>([
    ['a saved entry', () => Effect.succeed({ ...three, pick: dx12 }), dx12],
    ['the store default saved', () => Effect.succeed({ ...three, pick: { kind: 'default' } }), { kind: 'default' }],
    ['a saved entry that is the only one left', () => Effect.succeed({ choices: [], pick: dx12 }), dx12],
    ['nothing to pick from', () => Effect.succeed({ choices: [], pick: { kind: 'ask' } }), { kind: 'ask' }],
    ['a core that can\'t say', () => Effect.fail(new Error('offline')), undefined],
  ])('starts at once with %s, and hands the pick to the launch', async (_what, answer, pick) => {
    h.api.getLaunchChoices.mockImplementation(answer);
    await pressPlay();
    await waitFor(() => expect(launched()).toEqual([pick]));
    expect(h.api.getLaunchChoices).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  it('speaks French', async () => {
    h.settings = { language: 'fr' };
    await pressPlay('Jouer');
    const dialog = await screen.findByRole('dialog', { name: 'Quelle version lancer ?' });
    expect(within(dialog).getByText('Choix de la boutique')).toBeInTheDocument();
    expect(within(dialog).getByRole('checkbox', { name: /Se souvenir de mon choix/ })).toBeChecked();
    expect(within(dialog).getByRole('button', { name: 'Annuler' })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Lancer' })).toBeInTheDocument();
  });
});

describe('the settings select', () => {
  const Row = () => <LaunchChoiceSelect {...useLaunchChoices({ id: 'p.echo.renderers', is_installed: true } as Game)} />;

  it('shows the saved pick and changes it: an entry, the store default, or asking every time', async () => {
    h.choices = { ...three, pick: dx12 };
    const user = userEvent.setup();
    render(<Row />);
    const select = screen.getByRole('combobox', { name: 'Version to launch' });
    await waitFor(() => expect(select).toHaveTextContent('Echo Renderers (DX12) · DirectX 12'));
    await user.click(select);
    expect((await screen.findAllByRole('option')).map((o) => o.textContent)).toEqual(
      ['Ask every time', 'Store default', 'Echo Renderers · DirectX 11', 'Echo Renderers (DX12) · DirectX 12', 'Echo Renderers (Vulkan)']);
    await user.click(screen.getByRole('option', { name: 'Echo Renderers (Vulkan)' }));
    await waitFor(() => expect(select).toHaveTextContent('Echo Renderers (Vulkan)'));
    for (const name of ['Store default', 'Ask every time']) {
      await user.click(select);
      await user.click(await screen.findByRole('option', { name }));
      await waitFor(() => expect(select).toHaveTextContent(name));
    }
    expect(h.api.setLaunchPick.mock.calls.map(([, pick]) => pick)).toEqual([{ kind: 'entry', id: 'vulkan' }, { kind: 'default' }, { kind: 'ask' }]);
  });

  it('keeps a store\'s own "default" and "ask" ids apart from the two others', async () => {
    h.choices = { choices: [{ id: 'default', label: 'Default renderer' }, { id: 'ask', label: 'Ask-a-lot mode' }], pick: { kind: 'entry', id: 'default' } };
    const user = userEvent.setup();
    render(<Row />);
    const select = screen.getByRole('combobox', { name: 'Version to launch' });
    await waitFor(() => expect(select).toHaveTextContent('Default renderer'));
    await user.click(select);
    await user.click(await screen.findByRole('option', { name: 'Ask-a-lot mode' }));
    await waitFor(() => expect(select).toHaveTextContent('Ask-a-lot mode'));
    expect(h.api.setLaunchPick.mock.calls).toEqual([['p.echo.renderers', { kind: 'entry', id: 'ask' }]]);
  });

  it('keeps the old pick when the new one could not be saved, in French too', async () => {
    h.choices = { ...three, pick: { kind: 'default' } };
    h.saveFails = 'disk full';
    await i18n.changeLanguage('fr');
    const user = userEvent.setup();
    render(<Row />);
    const select = screen.getByRole('combobox', { name: 'Version à lancer' });
    await waitFor(() => expect(select).toHaveTextContent('Choix de la boutique'));
    await user.click(select);
    expect(await screen.findByRole('option', { name: 'Demander à chaque fois' })).toBeInTheDocument();
    await user.click(await screen.findByRole('option', { name: /DX12/ }));
    expect(await screen.findByRole('alert')).toBeInTheDocument();
    expect(select).toHaveTextContent('Choix de la boutique');
  });
});
