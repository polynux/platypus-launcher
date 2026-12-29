import { describe, it, expect, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { PlayButton } from '../PlayButton';
import type { SessionEvent } from '../../types';
import i18n from '../../lib/i18n';

const ev = (state: SessionEvent['state']): SessionEvent => ({ game_id: 'g', state });

function setup(session?: SessionEvent, launching = false) {
  const h = { onPlay: vi.fn(), onStop: vi.fn(), onForceStop: vi.fn() };
  const view = render(<PlayButton session={session} launching={launching} disabled={false} {...h} />);
  return { ...h, ...view, rerender: (s?: SessionEvent) => view.rerender(<PlayButton session={s} launching={false} disabled={false} {...h} />) };
}

describe('PlayButton', () => {
  it('idle: Play launches', () => {
    const { onPlay } = setup();
    fireEvent.click(screen.getByRole('button', { name: /play/i }));
    expect(onPlay).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole('button', { name: /stop/i })).toBeNull();
  });

  it('launching: disabled, nothing to stop yet', () => {
    setup(undefined, true);
    expect((screen.getByRole('button', { name: /launching/i }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByRole('button', { name: /stop/i })).toBeNull();
  });

  it('starting: shows a disabled Starting and a Stop', () => {
    const { onStop } = setup(ev('starting'));
    expect((screen.getByRole('button', { name: /starting/i }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: /^stop/i }));
    expect(onStop).toHaveBeenCalledTimes(1);
  });

  it('shows a store client activity and known progress while starting', () => {
    setup({ game_id: 'g', state: 'starting', client_status: { state: 'updating', progress: 0.45 } });
    expect(screen.getByRole('button', { name: /updating 45%/i })).toBeTruthy();
  });

  it('shows the client failure reason and leaves Play available for retry', () => {
    setup({ game_id: 'g', state: 'failed', message: "Steam finished its work but didn't start the game. Press Play again.", code: 'session.clientFinished', params: { client: 'Steam' } });
    expect(screen.getByRole('status').textContent).toMatch(/press play again/i);
    expect(screen.getByRole('button', { name: /^play$/i })).toBeTruthy();
  });

  it('says in French that the client closed before the game', async () => {
    await i18n.changeLanguage('fr');
    try {
      setup({ game_id: 'g', state: 'failed', message: 'Ubisoft Connect exited before it started the game.', code: 'session.clientExited', params: { client: 'Ubisoft Connect' } });
      expect(screen.getByRole('status').textContent).toMatch(/Ubisoft Connect s’est fermé avant de démarrer le jeu/);
    } finally {
      await i18n.changeLanguage('en');
    }
  });

  it('says in French that only Stop ends a game its plugin no longer follows', async () => {
    await i18n.changeLanguage('fr');
    try {
      setup({ game_id: 'g', state: 'running', message: "Ubisoft Connect's plugin stopped: Platypus can't tell when the game ends. Press Stop once you've quit it.", code: 'session.unfollowed', params: { client: 'Ubisoft Connect' } });
      expect(screen.getByRole('status').textContent).toMatch(/L’extension Ubisoft Connect s’est arrêtée.*cliquez sur Arrêter/);
      expect(screen.getByRole('button', { name: /arrêter/i })).toBeTruthy();
    } finally {
      await i18n.changeLanguage('en');
    }
  });

  it('running: Playing indicator and a Stop button that stops', () => {
    const { onStop, onPlay } = setup(ev('running'));
    expect(screen.getByText(/playing/i)).toBeTruthy();
    expect(screen.queryByRole('button', { name: /^play$/i })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: /^stop/i }));
    expect(onStop).toHaveBeenCalledTimes(1);
    expect(onPlay).not.toHaveBeenCalled();
  });

  it('stopping: pending Stopping…, Force stop only appears once the core offers it', () => {
    const { onStop, onForceStop, rerender } = setup(ev('stopping'));
    const pending = screen.getByRole('button', { name: /stopping/i }) as HTMLButtonElement;
    expect(pending.disabled).toBe(true);
    fireEvent.click(pending);
    expect(onStop).not.toHaveBeenCalled();
    expect(screen.queryByRole('button', { name: /force stop/i })).toBeNull();

    rerender({ ...ev('stopping'), can_force: true });
    fireEvent.click(screen.getByRole('button', { name: /force stop/i }));
    expect(onForceStop).toHaveBeenCalledTimes(1);
  });

  // The core offers to force a stop while the polite one takes its time, until
  // the game is gone: the note and the button come and go with it (#229).
  it.each([
    ['en', 'Force stop', /Ubisoft Connect finishes in the background.*Forcing the stop now closes Ubisoft Connect too, before it can do that/],
    ['fr', 'Forcer l\'arrêt', /Ubisoft Connect termine en arrière-plan.*Forcer l’arrêt maintenant ferme aussi Ubisoft Connect, avant qu’il ait pu le faire/],
  ])('stopping (%s): says what forcing does with the button, and no longer than it', async (lang, force, note) => {
    await i18n.changeLanguage(lang);
    try {
      const { rerender } = setup(ev('stopping'));
      const neither = () => {
        expect(screen.queryByRole('button', { name: force })).toBeNull();
        expect(screen.queryByRole('status')).toBeNull();
      };
      neither();
      rerender({ ...ev('stopping'), can_force: true, message: 'raw', code: 'session.clientFinishing', params: { client: 'Ubisoft Connect' } });
      expect(screen.getByRole('button', { name: force })).toBeTruthy();
      expect(screen.getByRole('status').textContent).toMatch(note);
      // The game gone, both go, though its client keeps the session a while.
      rerender(ev('stopping'));
      neither();
    } finally {
      await i18n.changeLanguage('en');
    }
  });
});
