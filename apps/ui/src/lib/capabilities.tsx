import React from 'react';
import type { Game, StorePlugin } from '../types';

/** The capability names Platypus knows (internal/plugins/capabilities.go). A UI
 *  surface names the one it depends on; the compiler catches a typo. */
export type Capability =
  | 'library' | 'install' | 'launch' | 'auth' | 'discard' | 'cloud-saves'
  | 'install-options' | 'versions' | 'verify' | 'move' | 'social' | 'achievements' | 'playtime' | 'redeem' | 'family' | 'settings'
  | 'chat' | 'terms' | 'workshop';

/** Why a surface is unavailable:
 *  - no-plugin: the game doesn't come from a store plugin
 *  - not-offered: the plugin never declared the capability
 *  - switched-off: declared, but off right now (its initialize said so)
 *  - game: on for the plugin, not for this game (its `features` list) */
export type Why = 'no-plugin' | 'not-offered' | 'switched-off' | 'game';

export type Availability =
  | { available: true; why?: undefined; reason?: undefined }
  | { available: false; why: Why; reason?: string };

export interface AvailabilityOptions {
  game?: Game;
  /** What the plugin wrote about this state (e.g. a cloud status message).
   *  Platypus never makes one up; it is kept only where the capability exists. */
  reason?: string;
}

/** User words for a plugin capability id (the Atlas "What it brings" row).
 *  Internal capabilities never reach the user: auth, discard, terms and
 *  settings stay out. Unknown ids fall back to a humanized id. */
const BRING_SKIP = new Set(['auth', 'discard', 'terms', 'settings']);
const BRING_LABEL: Record<string, string> = {
  library: 'Library',
  install: 'Installs',
  launch: 'Launch',
  'cloud-saves': 'Cloud saves',
  'install-options': 'Install options',
  versions: 'Versions',
  verify: 'Verify',
  move: 'Move',
  social: 'Friends',
  achievements: 'Achievements',
  playtime: 'Playtime',
  redeem: 'Redeem codes',
  family: 'Family',
  chat: 'Chat',
  workshop: 'Workshop',
};

/** A capability id in user words, or null when it is internal. (Named
 *  offerLabel: the `offers` name in lib/capabilities is the availability
 *  check.) */
export function offerLabel(id: string): string | null {
  if (BRING_SKIP.has(id)) return null;
  return BRING_LABEL[id] ?? id.replace(/-/g, ' ').replace(/^\w/, (ch) => ch.toUpperCase());
}

/** Whether a UI surface that depends on `capability` should render. It uses
 *  the runtime set (what the plugin offers right now), then the game's own
 *  `features` when it lists some. A game without `features` (null/absent) has
 *  all of the plugin's; an empty list has none. */
export function availability(plugin: StorePlugin | undefined, capability: Capability, opts: AvailabilityOptions = {}): Availability {
  if (!plugin) return { available: false, why: 'no-plugin' };
  if (!plugin.capabilities.includes(capability)) {
    return plugin.declared.includes(capability)
      ? { available: false, why: 'switched-off', ...(opts.reason ? { reason: opts.reason } : {}) }
      : { available: false, why: 'not-offered' };
  }
  const features = opts.game?.features;
  if (features != null && !features.includes(capability)) {
    return { available: false, why: 'game', ...(opts.reason ? { reason: opts.reason } : {}) };
  }
  return { available: true };
}

export const offers = (plugin: StorePlugin | undefined, capability: Capability, opts?: AvailabilityOptions): boolean =>
  availability(plugin, capability, opts).available;

/** Whether the store's own client picks where its games install (a depth flag
 *  of `install`, protocol 1.23): there is no folder to offer. */
export const clientOwnsLocation = (plugin: StorePlugin | undefined): boolean =>
  plugin?.offers?.find((o) => o.name === 'install')?.features?.clientOwnsLocation === true;

/** Renders its children only when the plugin (and game) offers the capability.
 *  When the capability exists but is unavailable and the plugin wrote a reason,
 *  that text stands in; otherwise nothing renders. */
export function CapabilitySurface({
  plugin, capability, game, reason, children,
}: { plugin: StorePlugin | undefined; capability: Capability; game?: Game; reason?: string; children: React.ReactNode }) {
  const a = availability(plugin, capability, { game, reason });
  if (a.available) return <>{children}</>;
  if (a.reason) return <p role="note" className="font-mono text-hint text-white/55">{a.reason}</p>;
  return null;
}
