// i18n: converted
import { useEffect, useRef, useState } from 'react';
import { Effect } from 'effect';
import { useTranslation } from 'react-i18next';
import type { Notice, ActivityEvent, CloudPrompt, CloudStatus, Game, LaunchJoin, LaunchPick } from '../types';
import { Button } from './ds/button';
import { Modal, ModalFoot, ModalHead } from './Modal';
import { CloudConflictDialog } from './CloudSavesConflict';
import { LauncherApi, onCloud } from '../effect/runtime';
import { cloudNotice, cloudText } from '../lib/cloud';

type Notify = (msg: string, kind?: 'ok' | 'err' | 'busy') => void;

interface Pending {
  gameId: string;
  title: string;
  kind: CloudPrompt;
  message: string;
  status?: CloudStatus;
  client?: string;
  /** What the stopped launch went by: the answer goes on with that launch. */
  launchPick?: LaunchPick;
  /** The invite it joins: every answer that launches still joins. */
  join?: LaunchJoin;
}

/** Listens for cloud events app-wide: toasts and Activity lines for finished
 *  syncs, and the dialogs for a launch that waits on the user (a conflict, an
 *  unreachable store, the store's client running). It renders nothing else. */
export function CloudSavesHost({
  games, onNotify, onLog, onLaunch,
}: {
  games: Game[];
  /** Runs a launch: the app marks the game as launching and says how it went. */
  onLaunch: (game: Game, op: Effect.Effect<Notice, Error>) => void;
  onNotify: Notify;
  onLog: (e: Omit<ActivityEvent, 'id' | 'ts'>) => void;
}) {
  const [pending, setPending] = useState<Pending | null>(null);
  const { t } = useTranslation('cloud');
  const gamesRef = useRef(games);
  gamesRef.current = games;
  const notifyRef = useRef(onNotify);
  notifyRef.current = onNotify;
  const logRef = useRef(onLog);
  logRef.current = onLog;

  useEffect(
    () =>
      onCloud((e) => {
        const title = gamesRef.current.find((g) => g.id === e.game_id)?.title ?? e.title ?? e.game_id;
        const n = cloudNotice(e, title);
        if (n?.toast) notifyRef.current(n.toast.msg, n.toast.kind);
        // The core records uploads, downloads and conflicts in the persisted
        // feed and pushes them (issues #145, A10): a session-only row here
        // would show each twice. The toast still fires.
        const loggedByCore =
          e.kind === 'pushed' ||
          (e.kind === 'status' && (e.done ?? 0) > 0) ||
          (e.kind === 'prompt' && e.prompt === 'conflict') ||
          (e.kind === 'failed' && e.status?.state === 'conflict');
        if (n?.activity && !loggedByCore) logRef.current({ type: 'cloud', game: e.game_id, ...n.activity });
        // Keyed by id: a prompt is never dropped because the library lacks its game.
        if (e.kind === 'prompt' && e.prompt) {
          setPending({ gameId: e.game_id, title, kind: e.prompt, message: cloudText(e), status: e.status, client: e.client, launchPick: e.launch_pick, join: e.join });
        }
      }),
    [],
  );

  if (!pending) return null;
  const close = () => setPending(null);
  const listed = games.find((g) => g.id === pending.gameId);
  const game = listed && pending.launchPick ? { ...listed, launch_pick: pending.launchPick } : listed;
  const { title, join } = pending;
  // Every action needs the game itself. One that left the library gets a
  // dialog that only says what is pending.
  if (!game) {
    return (
      <Modal label={t('cloud:host.decisionLabel')} onClose={close}>
        <div className="-m-7">
          <ModalHead title={title} onClose={close} />
          <div className="space-y-2 p-5">
            <p className="text-[12.5px] leading-relaxed text-text-muted">{pending.message}</p>
            <p className="text-[12.5px] leading-relaxed text-text-muted">{t('cloud:host.openGame')}</p>
          </div>
          <ModalFoot><Button variant="ghost" onClick={close}>{t('common:close')}</Button></ModalFoot>
        </div>
      </Modal>
    );
  }

  const run = (op: Effect.Effect<Notice, Error>) => {
    close();
    onLaunch(game, op);
  };

  if (pending.kind === 'conflict' && pending.status) {
    return (
      <CloudConflictDialog
        game={game}
        status={pending.status}
        onClose={close}
        onLaunchAnyway={() => run(LauncherApi.launchGameAnyway(game, 'conflict', join))}
        onResolved={(info) => {
          if (info.status?.state === 'conflict') {
            setPending({ ...pending, status: info.status });
            return;
          }
          notifyRef.current(t('cloud:host.settled'), 'ok');
          run(join ? LauncherApi.launchWithArgs(game, join.kind, join.connect ?? '', join.lobbyId ?? '') : LauncherApi.launchGame(game));
        }}
      />
    );
  }

  if (pending.kind === 'client-running') {
    const name = pending.client || t('cloud:reason.someClient');
    return (
      <Modal label={t('cloud:host.clientLabel')} onClose={close}>
        <div className="-m-7">
          <ModalHead title={t('cloud:host.clientRunning', { name })} onClose={close} />
          <p className="p-5 text-[12.5px] leading-relaxed text-text-muted">{pending.message}</p>
          <ModalFoot>
            <Button variant="ghost" onClick={close}>{t('common:cancel')}</Button>
            <Button variant="neutral" onClick={() => run(LauncherApi.launchGameAnyway(game, 'client-running', join))}>{t('cloud:host.launchWithoutSync')}</Button>
            <Button variant="primary" onClick={() => run(LauncherApi.launchGameViaClient(game, join))}>{pending.client ? t('cloud:panel.launchVia', { name }) : t('cloud:host.launchViaClient')}</Button>
          </ModalFoot>
        </div>
      </Modal>
    );
  }

  return (
    <Modal label={t('cloud:host.offlineLabel')} onClose={close}>
      <div className="-m-7">
        <ModalHead title={t('cloud:host.offlineLabel')} onClose={close} />
        <div className="space-y-2 p-5">
          <p className="text-[12.5px] leading-relaxed text-text-muted">{pending.message}</p>
          <p className="text-[12.5px] leading-relaxed text-text-muted">{t('cloud:host.offlineWhy', { title: game.title })}</p>
        </div>
        <ModalFoot>
          <Button variant="ghost" onClick={close}>{t('common:cancel')}</Button>
          <Button variant="primary" onClick={() => run(LauncherApi.launchGameAnyway(game, 'offline', join))}>{t('cloud:host.launchAnyway')}</Button>
        </ModalFoot>
      </div>
    </Modal>
  );
}
