// i18n: converted
import { useEffect, useState } from 'react';
import { Effect } from 'effect';
import { useTranslation } from 'react-i18next';
import type { Game, LaunchChoice, LaunchPick } from '../types';
import { LauncherApi } from '../effect/runtime';
import { coreErrMsg } from '../lib/coreError';
import { choiceText } from '../lib/launchChoice';
import { ErrorNotice } from './ErrorNotice';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from './ds/select';

/** The game's launch entries (protocol 1.28) and what Play does with them.
 *  Fewer than two entries: there is nothing to show. */
export function useLaunchChoices(game: Game) {
  const [choices, setChoices] = useState<LaunchChoice[]>([]);
  const [picked, setPicked] = useState<LaunchPick>({ kind: 'ask' });
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    let live = true;
    setChoices([]);
    setError(null);
    Effect.runPromise(LauncherApi.getLaunchChoices(game)).then(
      (c) => { if (live && c) { setChoices(c.choices); setPicked(c.pick); } },
      () => {}, // a store that can't say: no choice to offer
    );
    return () => { live = false; };
  }, [game.id, game.is_installed]); // eslint-disable-line react-hooks/exhaustive-deps
  const pick = (next: LaunchPick) => {
    setError(null);
    Effect.runPromise(LauncherApi.setLaunchPick(game.id, next)).then(() => setPicked(next), (e) => setError(coreErrMsg(e)));
  };
  return { choices, picked, pick, error };
}

/** A pick as an item's value. An entry's id is the store's: the prefix keeps it
 *  apart from the two others. */
const ENTRY = 'entry:';
const valueOf = (p: LaunchPick) => (p.kind === 'entry' ? ENTRY + p.id : p.kind);
const pickOf = (v: string): LaunchPick => (v.startsWith(ENTRY) ? { kind: 'entry', id: v.slice(ENTRY.length) } : { kind: v === 'default' ? 'default' : 'ask' });

/** The "Version to launch" select of the game's settings. It saves at once:
 *  the pick is the core's, not one of the settings the form saves. */
export function LaunchChoiceSelect({ choices, picked, pick, error, className }: ReturnType<typeof useLaunchChoices> & { className?: string }) {
  const { t } = useTranslation('gameSettings');
  return (
    <>
      <Select value={valueOf(picked)} onValueChange={(v) => pick(pickOf(v))}>
        <SelectTrigger aria-label={t('gameSettings:launch.choiceLabel')} className={className}><SelectValue /></SelectTrigger>
        <SelectContent>
          <SelectItem value="ask">{t('gameSettings:launch.choiceAsk')}</SelectItem>
          <SelectItem value="default">{t('gameSettings:launch.choiceDefault')}</SelectItem>
          {choices.map((c) => <SelectItem key={c.id} value={ENTRY + c.id}>{choiceText(c)}</SelectItem>)}
        </SelectContent>
      </Select>
      {error && <ErrorNotice className="mt-1.5" message={error} fallback={t('gameSettings:launch.choiceError')} />}
    </>
  );
}
