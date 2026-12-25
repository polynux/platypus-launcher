import type { Game, Job, SourceWarning } from '../types';
import { codedText, noticeText } from './coreError';

/** Optimistic library update applied the moment a job reaches `done`,
 *  before the slower rescan reconciles (FE-4). Install/update mark the
 *  game installed; uninstall marks it removed. Anything else (queued,
 *  running, failed, unknown game) returns the list unchanged. */
export function optimisticGamesAfterJob(games: Game[], job: Job): Game[] {
  if (job.state !== 'done') return games;
  if (job.kind === 'uninstall') {
    let touched = false;
    const next = games.map((g) => {
      if (g.id !== job.game_id || !g.is_installed) return g;
      touched = true;
      return { ...g, is_installed: false };
    });
    return touched ? next : games;
  }
  if (job.kind === 'install' || job.kind === 'update') {
    let touched = false;
    const next = games.map((g) => {
      if (g.id !== job.game_id || g.is_installed) return g;
      touched = true;
      return { ...g, is_installed: true };
    });
    return touched ? next : games;
  }
  return games;
}

/** A job whose core error and leftover note read in the UI's language (plugins
 *  send their own text, which stays as it is). */
export function localizedJob(job: Job): Job {
  const error = job.error && codedText(job.error, job.error_code, job.error_params);
  const leftover = job.leftover && codedText(job.leftover, job.leftover_code, job.leftover_params);
  return error === job.error && leftover === job.leftover ? job : { ...job, error, leftover };
}

/** Whether a canceled job left a partial download to delete (the core's jobs.Downloads). */
export function leavesDownload(kind: Job['kind']): boolean {
  return kind === 'install' || kind === 'update';
}

/** What a queued job waits for: its store's client reading the library
 *  (protocol 1.27), which holds every job of that store. */
export function jobWaitReason(job: Job, warnings: SourceWarning[]): string | undefined {
  const reading = job.state === 'queued' ? warnings.find((w) => w.source === job.source && w.refreshing) : undefined;
  return reading?.notice && noticeText(reading.notice);
}

/** The job a game shows: the active one, else its last failure, until a later
 *  job for the game succeeds (a save backup or restore says nothing about it). */
export function gameJob(jobs: Job[], gameId: string): Job | undefined {
  const own = jobs.filter((j) => j.game_id === gameId);
  const active = own.find((j) => j.state === 'queued' || j.state === 'running' || j.state === 'paused');
  if (active) return active;
  const ended = own.filter((j) => j.state === 'failed' || (j.state === 'done' && j.kind !== 'backup' && j.kind !== 'restore')).sort((a, b) => a.updated_at - b.updated_at);
  const last = ended[ended.length - 1];
  return last?.state === 'failed' ? last : undefined;
}

/** Jobs that count as "finished" for Clear finished (FE-9). */
export function isActiveJob(j: Job): boolean {
  return j.state === 'queued' || j.state === 'running';
}

/** Optimistic clear: drop finished rows immediately; the next jobs event
 *  (or an explicit listJobs refetch) reconciles. */
export function withoutFinishedJobs(jobs: Job[]): Job[] {
  return jobs.filter(isActiveJob);
}
