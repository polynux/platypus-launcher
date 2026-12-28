// The Ubisoft plugin's page observer (plugins/ubisoft-connect/bridge): it
// says "sign in again" only for a password form the user would see.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import source from '../../../../plugins/ubisoft-connect/bridge/observer.js?raw';

const w = window as unknown as Record<string, unknown>;
let seen: string[];

/** jsdom lays nothing out: the input says its own size. */
function form({ width = 200, css = '' } = {}): { host: HTMLElement; input: HTMLInputElement } {
  const host = document.createElement('x-login');
  document.body.append(host);
  const inner = document.createElement('x-form');
  host.attachShadow({ mode: 'open' }).append(inner);
  const input = document.createElement('input');
  input.type = 'password';
  input.value = 'secret';
  input.style.cssText = css;
  input.getBoundingClientRect = () => ({ width, height: width ? 30 : 0 }) as DOMRect;
  inner.attachShadow({ mode: 'open' }).append(input);
  return { host, input };
}

beforeEach(() => {
  vi.useFakeTimers();
  seen = [];
  w.__platypus = (data: string) => seen.push(data);
  // eslint-disable-next-line no-new-func -- the plugin's own script, as the core injects it
  new Function(source)();
});

afterEach(() => {
  vi.useRealTimers();
  document.body.replaceChildren();
  for (const k of ['__platypus', '__platypusUbi', '__pbAlive', '__pbSend', 'umpMessage', 'uplayMessage']) delete w[k];
});

describe('the sign-in form', () => {
  it('is reported once, by name only, after three looks', () => {
    form();
    vi.advanceTimersByTime(2500);
    expect(seen).toEqual([]);
    vi.advanceTimersByTime(20_000);
    expect(seen.map((s) => JSON.parse(s))).toEqual([{ d: 'n', n: 'PlatypusSignInForm', p: null }]);
  });

  it.each([
    ['has no size', { width: 0 }],
    ['is display:none', { css: 'display: none' }],
    ['is visibility:hidden', { css: 'visibility: hidden' }],
  ])('is not reported when it %s', (_what, opts) => {
    form(opts);
    vi.advanceTimersByTime(20_000);
    expect(seen).toEqual([]);
  });

  it('is not reported when it goes before the third look', () => {
    const { host } = form();
    vi.advanceTimersByTime(2500);
    host.remove();
    vi.advanceTimersByTime(20_000);
    expect(seen).toEqual([]);
  });

  it('answers the ping meanwhile', () => {
    expect((w.__pbAlive as () => number)()).toBe(1);
  });
});

describe('the library', () => {
  it('passes the index and the name of each executable, and nothing else of it', () => {
    w.umpMessage = () => {};
    (w.umpMessage as (name: string, payload: unknown) => void)('QueryResultGetConnectGameStateInfo', {
      myTicket: 'secret',
      myGamesMap: { 565: { myName: 'Black Flag', myState: 3, myInstallationFolder: 'C:\\AC4', mySpaceId: 'space', myExecutableList: [
        { myIndex: 0, myDescription: 'Singleplayer', myPath: 'C:\\AC4\\AC4BFSP.exe', myArguments: '-ticket=secret' },
        { myIndex: 1, myDescription: 'Multiplayer' },
      ] } },
    });
    expect(seen.map((s) => JSON.parse(s))).toEqual([{ d: 'n', n: 'QueryResultGetConnectGameStateInfo', p: { myGamesMap: { 565: {
      myName: 'Black Flag', myState: 3, myInstallationFolder: 'C:\\AC4',
      myExecutableList: [{ myIndex: 0, myDescription: 'Singleplayer' }, { myIndex: 1, myDescription: 'Multiplayer' }],
    } } } }]);
  });
});
