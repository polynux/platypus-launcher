import { withoutCodedText } from './coreError';

/** Developer text that never belongs on screen by default: JSON-RPC codes and
 *  parameter checks, decoder and runtime errors, stack positions, and the
 *  core's engine strings (unknown game "x"). */
const DEVELOPER = /invalid params|-3\d{4}|jsonrpc|\bjson:|unmarshal|unexpected end|\bEOF\b|\bnil\b|\bpanic\b|\bundefined\b|TypeError|ReferenceError|NetworkError|Failed to fetch|\bctx\b|\.go:\d+|\bunknown game "/i;

/** The sentence to show for an error message: the message itself when it reads
 *  as a sentence for a person (core's "X is not installed"), otherwise the
 *  fallback. A coded error the catalog already translated is shown as it is,
 *  even when it quotes a raw cause. The raw text stays available behind a
 *  Details disclosure. */
export function plainError(raw: string | null | undefined, fallback: string): string {
  const text = (raw ?? '').trim();
  if (!text) return fallback;
  return DEVELOPER.test(text) && DEVELOPER.test(withoutCodedText(text)) ? fallback : text;
}

/** Whether a raw message differs from what is shown, so Details has something to add. */
export function hasDetails(raw: string | null | undefined, fallback: string): boolean {
  const text = (raw ?? '').trim();
  return text !== '' && plainError(text, fallback) !== text;
}

/** What a save backup or restore left out, from a job's `leftover` note
 *  (internal/app/app_backups.go) as a translated sentence; null for any other
 *  leftover. */
export function saveSkippedNote(
  leftover: string | null | undefined,
  t: (key: string, opts?: Record<string, unknown>) => string,
): string | null {
  const m = (leftover ?? '').match(/^the (backup|restore) left out (\d+) /);
  if (!m) return null;
  return t(m[1] === 'backup' ? 'downloads:atlas.backupLeftOut' : 'downloads:atlas.restoreLeftOut', { count: Number(m[2]) });
}

/** An error toast's title and optional raw description (audit F4, pure for
 *  tests): the message itself, or the fallback with the raw text behind it
 *  when it is developer text. Core errors come translated (codedText). */
export function errorToastParts(
  msg: string,
  fallback: string,
): { title: string; description?: string } {
  const raw = hasDetails(msg, fallback) ? msg : undefined;
  return { title: plainError(msg, fallback), description: raw };
}
