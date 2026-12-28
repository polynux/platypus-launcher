import { Effect } from 'effect';
import type { Game, LaunchChoice, LaunchChoices } from '../types';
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
const picked = new Map<string, string>();

/** The game with the entry its last Play picked, if it asked for one. */
export function withPickedChoice(game: Game): Game {
  const id = picked.get(game.id);
  return id ? { ...game, launch_choice: id } : game;
}

/** The game to launch at Play: asks which entry to start when it has several
 *  and Play is to ask. Null when they cancel. A store that can't
 *  list its entries never keeps the game from starting. */
export async function chooseLaunch(game: Game): Promise<Game | null> {
  picked.delete(game.id);
  let choices: LaunchChoices | undefined;
  try {
    choices = await Effect.runPromise(LauncherApi.getLaunchChoices(game));
  } catch { /* nothing to ask */ }
  if (!choices || choices.choices.length < 2 || choices.pick.kind !== 'ask' || !host) return game;
  const asked = choices;
  const id = await new Promise<string | null>((resolve) => host?.({ game, choices: asked, done: resolve }));
  if (id === null) return null;
  picked.set(game.id, id);
  return withPickedChoice(game);
}

/** An entry on one line: the store's text and its hint. */
export const choiceText = (c: LaunchChoice) => (c.detail ? `${c.label} · ${c.detail}` : c.label);
