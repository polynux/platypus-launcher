// i18n: converted
import { useState } from 'react';
import { Effect } from 'effect';
import { useTranslation } from 'react-i18next';
import { TriangleAlert } from 'lucide-react';
import type { Game, StorePlugin } from '../types';
import { Modal, ModalFoot, ModalHead } from './Modal';
import { Button } from '@/components/ds/button';
import { InstallLocationPicker } from './InstallLocationPicker';
import { LauncherApi } from '../effect/runtime';
import { formatBytes } from '../lib/games';
import { isShort } from '../lib/installLocation';
import { ensureTerms } from '../lib/termsRequest';
import { useInstallSize } from '../lib/installSize';
import { cx } from './ui';
import { useVariant } from '../lib/theme';
import { coreErrMsg } from '../lib/coreError';
import { notify } from '../lib/notify';
import { loginActionFor } from '../lib/storeLogin';

export interface InstallDialogProps {
  game: Game;
  plugin: StorePlugin;
  onClose: () => void;
  /** An install was queued: the library should reload. */
  onChanged: () => void;
  onNotify: (msg: string, kind?: 'ok' | 'err' | 'busy') => void;
}

/** "Install to…": the size of the install and where it goes, before it is queued.
 *  A game with install options picks the place in the options dialog instead. */
export function InstallDialog({ game, plugin, onClose, onChanged, onNotify }: InstallDialogProps) {
  const { t } = useTranslation(['gameOps', 'common']);
  // The install flow belongs to the game structure (issue #168), not the
  // shell: tabs review the size and the location in the dialog. Other
  // themes keep the dialog.
  const tabs = useVariant('game.structure') === 'tabs';
  const size = useInstallSize(game, plugin, true);
  const [folder, setFolder] = useState('');
  const [free, setFree] = useState(-1);
  const [busy, setBusy] = useState(false);
  const total = size.state === 'known' ? size.total : null;
  const short = isShort(total, free);
  // '' is the store's own folder: the button then names none.
  const place = folder.split('/').filter(Boolean).at(-1);

  const install = async () => {
    setBusy(true);
    try {
      if (!(await ensureTerms(game))) return;
      await Effect.runPromise(LauncherApi.installGameTo(game, folder));
      onNotify(t('gameOps:install.queued', { title: game.title }), 'busy');
      onChanged();
      onClose();
    } catch (e) {
      const action = loginActionFor(e, game.source, t('gameOps:install.logIn'));
      if (action) notify.error(coreErrMsg(e), { action });
      else onNotify(coreErrMsg(e), 'err');
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal label={t('gameOps:install.title', { title: game.title })} onClose={onClose} size="md" dismissable={!busy}>
      {tabs ? <ModalHead title={t('gameOps:install.title', { title: game.title })} sub={`${plugin.name}${total ? ` · ${formatBytes(total)}` : ''}`} onClose={onClose} /> : <><h2 className="text-[20px] font-extrabold tracking-tight">{t('gameOps:install.title', { title: game.title })}</h2><p className="mt-1 text-[12.5px] text-text-muted">{plugin.name}</p></>}

      <div className={cx('mt-5 rounded-2xl bg-surface px-4 py-3', tabs ? 'font-sans text-[13px]' : 'font-mono text-hint')}>
        <div className="flex justify-between gap-4">
          <span className="text-text-muted">{t('gameOps:install.sizeLabel')}</span>
          <span className={cx(size.state === 'loading' ? 'text-text-muted' : 'text-text')} data-testid="install-size">
            {size.state === 'loading' ? t('gameOps:install.checking') : size.state === 'unknown' ? t('gameOps:install.unknown') : formatBytes(size.total)}
          </span>
        </div>
        {size.state === 'known' && size.added > 0 && (
          <div className="mt-1.5 flex justify-between gap-4 text-text-muted">
            <span>{t('gameOps:install.addonsLabel')}</span><span>{t('gameOps:install.addedSize', { size: formatBytes(size.added) })}</span>
          </div>
        )}
      </div>

      <div className="mt-5">
        <InstallLocationPicker game={game} store={plugin.name} needBytes={total} value={folder} onChange={(f, fr) => { setFolder(f); setFree(fr); }} disabled={busy} />
      </div>
      {short && (
        <p role="alert" className="mt-3 flex items-center gap-1.5 text-[12.5px] text-danger">
          <TriangleAlert className="h-3.5 w-3.5" /> {t('gameOps:install.short')}
        </p>
      )}

      {tabs ? <ModalFoot>
        <Button variant="neutral" size="sm" disabled={busy} onClick={onClose}>{t('common:cancel')}</Button>
        <Button variant="primary" size="sm" disabled={busy || short} onClick={() => void install()}>{place ? t('gameOps:install.toFolder', { folder: place }) : t('gameOps:install.action')}</Button>
      </ModalFoot> : <div className="mt-6 flex justify-end gap-2.5"><Button variant="neutral" size="sm" disabled={busy} onClick={onClose}>{t('common:cancel')}</Button><Button variant="primary" size="sm" disabled={busy || short} onClick={() => void install()}>{t('gameOps:install.action')}</Button></div>}
    </Modal>
  );
}
