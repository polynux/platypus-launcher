import { describe, it, expect } from 'vitest';
import {
  choiceIsEmpty, isCurrent, pinOf, pinText, samePin, targetOf,
} from './versions';
import i18n from './i18n';
import type { VersionInfo } from '../types';

const t = i18n.t.bind(i18n);

const info = (o: Partial<VersionInfo> = {}): VersionInfo => ({
  channels: [{ id: 'beta', name: 'Beta', requires: 'none', current: true }],
  builds: [{ id: 'b200', name: '2.0.0', source: 'store', available: true, current: false }, { id: 'b300', source: 'archive', available: true, current: true }],
  manual: null, links: [], updateAvailable: false, pinned: null, ledger: [], ...o,
});

describe('version targets', () => {
  it('names a channel or a build', () => {
    expect(targetOf({ kind: 'channel', id: 'beta' })).toEqual({ channel: 'beta' });
    expect(targetOf({ kind: 'build', id: 'b200' })).toEqual({ build: 'b200' });
  });

  it('sends typed text as it was typed, trimmed, in manual.input', () => {
    expect(targetOf({ kind: 'manual', text: '  481 7845\n482 9012 ' })).toEqual({ manual: { input: '481 7845\n482 9012' } });
  });

  it('never has a place for a password', () => {
    for (const c of [{ kind: 'channel', id: 'x' }, { kind: 'build', id: 'y' }, { kind: 'manual', text: 'z' }] as const) {
      expect(JSON.stringify(targetOf(c)).toLowerCase()).not.toContain('password');
    }
  });
});

describe('pins', () => {
  it('pins builds and channels but not typed text', () => {
    expect(pinOf({ kind: 'build', id: 'b1' })).toEqual({ kind: 'build', id: 'b1' });
    expect(pinOf({ kind: 'channel', id: 'beta' })).toEqual({ kind: 'channel', id: 'beta' });
    expect(pinOf({ kind: 'manual', text: 'x' })).toBeNull();
  });

  it('compares pins', () => {
    expect(samePin(null, undefined)).toBe(true);
    expect(samePin({ kind: 'build', id: 'a' }, { kind: 'build', id: 'a' })).toBe(true);
    expect(samePin({ kind: 'build', id: 'a' }, { kind: 'channel', id: 'a' })).toBe(false);
    expect(samePin({ kind: 'build', id: 'a' }, null)).toBe(false);
  });

  it('labels a pin with the listed name when there is one', () => {
    expect(pinText(t, { kind: 'build', id: 'b200' }, info())).toBe('build 2.0.0');
    expect(pinText(t, { kind: 'build', id: 'zzz' }, info())).toBe('build zzz');
    expect(pinText(t, { kind: 'channel', id: 'beta' }, info())).toBe('channel Beta');
    expect(pinText(t, { kind: 'channel', id: 'gone' })).toBe('channel gone');
  });
});

describe('choices', () => {
  it('knows when the choice is what is installed', () => {
    expect(isCurrent(info(), { kind: 'channel', id: 'beta' })).toBe(true);
    expect(isCurrent(info(), { kind: 'build', id: 'b300' })).toBe(true);
    expect(isCurrent(info(), { kind: 'build', id: 'b200' })).toBe(false);
    expect(isCurrent(info(), { kind: 'manual', text: 'b300' })).toBe(false);
    expect(isCurrent(info(), null)).toBe(false);
  });

  it('an empty typed value is no choice', () => {
    expect(choiceIsEmpty(null)).toBe(true);
    expect(choiceIsEmpty({ kind: 'manual', text: '  \n' })).toBe(true);
    expect(choiceIsEmpty({ kind: 'manual', text: 'b2' })).toBe(false);
    expect(choiceIsEmpty({ kind: 'build', id: 'b2' })).toBe(false);
  });
});
