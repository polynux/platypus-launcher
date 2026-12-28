import { Effect } from 'effect';
import type { Game, LaunchChoice, LaunchChoices, LaunchPick } from '../types';
import { LauncherApi } from '../effect/runtime';

/** A request for the user to pick a game's launch entry (protocol 1.28),
 *  answered by the host that shows the dialog (LaunchChoiceHost). */
export interface LaunchChoiceRequest {
  game: Game;
  choices: LaunchChoices;
  /** Called once: the picked entry's id, or null on cancel. */
  done: (id: string | null) => void;
}

let host: ((r: LaunchChoiceRequest) => void) | null = null;

/** The LaunchChoiceHost registers itself; the request goes to it. Returns the unregister. */
export function setLaunchChoiceHost(fn: ((r: LaunchChoiceRequest) => void) | null): () => void {
  host = fn;
  return () => { if (host === fn) host = null; };
}

// The entry picked at each game's last Play, for the answer to a cloud prompt
// that Play ran into: it goes on with that same launch.
const picked = new Map<string, LaunchPick>();

/** The game with the entry its last Play picked, if it asked for one. */
export function withPickedChoice(game: Game): Game {
  const pick = picked.get(game.id);
  return pick ? { ...game, launch_pick: pick } : game;
}

/** The game to launch at Play, with the pick it goes by: the saved one, or the
 *  answer when it has several entries and Play is to ask. The core goes by it
 *  without asking the store again. Null when the user cancels. A store that
 *  can't list its entries never keeps the game from starting. */
export async function chooseLaunch(game: Game): Promise<Game | null> {
  picked.delete(game.id);
  let choices: LaunchChoices;
  try {
    choices = await Effect.runPromise(LauncherApi.getLaunchChoices(game));
  } catch {
    return game; // nothing to ask: the core goes by the saved pick
  }
  let pick = choices.pick;
  if (pick.kind === 'ask' && choices.choices.length > 1 && host) {
    const id = await new Promise<string | null>((resolve) => host?.({ game, choices, done: resolve }));
    if (id === null) return null;
    pick = { kind: 'entry', id };
  }
  picked.set(game.id, pick);
  return withPickedChoice(game);
}

/** An entry on one line: the store's text and its hint. */
export const choiceText = (c: LaunchChoice) => (c.detail ? `${c.label} · ${c.detail}` : c.label);
