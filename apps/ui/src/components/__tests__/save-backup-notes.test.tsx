import React from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render as rtlRender, screen } from '@testing-library/react';
import { Effect } from 'effect';
import i18n from '../../lib/i18n';
import { localizedJob } from '../../lib/jobs';
import type { Game, Job } from '../../types';
import { TooltipProvider } from '../ds/tooltip';

const api = vi.hoisted(() => ({
  listSaveBackups: vi.fn(), getSavePaths: vi.fn(), getGameSaveBackup: vi.fn(), getAutoBackupState: vi.fn(), previewRestoreSaveBackup: vi.fn(),
}));
vi.mock('../../effect/runtime', async (importOriginal) => ({
  ...await importOriginal<typeof import('../../effect/runtime')>(),
  LauncherApi: api,
}));

import { AtlasDownloads } from '../AtlasDownloads';
import { StoragePanels } from '../AtlasStorage';
import { DownloadsView } from '../DownloadsView';
import { BackupTable } from '../GameTabs';
import { SaveBackupsSection } from '../SaveBackupsSection';

// The exact wording of internal/app/app_backups.go and internal/savebackup.
const BACKUP_NOTE = "the backup left out 3 of the save files it found (links, or files Platypus can't read)";
const RESTORE_NOTE = "the restore left out 1 of the backup's files (outside the game's current save folders, or behind a link)";
const NOTHING_RESTORED = "nothing was restored: none of this backup's files belong in the game's current save folders";
const NOTHING_BACKED_UP = "nothing was backed up: all 2 save files found are links or can't be read";

const render = (ui: React.ReactElement) => rtlRender(ui, { wrapper: TooltipProvider });
const game = { id: 'g', title: 'Goose', source: 's', store: 's', install_dir: '/g', is_installed: true, settings: {}, features: [] } as unknown as Game;
const job = (o: Partial<Job>): Job => ({
  id: 'j', kind: 'backup', source: 's', game_id: 'g', store_game_id: 'a', title: 'Goose', state: 'done',
  bytes: 0, total: 0, speed: 0, percent: 100, attempts: 1, created_at: 1, updated_at: 1, ...o,
});
const noop = () => {};

beforeEach(() => {
  api.listSaveBackups.mockReturnValue(Effect.succeed([{ id: 'b1', game_id: 'g', created_at: 1700000000, trigger: 'manual', files: 5, bytes: 10, size: 500, skipped: 2 }]));
  api.getSavePaths.mockReturnValue(Effect.succeed([]));
  api.getGameSaveBackup.mockReturnValue(Effect.succeed(''));
  api.getAutoBackupState.mockReturnValue(Effect.succeed({ on: true, reason: 'on' }));
  api.previewRestoreSaveBackup.mockReturnValue(Effect.succeed({ overwritten: 1, added: 0, kept: 0, files: 1, bytes: 1, skipped: 4 }));
});
afterEach(async () => { cleanup(); await i18n.changeLanguage('en'); });

describe('files a save backup or restore left out', () => {
  it('shows the note of a finished job in Downloads, in both languages', async () => {
    const jobs = [job({ id: 'a', leftover: BACKUP_NOTE }), job({ id: 'b', kind: 'restore', leftover: RESTORE_NOTE })];
    render(<AtlasDownloads jobs={jobs} games={[game]} onAction={noop} onPauseAll={noop} onResumeAll={noop} onClear={noop} onOpenGame={noop} />);
    expect(screen.getByText(/^Backed up\. 3 save files left out/)).toBeInTheDocument();
    expect(screen.getByText(/^Restored\. 1 file not restored/)).toBeInTheDocument();
    cleanup();
    await i18n.changeLanguage('fr');
    render(<DownloadsView jobs={jobs} onAction={noop} onPauseAll={noop} onResumeAll={noop} onClear={noop} onOpenGame={noop} />);
    expect(screen.getByText(/3 fichiers de sauvegarde laissés de côté/)).toBeInTheDocument();
    expect(screen.getByText(/1 fichier non restauré/)).toBeInTheDocument();
  });

  it('says the failures in both languages', async () => {
    const restore = job({ state: 'failed', kind: 'restore', error: NOTHING_RESTORED, error_code: 'savebackup.nothingRestored' });
    const backup = job({ state: 'failed', error: NOTHING_BACKED_UP, error_code: 'savebackup.allSkipped', error_params: { count: '2' } });
    expect(localizedJob(restore).error).toMatch(/^Nothing was restored/);
    expect(localizedJob(backup).error).toMatch(/^Nothing was backed up: the 2 save files/);
    await i18n.changeLanguage('fr');
    expect(localizedJob(restore).error).toMatch(/^Rien n’a été restauré/);
    expect(localizedJob(backup).error).toMatch(/les 2 fichiers de sauvegarde/);
  });

  it('keeps the notes out of the Storage leftovers', () => {
    const others = [job({ id: 'a', leftover: BACKUP_NOTE }), job({ id: 'm', kind: 'move', leftover: '/old' })];
    render(<StoragePanels outside={[]} leftovers={[]} otherLeftovers={others} data={{ library: [], backups: [] } as never} />);
    expect(screen.getByText('Goose: /old')).toBeInTheDocument();
    expect(screen.queryByText(/left out/)).toBeNull();
  });

  it('counts them on the backup versions and in the restore preview', async () => {
    render(<SaveBackupsSection game={game} onNotify={noop} />);
    expect(await screen.findByText(/5 files · 2 left out/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Restore…' }));
    expect(await screen.findByText(/4 files can’t be restored/)).toBeInTheDocument();
    cleanup();
    render(<BackupTable game={game} onNotify={noop} />);
    expect(await screen.findByText('5 (2 left out)')).toBeInTheDocument();
  });
});
