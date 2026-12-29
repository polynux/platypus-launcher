import { afterEach, describe, expect, it, vi } from 'vitest';
import { render, screen, within } from '@testing-library/react';

import i18n from '../../lib/i18n';
import { AtlasHome } from '../AtlasHome';
import { SessionNote } from '../GameTabs';
import type { Game, SessionEvent } from '../../types';

const note: SessionEvent = {
  game_id: 'g', state: 'running', pid: 1,
  message: "Echo's plugin stopped: Platypus can't tell when the game ends. Press Stop once you've quit it.",
  code: 'session.unfollowed', params: { client: 'Echo' },
};
const game = { id: 'g', source: 'echo', store: 'custom', store_app_id: '1', title: 'Tiny', cover_url: '', banner_url: '', hero_url: '', install_dir: '/g', executable: '', is_installed: true, settings: { runner_id: 'auto' } } as unknown as Game;

afterEach(() => i18n.changeLanguage('en'));

// The plugin that followed a running game is gone: Atlas says only Stop ends
// it, like the classic Play button (#217).
describe('the Atlas session note', () => {
  it('says in French that only Stop ends the game', async () => {
    await i18n.changeLanguage('fr');
    render(<SessionNote session={note} />);
    expect(screen.getByRole('status').textContent).toMatch(/L’extension Echo s’est arrêtée.*cliquez sur Arrêter/);
  });

  it('says in French that the client goes on after the game it stops', async () => {
    await i18n.changeLanguage('fr');
    render(<SessionNote session={{ game_id: 'g', state: 'stopping', can_force: true, message: 'The game is closing', code: 'session.clientFinishing', params: { client: 'Ubisoft Connect' } }} />);
    expect(screen.getByRole('status').textContent).toMatch(/puis Ubisoft Connect termine en arrière-plan.*quelques minutes/);
  });

  it('stays away from a game that is followed, starting, stopping or over', () => {
    for (const s of [undefined, { ...note, message: undefined, code: undefined }, { ...note, state: 'starting' }, { ...note, state: 'stopping' }, { ...note, state: 'stopping', code: 'session.clientFinishing' }, { ...note, state: 'stopped' }]) {
      const { container, unmount } = render(<SessionNote session={s as SessionEvent | undefined} />);
      expect(container.textContent).toBe('');
      unmount();
    }
  });

  it('shows on Home under the running game’s Stop button', () => {
    render(<AtlasHome games={[game]} allGames={[game]} activity={[]} runners={[]} dismissedHero={new Set<string>()} onDismissHero={() => {}} onOpenGame={() => {}} onNavigate={() => {}} sessions={{ g: note }} onStop={vi.fn()} />);
    const hero = screen.getByRole('region', { name: 'Tiny' });
    const stop = within(hero).getByRole('button', { name: /stop/i });
    const status = within(hero).getByRole('status');
    expect(status.textContent).toMatch(/The Echo plugin stopped/);
    expect(stop.compareDocumentPosition(status) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // The same game is also the first card below: the note is said once.
    expect(screen.getAllByText(/The Echo plugin stopped/)).toHaveLength(1);
  });

  it('shows on Home under the card of a running game that is not suggested', () => {
    const other = { ...game, id: 'h', title: 'Backlog', is_installed: false } as Game;
    render(<AtlasHome games={[{ ...game, last_played_at: 5 } as Game]} allGames={[{ ...game, last_played_at: 5 } as Game, other]} activity={[]} runners={[]} dismissedHero={new Set<string>()} onDismissHero={() => {}} onOpenGame={() => {}} onNavigate={() => {}} sessions={{ g: note }} onStop={vi.fn()} />);
    expect(within(screen.getByRole('region', { name: 'Backlog' })).queryByRole('status')).toBeNull();
    expect(screen.getAllByText(/The Echo plugin stopped/)).toHaveLength(1);
  });
});
