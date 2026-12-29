// The notice shown when the app runs without Chromium's sandbox. An AppImage
// can't carry the setuid helper, so where the system also blocks user
// namespaces (Ubuntu 24.04+, issue #223) packaging/AppRun adds --no-sandbox: without
// it Chromium would stop before any window. The pages Platypus shows, store
// pages included, are then no longer isolated from the user's files, so the
// user is told and decides. Quit is the default.
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import path from 'node:path';

/** Present in userData once the user chose not to be asked again, until a sandboxed start. */
export const ACCEPTED_FILE = 'no-sandbox-accepted';

/** True when AppArmor is what blocks user namespaces (Ubuntu 24.04+). */
export function appArmorBlocks(read: (p: string) => string = (p) => readFileSync(p, 'utf8')): boolean {
  try {
    return read('/proc/sys/kernel/apparmor_restrict_unprivileged_userns').trim() === '1';
  } catch {
    return false; // no such setting on this kernel
  }
}

/** Whether to go on without the sandbox: an earlier "don't ask again", or the user's answer now. */
export async function acceptNoSandbox(userData: string, ask: () => Promise<{ accepted: boolean; remember: boolean }>): Promise<boolean> {
  const file = path.join(userData, ACCEPTED_FILE);
  if (existsSync(file)) return true;
  const { accepted, remember } = await ask();
  if (accepted && remember) {
    try {
      mkdirSync(userData, { recursive: true });
      writeFileSync(file, '');
    } catch {
      // Not stored (a read-only or full disk): the app starts, and asks again next time.
    }
  }
  return accepted;
}

/** A sandboxed start: if the system blocks the sandbox again later, that is news worth asking about. */
export function forgetNoSandbox(userData: string): void {
  try {
    rmSync(path.join(userData, ACCEPTED_FILE), { force: true });
  } catch {
    // A read-only folder keeps the old answer.
  }
}
