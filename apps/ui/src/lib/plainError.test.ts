import { describe, expect, it } from 'vitest';
import i18n from './i18n';
import { codedText } from './coreError';
import { errorToastParts, hasDetails, plainError } from './plainError';

const FALLBACK = 'The store plugin didn\'t answer. Try again.';

describe('plainError', () => {
  it('keeps a sentence core wrote for a person', () => {
    expect(plainError('Echo Client is not installed', FALLBACK)).toBe('Echo Client is not installed');
  });

  it('hides JSON-RPC and parameter wording behind the fallback', () => {
    expect(plainError('invalid params: ctx needs os (linux or windows), an absolute installDir', FALLBACK)).toBe(FALLBACK);
    expect(plainError('Cloud saves couldn\'t be checked: -32602 bad request', FALLBACK)).toBe(FALLBACK);
    expect(plainError('json: cannot unmarshal string into Go value', FALLBACK)).toBe(FALLBACK);
    expect(plainError('TypeError: Cannot read properties of undefined', FALLBACK)).toBe(FALLBACK);
  });

  it('hides the core unknown-game size check, but keeps a plugin size-check sentence', () => {
    expect(plainError('size check: unknown game "bulk-0001"', FALLBACK)).toBe(FALLBACK);
    expect(plainError('size check: log in to Echo first', FALLBACK)).toBe('size check: log in to Echo first');
  });

  it('keeps the catalog\'s own "Unknown game" sentences', () => {
    expect(plainError('Unknown game p.echo.1.', FALLBACK)).toBe('Unknown game p.echo.1.');
  });

  it('keeps a translated coded sentence that quotes a raw cause', async () => {
    const raw = 'size check: unknown game "bulk-0002"';
    await i18n.changeLanguage('fr');
    try {
      const text = codedText(raw, 'jobs.sizeCheck', { error: 'unknown game "bulk-0002"' });
      expect(text).toBe('La taille n\'a pas pu être vérifiée : unknown game "bulk-0002"');
      expect(plainError(text, FALLBACK)).toBe(text);
      expect(hasDetails(text, FALLBACK)).toBe(false);
      // The toast says the game's name before it.
      expect(errorToastParts(`Echo : ${text}`, FALLBACK)).toEqual({ title: `Echo : ${text}`, description: undefined });
      // The raw text, and a code the catalog lacks, are still developer text.
      expect(plainError(raw, FALLBACK)).toBe(FALLBACK);
      expect(plainError(codedText(raw, 'no.such.code'), FALLBACK)).toBe(FALLBACK);
    } finally {
      await i18n.changeLanguage('en');
    }
  });

  it('keeps a translated sentence when a shorter one was translated first, or the cause ends in a newline', () => {
    const short = codedText('x', 'jobs.sizeCheck', { error: 'read x' });
    const long = codedText('x', 'jobs.sizeCheck', { error: 'read x: unexpected EOF' });
    expect(short).not.toBe(long);
    expect(plainError(long, FALLBACK)).toBe(long);
    const newline = codedText('x', 'jobs.sizeCheck', { error: 'read y: unexpected EOF\n' });
    expect(plainError(newline, FALLBACK)).toBe(newline.trim());
  });

  it('uses the fallback for an empty message', () => {
    expect(plainError('   ', FALLBACK)).toBe(FALLBACK);
    expect(plainError(undefined, FALLBACK)).toBe(FALLBACK);
  });
});

describe('hasDetails', () => {
  it('offers Details only when the shown sentence differs from the raw text', () => {
    expect(hasDetails('Echo Client is not installed', FALLBACK)).toBe(false);
    expect(hasDetails('invalid params: ctx needs os', FALLBACK)).toBe(true);
    expect(hasDetails('', FALLBACK)).toBe(false);
  });
});
