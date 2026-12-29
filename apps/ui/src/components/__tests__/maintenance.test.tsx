import { describe, it, expect, vi, beforeEach } from 'vitest';
import { StrictMode } from 'react';
import { act, render, screen, fireEvent, waitFor } from '@testing-library/react';
import type { Game, Job, MoveCheck, SessionEvent, StorePlugin } from '../../types';

const api = vi.hoisted(() => ({
  verifyGame: vi.fn(),
  repairGame: vi.fn(),
  pickMoveFolder: vi.fn(),
  checkMove: vi.fn(),
  moveGame: vi.fn(),
  checkRemove: vi.fn(),
  removeGame: vi.fn(),
  getGameDetails: vi.fn(),
  getGameVersions: vi.fn(),
  getInstallSize: vi.fn(),
  getSavePaths: vi.fn(),
  getGameSaveBackup: vi.fn(),
  getAutoBackupState: vi.fn(),
  listSaveBackups: vi.fn(),
}));

vi.mock('../../effect/runtime', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../effect/runtime')>()),
  LauncherApi: (await import('../../test/effectApi')).effectApi(api),
}));

import { GamePage } from '../GamePage';
import { VerifyDialog } from '../VerifyDialog';
import { MoveDialog } from '../MoveDialog';
import { formatBytes } from '../../lib/games';

const game = (o: Partial<Game> = {}): Game => ({
  id: 'p.echo.tiny', source: 'echo', store: 'echo', store_app_id: 'tiny', title: 'Echo Tiny', cover_url: '', banner_url: '',
  install_dir: '/games/echo/tiny', executable: '', is_installed: true, installable: true, features: ['install', 'verify', 'move'],
  settings: { runner_id: 'auto', env_vars: {} }, ...o,
}) as Game;

const job = (o: Partial<Job> = {}): Job => ({
  id: 'j1', kind: 'verify', source: 'echo', game_id: 'p.echo.tiny', store_game_id: 'tiny', title: 'Echo Tiny', state: 'queued',
  bytes: 0, total: 0, speed: 0, percent: -1, attempts: 0, created_at: 0, updated_at: 0, ...o,
}) as Job;

const plugin = (caps: string[]): StorePlugin =>
  ({ id: 'echo', name: 'Echo', status: 'ready', capabilities: caps, declared: caps, install_folder: '/games' }) as StorePlugin;

const base = {
  runners: [], activity: [], backLabel: 'Library', onBack() {}, onLaunch: async () => ({ message: '' }), onStop() {}, onForceStop() {}, launching: false, tweaks: [],
  onChangeSettings() {}, onSaveSettings() { return Promise.resolve(); }, onJob() {}, onJobAction() {}, onAllowFolder() {}, onNavigate() {}, jobs: [],
};

beforeEach(() => {
  vi.clearAllMocks();
  api.getGameDetails.mockResolvedValue({ summary: '', screenshots: [], genres: [], developers: [], publishers: [], release_date: '', achievements: null });
  api.getGameVersions.mockResolvedValue({ channels: [], builds: [], manual: null, links: [], updateAvailable: false, pinned: null, ledger: [] });
  api.checkRemove.mockResolvedValue({
    targets: [
      { kind: 'prefix', path: '/pfx/gem', bytes: 1_000_000, exists: true, allowed: true },
      { kind: 'files', path: '/games/sideload', bytes: 2_000_000, exists: true, allowed: true },
    ],
    saves: { backup_id: '', files: 0, bytes: 0, no_paths: false },
  });
  api.removeGame.mockResolvedValue(job({ id: 'remove-1', kind: 'remove' }));
  api.getSavePaths.mockResolvedValue([]);
  api.getGameSaveBackup.mockResolvedValue('');
  api.getAutoBackupState.mockResolvedValue({ on: true, reason: 'on' });
  api.listSaveBackups.mockResolvedValue([]);
});

/** Opens the game settings from the page's gear, then a tab by its name. */
const openTab = (name: RegExp | string) => {
  fireEvent.click(screen.getByRole('button', { name: 'Game settings' }));
  fireEvent.click(screen.getByRole('tab', { name }));
};

// Renders the game page and drives its dialogs through the whole view:
// integration work, measured 2.3 s per test under load (6 workers, load 12),
// so the budget is that × 3 (issue #170).
describe('Verify and move in the game settings', { timeout: 7_000 }, () => {
  it('offers Verify files only when the plugin offers verify', () => {
    const { unmount } = render(<GamePage game={game()} plugin={plugin(['install', 'verify'])} {...base} />);
    expect(screen.queryByRole('button', { name: /Verify files/ })).toBeNull(); // not on the page itself
    openTab('Maintenance');
    expect(screen.getByRole('button', { name: /Verify files/ })).toBeTruthy();
    unmount();
    render(<GamePage game={game({ features: null })} plugin={plugin(['install'])} {...base} />);
    openTab('Maintenance');
    expect(screen.queryByRole('button', { name: /Verify files/ })).toBeNull();
  });

  it('offers Move for an installed plugin game, whatever the plugin offers', () => {
    render(<GamePage game={game()} plugin={plugin(['install'])} {...base} />);
    openTab('Maintenance');
    expect(screen.getByRole('button', { name: /Move…/ })).toBeTruthy();
  });

  it('opens the verify dialog above the settings, no wider than a dialog should be', async () => {
    api.verifyGame.mockResolvedValue(job({ id: 'check-9' }));
    render(<GamePage game={game()} plugin={plugin(['install', 'verify'])} {...base} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: /Verify files/ }));
    const dialog = await screen.findByRole('dialog', { name: 'Verify Echo Tiny' });
    expect(dialog.className).toMatch(/max-w-\[560px\]/);
    expect(api.verifyGame).toHaveBeenCalledOnce();
  });

  it('asks before uninstalling, names the game, folder and space, and closes the settings', () => {
    const onJob = vi.fn();
    render(<GamePage game={game({ size_bytes: 1_200_000_000 })} plugin={plugin(['install', 'verify'])} {...base} onJob={onJob} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Uninstall' }));
    expect(onJob).not.toHaveBeenCalled();
    expect(screen.getByText(/Delete Echo Tiny — 1\.2 GB in \/games\/echo\/tiny\?/)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Delete game files' }));
    expect(onJob).toHaveBeenCalledWith('uninstall');
    expect(screen.queryByRole('dialog', { name: 'Settings for Echo Tiny' })).toBeNull();
  });

  it('keeps the confirmation through a blur, and Cancel or Escape backs out of it', () => {
    const onJob = vi.fn();
    render(<GamePage game={game()} plugin={plugin(['install', 'verify'])} {...base} onJob={onJob} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Uninstall' }));
    fireEvent.blur(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.getByRole('button', { name: 'Delete game files' })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.getByRole('button', { name: 'Uninstall' })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Uninstall' }));
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(screen.getByRole('button', { name: 'Uninstall' })).toBeTruthy();
    expect(onJob).not.toHaveBeenCalled();
  });

  it('shows the running job instead of the actions', () => {
    render(<GamePage game={game()} plugin={plugin(['install', 'verify'])} {...base} job={job({ kind: 'update', state: 'running', percent: 40 })} />);
    openTab('Maintenance');
    expect(screen.getByRole('progressbar')).toBeTruthy();
    expect(screen.queryByRole('button', { name: /Verify files/ })).toBeNull();
  });
});

// Same page-and-dialog work, measured 1.8 s per test under the same load
// (issue #170).
describe('Remove from library for sideloaded games', { timeout: 6_000 }, () => {
  const custom = (o: Partial<Game> = {}): Game => game({
    id: 'custom-1', source: 'custom', store: 'custom', store_app_id: 'custom',
    title: 'Sideloaded Gem', install_dir: '/games/sideload', executable: '/games/sideload/gem',
    features: null, ...o,
  });

  it('shows only Remove from library, no Verify/Move/Uninstall', () => {
    render(<GamePage game={custom()} {...base} onRemove={() => {}} />);
    openTab('Maintenance');
    expect(screen.getByRole('button', { name: 'Remove from library' })).toBeTruthy();
    expect(screen.queryByRole('button', { name: /Verify files/ })).toBeNull();
    expect(screen.queryByRole('button', { name: /Move/ })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Uninstall' })).toBeNull();
    expect(screen.getByText(/Removes Sideloaded Gem from Platypus\. Its files stay in \/games\/sideload\./)).toBeTruthy();
  });

  it('asks to confirm; Cancel or Escape backs out without removing', () => {
    const onRemove = vi.fn();
    render(<GamePage game={custom()} {...base} onRemove={onRemove} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    expect(onRemove).not.toHaveBeenCalled();
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.getByRole('button', { name: 'Remove from library' })).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Cancel' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(screen.getByRole('button', { name: 'Remove from library' })).toBeTruthy();
    expect(onRemove).not.toHaveBeenCalled();
  });

  it('confirming calls onRemove once and closes the settings', async () => {
    const onRemove = vi.fn();
    render(<GamePage game={custom()} {...base} onRemove={onRemove} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    await screen.findByText(/\/pfx\/gem/);
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    expect(onRemove).toHaveBeenCalledTimes(1);
    expect(onRemove).toHaveBeenCalledWith({ delete_prefix: false, delete_files: false, allow_no_saves: false });
    expect(screen.queryByRole('dialog', { name: 'Settings for Sideloaded Gem' })).toBeNull();
  });

  it('asks on the confirm row, unlike the first row which explains', () => {
    render(<GamePage game={custom()} {...base} onRemove={() => {}} />);
    openTab('Maintenance');
    expect(screen.getByText(/Removes Sideloaded Gem from Platypus\. Its files stay in \/games\/sideload\./)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    expect(screen.getByText(/Remove Sideloaded Gem from Platypus\? Its files stay in \/games\/sideload\./)).toBeTruthy();
    expect(screen.queryByText(/Removes Sideloaded Gem from Platypus\. Its files stay in \/games\/sideload\./)).toBeNull();
  });

  it('disables Remove while the custom game is running, with no confirm step', () => {
    const onRemove = vi.fn();
    const session = { game_id: 'custom-1', state: 'running' } as SessionEvent;
    const { unmount } = render(<GamePage {...base} game={custom()} session={session} onRemove={onRemove} />);
    openTab('Maintenance');
    expect(screen.getByText(/Stop Sideloaded Gem before removing it from the library\./)).toBeTruthy();
    const remove = screen.getByRole<HTMLButtonElement>('button', { name: 'Remove from library' });
    expect(remove.disabled).toBe(true);
    fireEvent.click(remove);
    expect(screen.queryByRole('button', { name: 'Cancel' })).toBeNull();
    expect(onRemove).not.toHaveBeenCalled();
    unmount();

    // Launching counts as running too.
    render(<GamePage {...base} game={custom()} launching onRemove={onRemove} />);
    openTab('Maintenance');
    expect(screen.getByText(/Stop Sideloaded Gem before removing it from the library\./)).toBeTruthy();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Remove from library' }).disabled).toBe(true);
    expect(onRemove).not.toHaveBeenCalled();
  });

  it('closes the confirm row if the game starts while it is open', () => {
    const onRemove = vi.fn();
    const { rerender } = render(<GamePage {...base} game={custom()} onRemove={onRemove} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeTruthy();
    rerender(<GamePage {...base} game={custom()} launching onRemove={onRemove} />);
    expect(screen.queryByRole('button', { name: 'Cancel' })).toBeNull();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Remove from library' }).disabled).toBe(true);
    expect(onRemove).not.toHaveBeenCalled();
  });

  it('offers both deletions unchecked, with their paths and sizes', async () => {
    render(<GamePage game={custom()} {...base} onRemove={() => {}} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    expect(screen.getAllByText('Measuring…').length).toBeGreaterThan(0);
    await screen.findByText(/\/pfx\/gem/);
    const prefix = screen.getByRole<HTMLInputElement>('checkbox', { name: /Also delete the Wine prefix/ });
    const files = screen.getByRole<HTMLInputElement>('checkbox', { name: /Also delete the game files/ });
    expect(prefix.checked).toBe(false);
    expect(files.checked).toBe(false);
    expect(prefix.closest('label')?.textContent).toMatch(/\/pfx\/gem/);
    expect(files.closest('label')?.textContent).toMatch(/\/games\/sideload/);
    expect(api.checkRemove).toHaveBeenCalledWith('custom-1', { delete_prefix: true, delete_files: true, allow_no_saves: false });
  });

  it('checking a deletion updates the summary and passes the flags on', async () => {
    const onRemove = vi.fn();
    render(<GamePage game={custom()} {...base} onRemove={onRemove} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    await screen.findByText(/\/pfx\/gem/);
    fireEvent.click(screen.getByRole('checkbox', { name: /Also delete the Wine prefix/ }));
    expect(await screen.findByText(/and deletes the Wine prefix\./)).toBeTruthy();
    fireEvent.click(screen.getByRole('checkbox', { name: /Also delete the game files/ }));
    expect(await screen.findByText(/and deletes the Wine prefix and the game files\./)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    expect(onRemove).toHaveBeenCalledWith({ delete_prefix: true, delete_files: true, allow_no_saves: false });
  });

  it('disables a refused deletion with its reason', async () => {
    api.checkRemove.mockResolvedValue({
      targets: [
        { kind: 'prefix', path: '/pfx/shared', bytes: 0, exists: true, allowed: false, reason: 'refusing to delete /pfx/shared: First still uses it', reason_code: 'remove.shared', reason_params: { path: '/pfx/shared', title: 'First' } },
        { kind: 'files', path: '/games/sideload', bytes: 2_000_000, exists: true, allowed: true },
      ],
      saves: { backup_id: '', files: 0, bytes: 0, no_paths: false },
    });
    render(<GamePage game={custom()} {...base} onRemove={() => {}} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    await screen.findByText(/\/games\/sideload/);
    const prefix = screen.getByRole<HTMLInputElement>('checkbox', { name: /Also delete the Wine prefix/ });
    expect(prefix.disabled).toBe(true);
    expect(prefix.closest('label')?.textContent).toMatch(/First.*still uses it/);
  });

  it('requires the no-backup confirmation when no saves are known', async () => {
    const onRemove = vi.fn();
    api.checkRemove.mockResolvedValue({
      targets: [
        { kind: 'prefix', path: '/pfx/gem', bytes: 1_000_000, exists: true, allowed: true },
        { kind: 'files', path: '/games/sideload', bytes: 2_000_000, exists: true, allowed: true },
      ],
      saves: { backup_id: '', files: 0, bytes: 0, no_paths: true },
    });
    render(<GamePage game={custom()} {...base} onRemove={onRemove} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    await screen.findByText(/No known saves/);
    fireEvent.click(screen.getByRole('checkbox', { name: /Also delete the Wine prefix/ }));
    const remove = screen.getByRole<HTMLButtonElement>('button', { name: 'Remove from library' });
    expect(remove.disabled).toBe(true);
    fireEvent.click(screen.getByRole('checkbox', { name: /Delete without a save backup/ }));
    expect(remove.disabled).toBe(false);
    fireEvent.click(remove);
    expect(onRemove).toHaveBeenCalledWith({ delete_prefix: true, delete_files: false, allow_no_saves: true });
  });

  it('says saves are not backed up when backups are off for the game', async () => {
    api.checkRemove.mockResolvedValue({
      targets: [{ kind: 'files', path: '/games/sideload', bytes: 2_000_000, exists: true, allowed: true }],
      saves: { backup_id: '', files: 0, bytes: 0, no_paths: false, off: true },
    });
    render(<GamePage game={custom()} {...base} onRemove={() => {}} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    expect(await screen.findByText(/Save backups are off for this game/)).toBeTruthy();
    expect(screen.queryByText(/Saves will be backed up first/)).toBeNull();
  });

  it('shows the backup line when saves apply', async () => {
    render(<GamePage game={custom()} {...base} onRemove={() => {}} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    expect(await screen.findByText(/Saves will be backed up first/)).toBeTruthy();
    expect(screen.queryByRole('checkbox', { name: /Delete without a save backup/ })).toBeNull();
  });

  it('shows a check failure and keeps Remove off', async () => {
    const onRemove = vi.fn();
    api.checkRemove.mockRejectedValue(new Error('the core is busy'));
    render(<GamePage game={custom()} {...base} onRemove={onRemove} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    expect(await screen.findByRole('alert')).toBeTruthy();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Remove from library' }).disabled).toBe(true);
    expect(onRemove).not.toHaveBeenCalled();
  });

  it('offers a retry after a failed removal', () => {
    const onJobAction = vi.fn();
    const failed = job({ id: 'remove-1', kind: 'remove', state: 'failed', error: 'deleting /pfx/gem: permission denied' });
    render(<GamePage game={custom()} {...base} job={failed} onJobAction={onJobAction} onRemove={() => {}} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(onJobAction).toHaveBeenCalledWith('retry', 'remove-1');
  });
});

describe('Save backups for every game', () => {
  const steamGame = (): Game => game({
    id: 'steam_10', source: 'steam', store: 'steam', store_app_id: '10',
    title: 'Steam Counter', install_dir: '/home/you/.local/share/Steam/steamapps/common/Counter',
    executable: '', is_installed: true, installable: false, features: null,
  });

  it('shows Save backups for a Steam game with no plugin', async () => {
    render(<GamePage game={steamGame()} plugin={undefined} {...base} />);
    openTab('Maintenance');
    expect(await screen.findByText(/save backups/i)).toBeTruthy();
    expect(screen.getByRole('button', { name: /Back up now/ })).toBeTruthy();
    expect(screen.queryByRole('button', { name: /Verify files/ })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Uninstall' })).toBeNull();
  });

  it('shows only Save backups for an uninstalled plugin game', async () => {
    render(<GamePage game={game({ is_installed: false })} plugin={plugin(['install'])} {...base} />);
    openTab('Maintenance');
    expect(await screen.findByText(/save backups/i)).toBeTruthy();
    expect(screen.getByRole('button', { name: /Back up now/ })).toBeTruthy();
    expect(screen.queryByRole('button', { name: /Verify files/ })).toBeNull();
    expect(screen.queryByRole('button', { name: /Move/ })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Uninstall' })).toBeNull();
  });

  it('shows the auto-backup state with its reason', async () => {
    render(<GamePage game={game()} plugin={plugin(['install'])} {...base} />);
    openTab('Maintenance');
    expect(await screen.findByText(/Automatic backups: on/)).toBeTruthy();
  });

  it('explains when the cloud syncs saves instead', async () => {
    api.getAutoBackupState.mockResolvedValue({ on: false, reason: 'cloud' });
    render(<GamePage game={game()} plugin={plugin(['install'])} {...base} />);
    openTab('Maintenance');
    expect(await screen.findByText(/Steam Cloud syncs this game's saves/)).toBeTruthy();
  });

  it('passes the remove gate for a cloud game with no paths', async () => {
    api.checkRemove.mockResolvedValue({
      targets: [
        { kind: 'prefix', path: '/pfx/gem', bytes: 1_000_000, exists: true, allowed: true },
        { kind: 'files', path: '/games/sideload', bytes: 2_000_000, exists: true, allowed: true },
      ],
      saves: { backup_id: '', files: 0, bytes: 0, no_paths: false, cloud: true },
    });
    const onRemove = vi.fn();
    render(<GamePage game={game({
      id: 'custom-1', source: 'custom', store: 'custom', store_app_id: 'custom',
      title: 'Sideloaded Gem', install_dir: '/games/sideload', executable: '/games/sideload/gem',
      features: null,
    })} {...base} onRemove={onRemove} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    expect(await screen.findByText(/syncs this game's saves to the cloud/)).toBeTruthy();
    expect(screen.queryByRole('checkbox', { name: /Delete without a save backup/ })).toBeNull();
    fireEvent.click(screen.getByRole('checkbox', { name: /Also delete the Wine prefix/ }));
    const remove = screen.getByRole<HTMLButtonElement>('button', { name: 'Remove from library' });
    expect(remove.disabled).toBe(false);
  });

  it('disables restore for an uninstalled game while delete still works', async () => {
    api.listSaveBackups.mockResolvedValue([
      { id: 'b1', game_id: 'p.echo.tiny', created_at: 1700000000, trigger: 'manual', files: 1, bytes: 10, size: 100 },
    ]);
    render(<GamePage game={game({ is_installed: false })} plugin={plugin(['install'])} {...base} />);
    openTab('Maintenance');
    expect(await screen.findByText(/Restore unavailable/)).toBeTruthy();
    const restore = screen.getByRole<HTMLButtonElement>('button', { name: /Restaurer|Restore/ });
    expect(restore.disabled).toBe(true);
    expect(screen.getByRole('button', { name: /Delete|Supprimer/ })).toBeTruthy();
  });

  it('keeps the remove confirm panel stacked with reserved detail lines', async () => {
    const customGame = (): Game => game({
      id: 'custom-1', source: 'custom', store: 'custom', store_app_id: 'custom',
      title: 'Sideloaded Gem', install_dir: '/games/sideload', executable: '/games/sideload/gem',
      features: null,
    });
    render(<GamePage game={customGame()} {...base} onRemove={() => {}} />);
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Remove from library' }));
    const panel = screen.getByTestId('remove-confirm-panel');
    // Stacked: no side-by-side flex-wrap row, content stacks full width.
    expect(panel.className).not.toMatch(/flex-wrap/);
    expect(panel.querySelector('.mt-3.flex.min-w-0.flex-col')).toBeTruthy();
    // While measuring, the detail lines reserve the same single line the paths take.
    expect(screen.getAllByText('Measuring…').length).toBeGreaterThan(0);
    await screen.findByText(/\/pfx\/gem/);
    // Long paths truncate with a tooltip and never push the layout.
    const details = panel.querySelectorAll('span.truncate');
    expect(details.length).toBeGreaterThan(0);
    for (const d of Array.from(details)) {
      expect(d.getAttribute('title')).toBeTruthy();
      expect(d.className).toMatch(/min-h-\[18px\]/);
    }
  });
});

// The settings follow the check they started: the job's own list, as the core
// sends it, with the tab around the dialog changing meanwhile.
describe('a check from the Maintenance tab', () => {
  const page = (jobs: Job[], strict: boolean) => {
    const active = jobs.find((j) => j.state === 'queued' || j.state === 'running');
    const view = <GamePage {...base} game={game()} plugin={plugin(['install', 'verify'])} jobs={jobs} job={active ?? jobs[jobs.length - 1]} />;
    return strict ? <StrictMode>{view}</StrictMode> : view;
  };
  it.each([false, true])('runs once and shows its damage with a repair (strict mode: %s)', async (strict) => {
    api.verifyGame.mockResolvedValue(job({ id: 'check-1' }));
    api.repairGame.mockResolvedValue(job({ id: 'repair-1', repair: true }));
    const { rerender } = render(page([], strict));
    openTab('Maintenance');
    fireEvent.click(screen.getByRole('button', { name: 'Verify files' }));
    const step = async (jobs: Job[]) => { rerender(page(jobs, strict)); await act(async () => {}); };
    await step([job({ id: 'check-1', state: 'queued' })]);
    await step([job({ id: 'check-1', state: 'running', percent: 40 })]);
    expect(screen.getByText('Checking the files · 40%')).toBeTruthy();
    const damaged = job({ id: 'check-1', state: 'done', verify: { checked: 0, damaged: 2, missing: 0, repaired: 0 } });
    await step([damaged]);
    expect(await screen.findByText('2 files damaged — Repair?')).toBeTruthy();
    expect(api.verifyGame).toHaveBeenCalledOnce();

    fireEvent.click(screen.getByRole('button', { name: 'Repair' }));
    await act(async () => {});
    await step([damaged, job({ id: 'repair-1', repair: true, state: 'running' })]);
    await step([damaged, job({ id: 'repair-1', repair: true, state: 'done', verify: { checked: 0, damaged: 0, missing: 0, repaired: 2 } })]);
    expect(await screen.findByText('Repaired 2 files.')).toBeTruthy();
    expect(api.verifyGame).toHaveBeenCalledOnce();
    expect(api.repairGame).toHaveBeenCalledOnce();
  });
});

describe('VerifyDialog', () => {
  it('says the files are fine after a repair that found nothing left to count', async () => {
    api.verifyGame.mockResolvedValue(job({ id: 'repair-9' }));
    render(<VerifyDialog game={game()} jobs={[job({ id: 'repair-9', repair: true, state: 'done', verify: { checked: 0, damaged: 0, missing: 0, repaired: 0 } })]} onClose={() => {}} />);
    expect(await screen.findByText('All files check out.')).toBeTruthy();
    expect(screen.queryByText(/Repaired 0/)).toBeNull();
  });

  it('starts a check when it opens and offers a repair after damage is found', async () => {
    api.verifyGame.mockResolvedValue(job({ id: 'check-1' }));
    const { rerender } = render(<VerifyDialog game={game()} jobs={[job({ id: 'check-1' })]} onClose={() => {}} />);
    expect(api.verifyGame).toHaveBeenCalledOnce();
    expect(await screen.findByText(/Checking the files/)).toBeTruthy();

    rerender(<VerifyDialog game={game()} jobs={[job({ id: 'check-1', state: 'done', verify: { checked: 12, damaged: 3, missing: 0, repaired: 0 } })]} onClose={() => {}} />);
    expect(await screen.findByText('3 files damaged — Repair?')).toBeTruthy();

    api.repairGame.mockResolvedValue(job({ id: 'repair-1', repair: true }));
    fireEvent.click(screen.getByRole('button', { name: 'Repair' }));
    await waitFor(() => expect(api.repairGame).toHaveBeenCalledOnce());
    rerender(<VerifyDialog game={game()} jobs={[
      job({ id: 'check-1', state: 'done', verify: { checked: 12, damaged: 3, missing: 0, repaired: 0 } }),
      job({ id: 'repair-1', repair: true, state: 'done', verify: { checked: 12, damaged: 0, missing: 0, repaired: 3 } }),
    ]} onClose={() => {}} />);
    expect(await screen.findByText('Repaired 3 files.')).toBeTruthy();
  });

  it('says so when every file checks out, and offers no repair', async () => {
    api.verifyGame.mockResolvedValue(job({ id: 'check-2' }));
    render(<VerifyDialog game={game()} jobs={[job({ id: 'check-2', state: 'done', verify: { checked: 12, damaged: 0, missing: 0, repaired: 0 } })]} onClose={() => {}} />);
    expect(await screen.findByText('All 12 files check out.')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Repair' })).toBeNull();
  });

  it('names no count when the store does not say how many files it checked', async () => {
    api.verifyGame.mockResolvedValue(job({ id: 'check-3' }));
    const { rerender } = render(<VerifyDialog game={game()} jobs={[job({ id: 'check-3', state: 'done', verify: { checked: 0, damaged: 0, missing: 0, repaired: 0 } })]} onClose={() => {}} />);
    expect(await screen.findByText('All files check out.')).toBeTruthy();
    rerender(<VerifyDialog game={game()} jobs={[job({ id: 'check-3', state: 'done', verify: { checked: 0, damaged: 2, missing: 0, repaired: 0 } })]} onClose={() => {}} />);
    expect(await screen.findByText('2 files damaged — Repair?')).toBeTruthy();
    expect(screen.getByText('A repair restores them from the store.')).toBeTruthy();
    expect(screen.queryByText(/checked/)).toBeNull();
  });

  it('shows why a check could not start', async () => {
    api.verifyGame.mockRejectedValue(new Error('Echo Tiny is not installed'));
    render(<VerifyDialog game={game()} jobs={[]} onClose={() => {}} />);
    expect(await screen.findByText('Echo Tiny is not installed')).toBeTruthy();
  });
});

describe('MoveDialog', () => {
  const check: MoveCheck = { to: '/mnt/disk/tiny', need_bytes: 3_000_000, free_bytes: 90_000_000_000, plugin_moves: false };

  it('shows where the game goes and the room there, then queues the move', async () => {
    api.pickMoveFolder.mockResolvedValue('/mnt/disk');
    api.checkMove.mockResolvedValue(check);
    api.moveGame.mockResolvedValue(job({ id: 'move-1', kind: 'move', destination: '/mnt/disk/tiny' }));
    const onQueued = vi.fn();
    render(<MoveDialog game={game()} startFolder="/games/echo" onClose={() => {}} onQueued={onQueued} />);

    fireEvent.click(screen.getByRole('button', { name: 'Choose folder…' }));
    expect(await screen.findByText('/mnt/disk/tiny')).toBeTruthy();
    expect(screen.getByText(formatBytes(3_000_000))).toBeTruthy();
    expect(screen.getByText(formatBytes(90_000_000_000))).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Move' }));
    await waitFor(() => expect(onQueued).toHaveBeenCalledOnce());
    expect(api.moveGame).toHaveBeenCalledWith(expect.objectContaining({ id: 'p.echo.tiny' }), '/mnt/disk');
  });

  it('shows the refusal and keeps Move off', async () => {
    api.pickMoveFolder.mockResolvedValue('/usr');
    api.checkMove.mockRejectedValue(new Error('refusing to move into system folder /usr/tiny'));
    render(<MoveDialog game={game()} startFolder="/games/echo" onClose={() => {}} onQueued={() => {}} />);
    fireEvent.click(screen.getByRole('button', { name: 'Choose folder…' }));
    expect(await screen.findByRole('alert')).toBeTruthy();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Move' }).disabled).toBe(true);
    expect(api.moveGame).not.toHaveBeenCalled();
  });

  it('does nothing when the folder picker is cancelled', async () => {
    api.pickMoveFolder.mockResolvedValue('');
    render(<MoveDialog game={game()} startFolder="/games/echo" onClose={() => {}} onQueued={() => {}} />);
    fireEvent.click(screen.getByRole('button', { name: 'Choose folder…' }));
    await waitFor(() => expect(api.pickMoveFolder).toHaveBeenCalledWith('/games/echo'));
    expect(api.checkMove).not.toHaveBeenCalled();
  });
});
