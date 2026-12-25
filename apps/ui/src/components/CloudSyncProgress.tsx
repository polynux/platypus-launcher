// i18n: converted
import { useEffect, useState } from 'react';
import { Effect } from 'effect';
import { useTranslation } from 'react-i18next';
import { RefreshCw, X } from 'lucide-react';
import { LauncherApi, onCloud } from '../effect/runtime';
import { coreErrMsg } from '../lib/coreError';
import { cx } from './ui';

export interface CloudProgress { phase?: string; done: number; total: number }

/** The game's running cloud sync, as far as the plugin reports it (files, not
 *  bytes); null when none runs. */
export function useCloudProgress(gameId: string): CloudProgress | null {
  const [last, setLast] = useState<{ gameId: string; progress: CloudProgress } | null>(null);
  useEffect(() => {
    let job: string | undefined;
    let canceled: string | undefined;
    const off = onCloud((e) => {
      if (e.game_id !== gameId) return;
      if (e.kind !== 'progress') {
        // Every other kind of event ends the sync, but a plugin slow to stop
        // still reports on the download that was canceled. (A canceled upload
        // stays owed and comes back under the same id.)
        if (e.kind === 'canceled') canceled = job;
        setLast(null);
        return;
      }
      job = e.job_id;
      if (job && job === canceled && e.phase !== 'upload') return;
      setLast({ gameId, progress: { phase: e.phase, done: e.done ?? 0, total: e.total ?? 0 } });
    });
    // The end of this sync goes unseen while another game is on the page.
    return () => { off(); setLast(null); };
  }, [gameId]);
  // Another game's sync never shows, not even for the first frame after a switch.
  return last?.gameId === gameId ? last.progress : null;
}

/** One line for a running sync: what it does, how far it is, and Cancel. The
 *  launch waits for a download, so it must never look stuck. */
export function CloudSyncProgress({ gameId, progress, onRefresh, onError, className }: {
  gameId: string;
  progress: CloudProgress | null;
  /** Reads the game's cloud state again. The core announces a sync's end just
   *  before it frees the game, so a read on that event can still say busy. */
  onRefresh: () => void;
  onError: (message: string) => void;
  className?: string;
}) {
  const { t } = useTranslation('cloud');
  const label = progress?.phase === 'download' ? t('cloud:sync.download')
    : progress?.phase === 'upload' ? t('cloud:sync.upload')
      : progress?.phase === 'check' ? t('cloud:sync.check') : t('cloud:sync.other');
  const waiting = progress == null;
  useEffect(() => {
    if (!waiting) return;
    const id = setInterval(onRefresh, 2000);
    return () => clearInterval(id);
  }, [waiting, onRefresh]);
  const cancel = () => {
    Effect.runPromise(LauncherApi.cancelCloudSync(gameId)).catch((e) => onError(coreErrMsg(e)));
  };
  return (
    <span className={cx('inline-flex items-center gap-1.5 text-[13px] text-text-muted', className)}>
      <span role="status" className="inline-flex items-center gap-1.5">
        <RefreshCw className="h-3.5 w-3.5 animate-spin" aria-hidden />
        {label}
        {/* One file has nothing to count: "0/1" until it is over. */}
        {progress && progress.total > 1 && <span className="tabular-nums">{progress.done}/{progress.total}</span>}
      </span>
      <button
        type="button"
        onClick={cancel}
        aria-label={t('cloud:panel.cancelSync')}
        title={t('cloud:panel.cancelSync')}
        className="grid size-6 place-items-center rounded-md transition hover:bg-surface-strong hover:text-text focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus"
      >
        <X className="h-3.5 w-3.5" aria-hidden />
      </button>
    </span>
  );
}
