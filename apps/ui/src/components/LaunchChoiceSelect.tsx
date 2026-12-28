// i18n: converted
import { useEffect, useState } from 'react';
import { Effect } from 'effect';
import { useTranslation } from 'react-i18next';
import type { Game, LaunchChoice } from '../types';
import { LauncherApi } from '../effect/runtime';
import { coreErrMsg } from '../lib/coreError';
import { choiceText } from '../lib/launchChoice';
import { ErrorNotice } from './ErrorNotice';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from './ds/select';

/** The game's launch entries (protocol 1.28) and the saved pick, "" for the
 *  store's default. Fewer than two entries: there is nothing to show. */
export function useLaunchChoices(game: Game) {
  const [choices, setChoices] = useState<LaunchChoice[]>([]);
  const [picked, setPicked] = useState('');
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    let live = true;
    setChoices([]);
    setError(null);
    Effect.runPromise(LauncherApi.getLaunchChoices(game)).then(
      (c) => { if (live && c) { setChoices(c.choices); setPicked(c.picked ?? ''); } },
      () => {}, // a store that can't say: no choice to offer
    );
    return () => { live = false; };
  }, [game.id, game.is_installed]); // eslint-disable-line react-hooks/exhaustive-deps
  const pick = (id: string) => {
    setError(null);
    Effect.runPromise(LauncherApi.setLaunchChoice(game.id, id)).then(() => setPicked(id), (e) => setError(coreErrMsg(e)));
  };
  return { choices, picked, pick, error };
}

/** Radix forbids '' as an item's value: the store's default is a pick of its own. */
const STORE_DEFAULT = '__store_default__';

/** The "Version to launch" select of the game's settings. It saves at once:
 *  the pick is the core's, not one of the settings the form saves. */
export function LaunchChoiceSelect({ choices, picked, pick, error, className }: ReturnType<typeof useLaunchChoices> & { className?: string }) {
  const { t } = useTranslation('gameSettings');
  return (
    <>
      <Select value={picked || STORE_DEFAULT} onValueChange={(v) => pick(v === STORE_DEFAULT ? '' : v)}>
        <SelectTrigger aria-label={t('gameSettings:launch.choiceLabel')} className={className}><SelectValue /></SelectTrigger>
        <SelectContent>
          <SelectItem value={STORE_DEFAULT}>{t('gameSettings:launch.choiceDefault')}</SelectItem>
          {choices.map((c) => <SelectItem key={c.id} value={c.id}>{choiceText(c)}</SelectItem>)}
        </SelectContent>
      </Select>
      {error && <ErrorNotice className="mt-1.5" message={error} fallback={t('gameSettings:launch.choiceError')} />}
    </>
  );
}
