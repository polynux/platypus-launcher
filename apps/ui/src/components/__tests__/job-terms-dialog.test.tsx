import React from 'react';
import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, fireEvent, screen, waitFor } from '@testing-library/react';
import { Effect } from 'effect';
import type { Job } from '../../types';
import i18n from '../../lib/i18n';

const api = vi.hoisted(() => ({ answerJobTerms: vi.fn() }));

vi.mock('../../effect/runtime', () => ({
  LauncherApi: new Proxy(api, {
    get: (t, k: string) => (...args: unknown[]) => Effect.tryPromise({
      try: async () => (t as Record<string, (...a: unknown[]) => unknown>)[k](...args),
      catch: (e) => (e instanceof Error ? e : new Error(String(e))),
    }),
  }),
}));

import { JobTermsDialog, JobTermsHost } from '../JobTermsDialog';

const job = {
  id: 'job-1', kind: 'install', source: 'ubisoft-connect', title: 'Echo Ubi', state: 'running',
  terms: [{ id: 'eula', title: 'Ubisoft licence (eula)', version: '3', text: 'Be nice.\nSecond line.' }],
} as Job;

beforeEach(() => {
  vi.clearAllMocks();
  api.answerJobTerms.mockResolvedValue(undefined);
});

describe('JobTermsDialog', () => {
  it('shows the licence text with its version', () => {
    render(<JobTermsDialog job={job} onDone={() => {}} />);
    expect(screen.getByText('Ubisoft licence (eula)')).toBeInTheDocument();
    expect(screen.getByText('version 3')).toBeInTheDocument();
    expect(screen.getByLabelText('Ubisoft licence (eula)')).toHaveTextContent('Be nice. Second line.');
  });

  it('accepts only when the user says so', async () => {
    const onDone = vi.fn();
    render(<JobTermsDialog job={job} onDone={onDone} />);
    expect(api.answerJobTerms).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'I accept' }));
    await waitFor(() => expect(onDone).toHaveBeenCalled());
    expect(api.answerJobTerms).toHaveBeenCalledWith('job-1', true);
  });

  it('refusing answers no (the core cancels the install)', async () => {
    const onDone = vi.fn();
    render(<JobTermsDialog job={job} onDone={onDone} />);
    fireEvent.click(screen.getByRole('button', { name: 'Refuse' }));
    await waitFor(() => expect(onDone).toHaveBeenCalled());
    expect(api.answerJobTerms).toHaveBeenCalledWith('job-1', false);
  });

  it('a failed answer says why and keeps the dialog open', async () => {
    api.answerJobTerms.mockRejectedValue(new Error("this download isn't waiting for a licence any more"));
    const onDone = vi.fn();
    render(<JobTermsDialog job={job} onDone={onDone} />);
    fireEvent.click(screen.getByRole('button', { name: 'I accept' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('licence');
    expect(onDone).not.toHaveBeenCalled();
  });

  it('speaks French', async () => {
    await i18n.changeLanguage('fr');
    try {
      render(<JobTermsDialog job={job} onDone={() => {}} />);
      expect(screen.getByText('Licence pour Echo Ubi')).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Refuser' })).toBeInTheDocument();
      expect(screen.getByRole('button', { name: "J'accepte" })).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage('en');
    }
  });
});

describe('JobTermsHost', () => {
  it('shows a running job waiting on its licence, once', async () => {
    const other = { ...job, id: 'job-0', terms: undefined } as Job;
    const { rerender } = render(<JobTermsHost jobs={[other, job]} />);
    fireEvent.click(screen.getByRole('button', { name: 'I accept' }));
    await waitFor(() => expect(screen.queryByRole('button', { name: 'I accept' })).not.toBeInTheDocument());
    rerender(<JobTermsHost jobs={[other, job]} />);
    expect(screen.queryByRole('button', { name: 'I accept' })).not.toBeInTheDocument();
  });

  it('shows nothing for a job that isn\'t running', () => {
    render(<JobTermsHost jobs={[{ ...job, state: 'canceled' } as Job]} />);
    expect(screen.queryByRole('button', { name: 'I accept' })).not.toBeInTheDocument();
  });
});
