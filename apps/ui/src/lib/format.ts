import i18n from './i18n';

/**
 * Locale-aware formatting in one module (issue #39), all over `Intl`.
 * Every helper takes an explicit locale or defaults to the current i18n
 * language, so tests pin a locale and components follow the language
 * setting live. The pseudo-locale formats as English.
 */
export function currentLocale(): string {
  const lang = i18n.language || 'en';
  if (lang === 'en-XA') return 'en';
  try {
    // Throws on a malformed tag; fall back to English then.
    void new Intl.NumberFormat(lang);
    return lang;
  } catch {
    return 'en';
  }
}

const BYTE_UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'] as const;

/**
 * Decimal sizes like file managers on Linux ("1.4 GB", "820 MB").
 * English output is byte-identical to the hand-rolled formatter this
 * replaces; other locales localize the number (fr: comma decimal).
 */
export function formatBytes(n?: number, locale: string = currentLocale()): string {
  if (!n || n <= 0) return '';
  let i = 0;
  let v = n;
  while (v >= 1000 && i < BYTE_UNITS.length - 1) {
    v /= 1000;
    i++;
  }
  const frac = v >= 100 || i === 0 ? 0 : 1;
  const num = new Intl.NumberFormat(locale, {
    minimumFractionDigits: frac,
    maximumFractionDigits: frac,
  }).format(v);
  return `${num} ${BYTE_UNITS[i]}`;
}

/** Hours from minutes, one decimal (a number, for tooltips to compose). */
export function formatHoursValue(minutes: number): number {
  return Math.round(minutes / 6) / 10;
}

/** Localized hours figure ("1.5 h" in English). */
export function formatHours(minutes: number, locale: string = currentLocale()): string {
  const h = formatHoursValue(minutes);
  const num = new Intl.NumberFormat(locale, { maximumFractionDigits: 1 }).format(h);
  return `${num} h`;
}

/** The room at a place as the dialog says it ("120 GB free" in English). */
export function formatFreeBytes(free: number, locale: string = currentLocale()): string {
  const size = formatBytes(free, locale) || '0 B';
  if (baseLanguage(locale) === 'fr') return `${size} d'espace libre`;
  return `${size} free`;
}

function baseLanguage(locale: string): string {
  return locale.split('-')[0]?.toLowerCase() ?? 'en';
}

/** Localized percent share ("84.1% of players" stays composed by callers). */
export function formatPercentValue(percent: number, locale: string = currentLocale()): string {
  return new Intl.NumberFormat(locale, {
    style: 'percent',
    maximumFractionDigits: 1,
  }).format(percent / 100);
}

/** A calendar date ("Feb 3, 2026" in English). */
export function formatDate(unixSeconds: number, locale: string = currentLocale()): string {
  return new Date(unixSeconds * 1000).toLocaleDateString(locale, {
    month: 'short',
    day: 'numeric',
    year: 'numeric',
  });
}

/** A clock time ("21:04" in English). */
export function formatClock(ms: number, locale: string = currentLocale()): string {
  return new Date(ms).toLocaleTimeString(locale, { hour: '2-digit', minute: '2-digit', hour12: false });
}

/** How long ago (epoch ms): "just now", "5 min ago", "yesterday", "2 mo ago" in English. */
export function formatRelativeAge(ts: number, now: number = Date.now()): string {
  const ms = Math.max(0, now - ts);
  if (ms < 60e3) return i18n.t('game:timeAgo.justNow');
  // Rounded before the limits: 59 min 40 s is "1 h", not "60 min".
  const m = Math.round(ms / 60e3);
  if (m < 60) return i18n.t('game:timeAgo.minutes', { count: m });
  const d = ms / 86400e3;
  // Under a full day it may still be the same date, so never "yesterday".
  if (d < 1) return i18n.t('game:timeAgo.hours', { count: Math.min(23, Math.round(ms / 3600e3)) });
  if (d < 2) return i18n.t('game:timeAgo.yesterday');
  if (d < 30) return i18n.t('game:timeAgo.days', { count: Math.round(d) });
  if (d < 365) return i18n.t('game:timeAgo.months', { count: Math.round(d / 30) });
  return i18n.t('game:timeAgo.years', { count: Math.round(d / 365) });
}

/** Join list parts the locale's way ("a, b and c" in English). */
export function formatList(parts: string[], locale: string = currentLocale()): string {
  if (parts.length <= 1) return parts.join('');
  return new Intl.ListFormat(locale, { style: 'long', type: 'conjunction' }).format(parts);
}

/** Grouped integers ("1,234" in English). */
export function formatCount(n: number, locale: string = currentLocale()): string {
  return new Intl.NumberFormat(locale, { maximumFractionDigits: 0 }).format(n);
}
