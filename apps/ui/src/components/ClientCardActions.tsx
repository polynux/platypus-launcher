// i18n: converted
// The store-client row of a plugin card (protocol 1.25): for a wine-client
// store whose plugin names its standalone client, Set up while the client
// prefix is missing and Open once it is there, so the user can sign into
// the client with no game to launch from. A plugin that reads its library
// through its client (protocol 1.27) gets Refresh library beside it. Both the
// classic card and the Atlas detail render this.
import { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Effect } from 'effect';
import { Loader2, Play, RefreshCw } from 'lucide-react';
import type { ClientState, Job, StorePlugin } from '../types';
import { LauncherApi, onJobs, onSession } from '../effect/runtime';
import { onEvent } from '../effect/bridge';
import { offers } from '../lib/capabilities';
import { coreErrMsg, noticeText } from '../lib/coreError';
import { Button } from '@/components/ds/button';
import { ClientSetupAction } from './ClientSetupAction';
import { cx } from './ui';

/** The plugin card's client row: Set up / Open for a wine-client store. */
export function ClientCardActions({ plugin: p, gameCount, onNotify }: {
  plugin: StorePlugin;
  /** The games the library lists for this store: with some, the user has signed in already. */
  gameCount: number;
  onNotify?: (msg: string, kind?: 'ok' | 'err' | 'busy') => void;
}) {
  const { t } = useTranslation(['plugins', 'game', 'errors']);
  const [state, setState] = useState<ClientState | null>(null);
  const [busy, setBusy] = useState(false);
  const [asking, setAsking] = useState(false);
  // onJobs fires on every progress tick; only a state change of this
  // client's own rows refetches (the setup job appeared, moved or left, or
  // a clientRun hold flipped).
  const keys = useRef<string>('');

  const refresh = useCallback(() => {
    if (p.status !== 'ready' || !offers(p, 'launch')) {
      setState(null);
      return;
    }
    Effect.runPromise(LauncherApi.clientState(p.id))
      .then(setState)
      .catch(() => {
        // Keep the last known state: the card's other rows still work when
        // the client check can't reach the plugin right now.
      });
  }, [p]);

  useEffect(() => {
    refresh();
  }, [refresh]);
  useEffect(() => {
    const clientId = `p.${p.id}.client`;
    const keyOf = (jobs: Job[]) => {
      const setup = jobs.find((j) => j.game_id === clientId);
      const setupKey = setup ? setup.state : 'none';
      const holds = jobs
        .filter((j) => j.source === p.id && (j.state === 'queued' || j.state === 'running' || j.state === 'paused') &&
          (j.kind === 'install' || j.kind === 'update' || j.kind === 'uninstall'))
        .map((j) => j.id)
        .sort()
        .join(',');
      return `${setupKey}|${holds}`;
    };
    const offJobs = onJobs((jobs) => {
      const key = keyOf(jobs);
      if (key !== keys.current) {
        keys.current = key;
        refresh();
      }
    });
    // A game launch or stop through this client's prefix flips the running
    // note; other sources' sessions don't touch the card.
    const offSession = onSession((ev) => {
      if (ev.game_id.startsWith(`p.${p.id}.`)) refresh();
    });
    // The client opened from this card ended (closed, or restarted into an
    // update), or a library refresh started or ended: neither is a session,
    // so the core says so with its own event.
    const offClient = onEvent<string>('client', (source) => {
      if (source === p.id) refresh();
    });
    return () => {
      offJobs();
      offSession();
      offClient();
    };
  }, [p, refresh]);

  const open = () => {
    setBusy(true);
    Effect.runPromise(LauncherApi.openClient(p.id))
      .then((n) => onNotify?.(noticeText(n)))
      .catch((err) => onNotify?.(coreErrMsg(err), 'err'))
      .finally(() => {
        setBusy(false);
        refresh();
      });
  };

  const refreshLibrary = () => {
    setAsking(true);
    Effect.runPromise(LauncherApi.refreshClientLibrary(p.id))
      .catch((err) => onNotify?.(coreErrMsg(err), 'err'))
      .finally(() => {
        setAsking(false);
        refresh();
      });
  };

  if (state == null || !state.supported) return null;
  if (!state.setUp) {
    return (
      <ClientSetupAction
        client={p.name}
        source={p.id}
        message={null}
        job={state.setupJob ?? undefined}
        onNotify={onNotify}
        showButton
      />
    );
  }
  const held = busy || asking || state.running || state.clientRunBusy || state.refreshing;
  return (
    <div className="flex flex-col items-start gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <Button variant="primary" size="sm" onClick={open} disabled={held}>
          {busy ? <Loader2 className="h-4 w-4 animate-spin" aria-hidden /> : <Play className="h-4 w-4" aria-hidden />}
          <span>{busy ? t('plugins:client.opening', { client: p.name }) : t('plugins:client.open', { client: p.name })}</span>
        </Button>
        {state.canRefresh && (
          <Button variant="neutral" size="sm" onClick={refreshLibrary} disabled={held}>
            <RefreshCw className={cx('h-4 w-4', (asking || state.refreshing) && 'animate-spin motion-reduce:animate-none')} aria-hidden />
            <span>{t('plugins:client.refresh')}</span>
          </Button>
        )}
      </div>
      {gameCount === 0 && <p className="text-[12px] leading-relaxed text-text-muted">{t('plugins:client.hint', { client: p.name })}</p>}
      {state.running && (
        <p role="status" className="text-[12px] text-text-muted">{t('errors:client.running', { client: p.name })}</p>
      )}
      {state.refresh && (
        <p role="status" className={cx('text-[12px] leading-relaxed', state.refreshing ? 'text-text-muted' : 'text-attention')}>{noticeText(state.refresh)}</p>
      )}
      {state.clientRunBusy && !state.running && !state.refreshing && (
        <p role="status" className="text-[12px] text-text-muted">{t('plugins:client.busyNote', { client: p.name })}</p>
      )}
    </div>
  );
}
