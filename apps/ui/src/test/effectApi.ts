import { Effect } from 'effect';

/** A LauncherApi for vi.mock whose methods run the test's own functions, sync
 *  or async, as Effects: what they throw is the Effect's error. */
export const effectApi = <T extends object>(api: T) => new Proxy(api, {
  get: (fns, name: string) => (...args: unknown[]) => Effect.tryPromise({
    try: async () => (fns as Record<string, (...a: unknown[]) => unknown>)[name](...args),
    catch: (e) => (e instanceof Error ? e : new Error(String(e))),
  }),
});
