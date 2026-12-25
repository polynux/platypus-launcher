import { describe, it, expect } from 'vitest';
import i18n from './i18n';
import { agoLabel, cloudNotice, cloudText, describeCounts, fileSize } from './cloud';
import type { CloudEvent } from '../types';

describe('cloud helpers', () => {
  it('describes counts and leaves zeros out', () => {
    expect(describeCounts({ same: 3, download: 0, upload: 1, conflict: 0, unmapped: 0 })).toBe('3 in sync · 1 to upload');
    expect(describeCounts({ same: 0, download: 0, upload: 0, conflict: 0, unmapped: 0 })).toBe('');
    expect(describeCounts({ same: 0, download: 2, upload: 0, conflict: 1, unmapped: 4 })).toBe('2 to download · 1 in conflict · 4 not synced on this device');
  });

  it('prints an empty file as 0 B, small files by exact size, big ones rounded', () => {
    expect(fileSize(0)).toBe('0 B');
    expect(fileSize(3705)).toMatch(/^3\D?705 B$/);
    expect(fileSize(3_700_000)).toBe('3.7 MB');
  });

  it('says how long ago something was checked', () => {
    const now = 1_800_000_000_000;
    expect(agoLabel(now / 1000 - 5, now)).toBe('just now');
    expect(agoLabel(now / 1000 - 300, now)).toBe('5 min ago');
    expect(agoLabel(now / 1000 - 7200, now)).toBe('2 h ago');
    expect(agoLabel(0, now)).toBe('');
  });
});

const ev = (o: Partial<CloudEvent>): CloudEvent => ({ game_id: 'p.echo.tiny', kind: 'status', ...o });

describe('cloudNotice', () => {
  it('toasts and logs a finished push', () => {
    const n = cloudNotice(ev({ kind: 'pushed', message: 'Saved 2 files to the cloud', done: 2 }), 'Echo Tiny');
    expect(n?.toast).toEqual({ msg: '2 save files uploaded · Echo Tiny', kind: 'ok' });
    expect(n?.activity?.detail).toContain('2 save files');
  });

  it('shows a failure as an error and keeps the plugin\'s words', () => {
    const n = cloudNotice(ev({ kind: 'failed', reason: 'unreachable', detail: 'no route to the store' }), 'Echo Tiny');
    expect(n?.toast).toEqual({ msg: 'Echo Tiny: saves not uploaded. no route to the store', kind: 'err' });
  });

  it('sends a conflict found after the game to the game page', () => {
    const status = { state: 'conflict', counts: { same: 0, download: 0, upload: 0, conflict: 1, unmapped: 0 } } as CloudEvent['status'];
    expect(cloudNotice(ev({ kind: 'failed', status }), 'Echo Tiny')?.toast?.msg).toMatch(/changed on this device and in the cloud/);
  });

  it('says every sentence of its own in French, whatever the core wrote', async () => {
    await i18n.changeLanguage('fr');
    try {
      const reasons = ['busy', 'canceled', 'check-failed', 'pull-failed', 'unreachable', 'client-running', 'client-syncs', 'not-uploaded', 'files-changing', 'upload-failed'] as const;
      for (const reason of reasons) {
        const said = cloudText({ reason, message: 'ENGLISH', client: 'Steam' });
        expect(said, reason).not.toMatch(/ENGLISH|cloud:|\{\{/);
        expect(said, reason).toMatch(/[.]$/);
      }
      const failed = cloudNotice(ev({ kind: 'failed', reason: 'upload-failed', detail: 'ENGLISH' }), 't');
      expect(JSON.stringify(failed)).not.toMatch(/ENGLISH/);
      expect(cloudText({ message: 'mots du plugin' })).toBe('mots du plugin');
      expect(cloudNotice(ev({ kind: 'pushed', message: 'ENGLISH', done: 1 }), 't')?.toast?.msg).toBe('1 fichier de sauvegarde envoyé · t');
    } finally {
      await i18n.changeLanguage('en');
    }
  });

  it('is silent for progress and for a status with nothing to say', () => {
    expect(cloudNotice(ev({ kind: 'progress', phase: 'download', done: 1, total: 4 }), 't')).toBeNull();
    expect(cloudNotice(ev({ kind: 'status' }), 't')).toBeNull();
  });

  it('reports what a pre-launch pull downloaded', () => {
    const n = cloudNotice(ev({ kind: 'status', message: 'Downloaded 2 files from the cloud', done: 2 }), 'Echo Tiny');
    expect(n?.toast?.msg).toBe('2 save files downloaded · Echo Tiny');
  });

  it('logs a prompt without a toast: the dialog is the notice', () => {
    const n = cloudNotice(ev({ kind: 'prompt', prompt: 'conflict' }), 'Echo Tiny');
    expect(n?.toast).toBeUndefined();
    expect(n?.activity?.meta).toBe('conflict');
  });

  it('shows a skipped sync as a note, not an error', () => {
    expect(cloudNotice(ev({ kind: 'skipped', reason: 'client-syncs', client: 'Steam' }), 't')?.toast).toEqual({ msg: 't: saves not synced. Steam is running and syncs the saves itself.', kind: 'busy' });
  });
});
