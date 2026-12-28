// i18n: converted
import { useEffect, useRef, useState } from 'react';
import { Effect } from 'effect';
import { useTranslation } from 'react-i18next';
import type { Game, LaunchChoices } from '../types';
import { LauncherApi } from '../effect/runtime';
import { coreErrMsg } from '../lib/coreError';
import { setLaunchChoiceHost, type LaunchChoiceRequest } from '../lib/launchChoice';
import { Badge } from './ds/badge';
import { Button } from './ds/button';
import { ToggleGroup, ToggleGroupItem } from './ds/toggle-group';
import { ErrorNotice } from './ErrorNotice';
import { Modal, ModalFoot, ModalHead } from './Modal';

/** Asks which of a game's launch entries to start (protocol 1.28): the store's
 *  own list, the first one picked, its default marked when it names one.
 *  "Remember" saves the pick before the launch (the store's default as such,
 *  whichever entry that is later); one that can't be saved says so and
 *  launches nothing yet. */
export function LaunchChoiceDialog({ game, choices, onDone }: {
  game: Game;
  choices: LaunchChoices;
  /** The entry to start, or null on cancel. */
  onDone: (id: string | null) => void;
}) {
  const { t } = useTranslation(['game', 'common']);
  const [id, setId] = useState(choices.default || choices.choices[0].id);
  const [remember, setRemember] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const list = useRef<HTMLDivElement>(null);
  const cancel = () => { if (!busy) onDone(null); };

  const launch = async () => {
    setBusy(true);
    setError(null);
    try {
      if (remember) await Effect.runPromise(LauncherApi.setLaunchPick(game.id, id === choices.default ? { kind: 'default' } : { kind: 'entry', id }));
      onDone(id);
    } catch (e) {
      setError(coreErrMsg(e));
      setBusy(false);
    }
  };

  return (
    <Modal
      label={t('game:launchChoice.title')}
      onClose={cancel}
      onOpenAutoFocus={(e) => {
        e.preventDefault();
        list.current?.querySelector<HTMLElement>('[data-state=on]')?.focus();
      }}
    >
      <div className="-m-7">
        <ModalHead title={t('game:launchChoice.title')} sub={game.title} onClose={cancel} disabled={busy} />
        <div className="p-5">
          <ToggleGroup
            ref={list}
            type="single"
            orientation="vertical"
            aria-orientation="vertical" // the app's arrow keys read the axis here
            value={id}
            onValueChange={(v) => v && setId(v)}
            aria-label={t('game:launchChoice.group', { title: game.title })}
            className="flex-col flex-nowrap"
          >
            {choices.choices.map((c) => (
              <ToggleGroupItem key={c.id} value={c.id} disabled={busy} className="w-full justify-between gap-3 rounded-xl px-3 py-2.5 text-left">
                <span className="min-w-0">
                  <span className="block truncate">{c.label}</span>
                  {c.detail && <span className="mt-0.5 block truncate text-[12px] font-normal opacity-75">{c.detail}</span>}
                </span>
                {c.id === choices.default && <Badge>{t('game:launchChoice.default')}</Badge>}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
          <label className="mt-4 flex items-start gap-2.5 text-[12.5px] leading-snug text-text-body">
            <input type="checkbox" checked={remember} disabled={busy} onChange={(e) => setRemember(e.target.checked)} className="mt-0.5 h-3.5 w-3.5 accent-accent" />
            <span>
              {t('game:launchChoice.remember')}
              <span className="block text-[12px] text-text-muted">{t('game:launchChoice.rememberHint')}</span>
            </span>
          </label>
          {error && <ErrorNotice className="mt-3" message={error} fallback={t('game:launchChoice.saveError')} />}
        </div>
        <ModalFoot>
          <Button variant="ghost" disabled={busy} onClick={cancel}>{t('common:cancel')}</Button>
          <Button variant="primary" disabled={busy} onClick={() => void launch()}>{t('game:launchChoice.launch')}</Button>
        </ModalFoot>
      </div>
    </Modal>
  );
}

/** Shows the launch entry dialog for every Play (lib/launchChoice). One
 *  request at a time: a new one answers the open one with a cancel. */
export function LaunchChoiceHost() {
  const [req, setReq] = useState<LaunchChoiceRequest | null>(null);
  const current = useRef<LaunchChoiceRequest | null>(null);

  useEffect(() => setLaunchChoiceHost((next) => {
    current.current?.done(null);
    current.current = next;
    setReq(next);
  }), []);

  if (!req) return null;
  return (
    <LaunchChoiceDialog
      key={req.game.id}
      game={req.game}
      choices={req.choices}
      onDone={(id) => {
        current.current = null;
        setReq(null);
        req.done(id);
      }}
    />
  );
}
