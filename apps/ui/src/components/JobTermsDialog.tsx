// i18n: converted
import React, { useEffect, useState } from 'react';
import { Effect } from 'effect';
import { useTranslation } from 'react-i18next';
import type { Job } from '../types';
import { Modal, ModalFoot, ModalHead } from './Modal';
import { Button } from '@/components/ds/button';
import { LauncherApi } from '../effect/runtime';
import { ErrorNotice } from './ErrorNotice';
import { coreErrMsg } from '../lib/coreError';

export interface JobTermsDialogProps {
  /** A running job waiting on its licence (job.terms, protocol 1.26). */
  job: Job;
  /** The user answered (and the core took it). */
  onDone: () => void;
}

/** The licence a store client shows in the middle of an install: its text,
 *  then "I accept" or Refuse. Refusing cancels the install. Platypus never
 *  accepts for the user, and closing the dialog refuses. */
export function JobTermsDialog({ job, onDone }: JobTermsDialogProps) {
  const { t } = useTranslation('common');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const terms = job.terms ?? [];

  const answer = async (accept: boolean) => {
    setBusy(true);
    setError(null);
    try {
      await Effect.runPromise(LauncherApi.answerJobTerms(job.id, accept));
      onDone();
    } catch (e) {
      setError(coreErrMsg(e));
    } finally {
      setBusy(false);
    }
  };
  const refuse = () => void answer(false);

  return (
    <Modal label={t('common:jobTerms.dialogLabel', { title: job.title })} onClose={refuse} size="md" dismissable={false}>
      <div className="-m-7">
      <ModalHead title={t('common:jobTerms.heading', { title: job.title })} onClose={refuse} disabled={busy} />
      <div className="p-5">
      <p className="mt-1 text-[12.5px] text-text-muted">
        {t('common:jobTerms.intro', { title: job.title })}
      </p>
      <ul className="mt-5 space-y-3">
        {terms.map((term) => (
          <li key={`${term.id}@${term.version}`} className="rounded-2xl bg-surface px-4 py-3">
            <span className="block text-[13px] text-text">{term.title || term.id}</span>
            <span className="block font-mono text-hint text-text-muted">{t('common:terms.version', { version: term.version })}</span>
            <div
              className="mt-3 max-h-64 overflow-y-auto whitespace-pre-wrap break-words text-[12.5px] text-text-muted"
              tabIndex={0}
              aria-label={term.title || term.id}
            >
              {term.text}
            </div>
          </li>
        ))}
      </ul>
      {error && (
        <ErrorNotice className="mt-4" message={error} fallback={t('common:jobTerms.error')} />
      )}
      </div>
      <ModalFoot>
        <Button variant="ghost" disabled={busy} onClick={refuse}>{t('common:jobTerms.refuse')}</Button>
        <Button variant="primary" disabled={busy} onClick={() => void answer(true)}>{t('common:terms.accept')}</Button>
      </ModalFoot>
      </div>
    </Modal>
  );
}

/** Which licence a job waits on: the job and its term versions. */
const termsKey = (job: Job) => `${job.id}:${(job.terms ?? []).map((t) => `${t.id}@${t.version}`).join(',')}`;

const waitsOnTerms = (job: Job) => job.state === 'running' && (job.terms?.length ?? 0) > 0;

/** Shows the licence of the first running job that waits on one. Licences
 *  answered here aren't shown again while the core catches up; once it did,
 *  the answer is forgotten: Retry runs the same job and asks again. */
export function JobTermsHost({ jobs }: { jobs: Job[] }) {
  const [answered, setAnswered] = useState<string[]>([]);
  useEffect(() => {
    const waiting = answered.filter((key) => jobs.some((j) => waitsOnTerms(j) && termsKey(j) === key));
    if (waiting.length < answered.length) setAnswered(waiting);
  }, [jobs, answered]);
  const job = jobs.find((j) => waitsOnTerms(j) && !answered.includes(termsKey(j)));
  if (!job) return null;
  const key = termsKey(job);
  return <JobTermsDialog key={key} job={job} onDone={() => setAnswered((keys) => [...keys, key])} />;
}
