import React from 'react';
import { describe, it, expect, vi } from 'vitest';
import { render, fireEvent, waitFor, within } from '@testing-library/react';
import { Effect } from 'effect';
import { DownloadsView } from '../DownloadsView';
import type { Job } from '../../types';

function job(over: Partial<Job> = {}): Job {
  return {
    id: Math.random().toString(36).slice(2),
    kind: 'install',
    source: 's',
    game_id: 'g',
    store_game_id: 'a',
    title: 'Goose',
    state: 'done',
    bytes: 0,
    total: 0,
    speed: 0,
    percent: -1,
    attempts: 1,
    created_at: 0,
    updated_at: 0,
    ...over,
  };
}

const noop = () => {};

describe('FE-15 pause/resume/discard buttons and states', () => {
  it('offers Pause on a running download and Resume on a paused one', () => {
    const actions: Array<[string, string]> = [];
    const onAction = (action: 'cancel' | 'retry' | 'pause' | 'resume' | 'discard', id: string) => actions.push([action, id]);
    const { getByLabelText, getByText, rerender } = render(
      <DownloadsView jobs={[job({ id: 'j1', state: 'running', percent: 42 })]} onAction={onAction} onPauseAll={noop} onResumeAll={noop} onClear={noop} onOpenGame={noop} />
    );
    fireEvent.click(getByLabelText('Pause Goose'));
    expect(actions).toEqual([['pause', 'j1']]);

    rerender(<DownloadsView jobs={[job({ id: 'j1', state: 'paused', percent: 42 })]} onAction={onAction} onPauseAll={noop} onResumeAll={noop} onClear={noop} onOpenGame={noop} />);
    expect(getByText(/resume continues where it stopped/)).toBeTruthy();
    fireEvent.click(getByLabelText('Resume Goose'));
    expect(actions).toEqual([['pause', 'j1'], ['resume', 'j1']]);
  });

  it('keeps a paused download in the queue section and offers Resume all', () => {
    const onAction = vi.fn();
    const { getByText } = render(
      <DownloadsView
        jobs={[job({ id: 'run', state: 'running' }), job({ id: 'pa', state: 'paused' }), job({ id: 'done', state: 'done' })]}
        onAction={onAction}
        onPauseAll={noop}
        onResumeAll={noop}
        onClear={noop}
        onOpenGame={noop}
      />
    );
    // "paused" appears in the queue section, next to the running one.
    const queue = getByText('queue').closest('section')!;
    expect(queue.textContent).toContain('paused');
    expect(queue.textContent).not.toContain('done');
    fireEvent.click(getByText('Resume all'));
    expect(onAction).toHaveBeenCalledWith('resume', 'pa');
  });

  it('offers Resume and Discard data on a canceled download until it is cleaned', () => {
    const actions: Array<[string, string]> = [];
    const onAction = (action: 'cancel' | 'retry' | 'pause' | 'resume' | 'discard', id: string) => actions.push([action, id]);
    const { getByLabelText, queryByLabelText, getByText, rerender } = render(
      <DownloadsView jobs={[job({ id: 'c1', state: 'canceled', canceled_at: 1 })]} onAction={onAction} onPauseAll={noop} onResumeAll={noop} onClear={noop} onOpenGame={noop} />
    );
    fireEvent.click(getByLabelText('Resume Goose'));
    fireEvent.click(getByLabelText('Discard downloaded data of Goose'));
    expect(actions).toEqual([['resume', 'c1'], ['discard', 'c1']]);

    // Once the leftovers are gone, neither action makes sense.
    rerender(<DownloadsView jobs={[job({ id: 'c1', state: 'canceled', canceled_at: 1, cleaned_at: 2, leftover: 'no discard capability' })]} onAction={onAction} onPauseAll={noop} onResumeAll={noop} onClear={noop} onOpenGame={noop} />);
    expect(queryByLabelText('Discard downloaded data of Goose')).toBeNull();
    expect(queryByLabelText('Resume Goose')).toBeNull();
    expect(getByText('Retry')).toBeTruthy();
  });

  it('shows what may remain on disk when the plugin could not clean up', () => {
    const { getByText } = render(
      <DownloadsView
        jobs={[job({ id: 'c2', state: 'canceled', cleaned_at: 3, leftover: 'may remain: partial install folder' })]}
        onAction={noop}
        onPauseAll={noop}
        onResumeAll={noop}
        onClear={noop}
        onOpenGame={noop}
      />
    );
    expect(getByText('may remain: partial install folder')).toBeTruthy();
  });
});

// LauncherSettingsView talks to the core through effect/runtime; stub the calls
// it makes. The mocked calls return Effects: the view runs them through
// Effect.runPromise, like every other view here.
vi.mock('../../effect/runtime', () => ({
  LauncherApi: {
    getGameFolders: () => Effect.succeed([]),
    listThemes: () => Effect.succeed([]),
    getLauncherSettings: () =>
      Effect.succeed({ games_folder: '/g', default_games_folder: '/g', cancel_cleanup_days: 7 } as never),
    setCancelCleanupDays: (days: number) =>
      Effect.succeed({ games_folder: '/g', default_games_folder: '/g', cancel_cleanup_days: days } as never),
    getBackupSettings: () =>
      Effect.succeed({ folder: '/b', default_folder: '/b', keep: 10, mode: 'destructive', after_session: false, manifest: 'none' } as never),
    setBackupSettings: () =>
      Effect.succeed({ folder: '/b', default_folder: '/b', keep: 10, mode: 'destructive', after_session: false, manifest: 'none' } as never),
    refreshSaveManifest: () => Effect.succeed(undefined as never),
  },
}));

import { LauncherSettingsView } from '../LauncherSettingsView';

describe('FE-15 cleanup-days setting', () => {
  it('saves a changed threshold and shows it coming back from the backend', async () => {
    const { findByLabelText } = render(<LauncherSettingsView onNotify={noop} plugins={[]} />);
    // The input starts at the saved threshold once settings arrive.
    const input = (await findByLabelText("Days to keep canceled downloads' data")) as HTMLInputElement;
    await waitFor(() => expect(input.value).toBe('7'));
    fireEvent.change(input, { target: { value: '3' } });
    fireEvent.blur(input);
    const form = input.closest('form')!;
    fireEvent.click(within(form).getByRole('button', { name: 'Save' }));
    expect(((await findByLabelText("Days to keep canceled downloads' data")) as HTMLInputElement).value).toBe('3');
    // A saved field is no longer dirty, so the backend answered.
    await waitFor(() => expect((within(form).getByRole('button', { name: 'Save' }) as HTMLButtonElement).disabled).toBe(true));
  });

  it('offers 0 (delete right away) and clamps anything above 365', async () => {
    const { findByLabelText } = render(<LauncherSettingsView onNotify={noop} plugins={[]} />);
    const input = (await findByLabelText("Days to keep canceled downloads' data")) as HTMLInputElement;
    await waitFor(() => expect(input.value).toBe('7'));
    fireEvent.change(input, { target: { value: '0' } });
    fireEvent.blur(input);
    fireEvent.click(within(input.closest('form')!).getByRole('button', { name: 'Save' }));
    // 0 is a real choice: the field keeps it after the save.
    await waitFor(() => expect(input.value).toBe('0'));
    // The field clamps anything past the max (on blur) before it can reach the backend.
    fireEvent.change(input, { target: { value: '9999' } });
    fireEvent.blur(input);
    expect(input.value).toBe('365');
  });
});
