import { afterEach, describe, expect, it } from 'vitest';
import i18n from './i18n';
import { gameJob, localizedJob } from './jobs';
import type { Job } from '../types';

const job = (o: Partial<Job>): Job => ({ id: 'j', game_id: 'g', kind: 'install', state: 'failed', updated_at: 1, ...o }) as unknown as Job;

describe('gameJob', () => {
  it('drops a failure once a later job for the game succeeded', () => {
    const failed = job({ id: 'a', updated_at: 1, error: 'sign in again' });
    expect(gameJob([failed], 'g')?.id).toBe('a');
    expect(gameJob([failed, job({ id: 'b', state: 'done', updated_at: 2 })], 'g')).toBeUndefined();
    // A retry updates the first job in place: the list order says nothing.
    expect(gameJob([job({ id: 'b', state: 'done', updated_at: 3 }), failed], 'g')).toBeUndefined();
  });

  it('keeps a failure newer than the last success, or with only another game or a backup done since', () => {
    const failed = job({ id: 'a', updated_at: 5 });
    expect(gameJob([job({ id: 'b', state: 'done', updated_at: 2 }), failed], 'g')?.id).toBe('a');
    expect(gameJob([failed, job({ id: 'c', game_id: 'other', state: 'done', updated_at: 9 })], 'g')?.id).toBe('a');
    expect(gameJob([failed, job({ id: 'd', kind: 'backup', state: 'done', updated_at: 9 })], 'g')?.id).toBe('a');
  });

  it('shows the active job first', () => {
    expect(gameJob([job({ id: 'a', updated_at: 9 }), job({ id: 'b', state: 'running', updated_at: 2 })], 'g')?.id).toBe('b');
  });
});

describe('localizedJob', () => {
  afterEach(() => i18n.changeLanguage('en'));

  it('translates a core error and leaves a plugin sentence alone', async () => {
    await i18n.changeLanguage('fr');
    const coded = job({ error: 'Platypus knows no save paths for Game', error_code: 'savebackup.noPaths', error_params: { title: 'Game' } });
    expect(localizedJob(coded).error).toMatch(/^Platypus ne connaît aucun chemin de sauvegarde pour Game/);
    const full = job({ error: 'not enough space in /g: needs 2 GB, 1 GB free', error_code: 'jobs.noSpace', error_params: { dir: '/g', need: '2 GB', free: '1 GB' } });
    expect(localizedJob(full).error).toBe('Pas assez de place dans /g : il faut 2 GB, 1 GB libres.');
    const own = job({ error: 'Ubisoft Connect ne répond pas' });
    expect(localizedJob(own)).toBe(own);
  });
});
