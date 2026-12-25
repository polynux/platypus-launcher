#!/usr/bin/env node
// i18n key check (issue #39): reports keys used in code but missing from `en`
// (fails), keys in `en` never used (warning), and per-locale completeness
// (informational), and placeholders of a core error's text that the Go call
// passes no value for (fails). Usage: bun run i18n:check [--locales DIR] [--src DIR]
import { readdirSync, readFileSync, statSync } from 'node:fs';
import path from 'node:path';

const root = path.resolve(import.meta.dirname, '..');
const args = process.argv.slice(2);
const opt = (name, fallback) => {
  const i = args.indexOf(name);
  return i >= 0 && args[i + 1] ? args[i + 1] : fallback;
};
const localesDir = path.resolve(opt('--locales', path.join(root, 'src/locales')));
const srcDir = path.resolve(opt('--src', path.join(root, 'src')));
// Core error codes (issue #39, phase 3): --go points at the Go tree whose
// apperr.New/Wrap codes must have errors: keys. It defaults to the repo's
// tree when the UI source is the default too; a fixture --src without an
// explicit --go skips the Go scan so the fixture stays hermetic.
const repoRoot = path.resolve(root, '..', '..');
const defaultSrc = path.resolve(path.join(root, 'src'));
const goOpt = opt('--go', null);
const goDirs = goOpt
  ? [path.resolve(goOpt)]
  : srcDir === defaultSrc
    ? [path.join(repoRoot, 'internal'), path.join(repoRoot, 'cmd')]
    : [];

const PLURAL_SUFFIXES = ['_zero', '_one', '_two', '_few', '_many', '_other'];

function flatten(obj, prefix = '', out = new Map()) {
  for (const [k, v] of Object.entries(obj)) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (v && typeof v === 'object' && !Array.isArray(v)) flatten(v, key, out);
    else out.set(key, v);
  }
  return out;
}

function baseKey(key) {
  for (const s of PLURAL_SUFFIXES) {
    if (key.endsWith(s)) return key.slice(0, -s.length);
  }
  return key;
}

function readCatalog(lang) {
  const out = new Map(); // ns -> Map(flatKey -> value)
  let dir;
  try {
    dir = readdirSync(path.join(localesDir, lang));
  } catch {
    return out;
  }
  for (const f of dir) {
    if (!f.endsWith('.json')) continue;
    const ns = f.slice(0, -5);
    try {
      out.set(ns, flatten(JSON.parse(readFileSync(path.join(localesDir, lang, f), 'utf8'))));
    } catch (err) {
      console.error(`cannot parse ${lang}/${f}: ${err.message}`);
      process.exitCode = 1;
    }
  }
  return out;
}

function walk(dir, files = []) {
  for (const e of readdirSync(dir)) {
    const p = path.join(dir, e);
    if (statSync(p).isDirectory()) {
      if (e === 'locales' || e === 'gen' || e === 'node_modules' || e === 'dist') continue;
      walk(p, files);
    } else if (/\.(ts|tsx)$/.test(e) && !/\.test\.(ts|tsx)$/.test(e) && !/\.slow\.test\.(ts|tsx)$/.test(e)) {
      files.push(p);
    }
  }
  return files;
}

// Fully-qualified keys (docs/translating.md): t('nav:library') or
// t('nav:title.library'). Dynamic keys (t(`downloads:${k}`)) mark their whole
// namespace used; the script cannot verify the dynamic part. Bare keys
// (t('heading')) resolve against the file's useTranslation('ns') default.
const STATIC_RE = /\bt\(\s*(['"])((?:\\\1|(?!\1).)+?)\1/g;
const NS_OPT_RE = /\bt\(\s*(['"])([^'"]+?)\1\s*,\s*\{[^}]*?\bns\s*:\s*(['"])([^'"]+)\3/g;
const DYNAMIC_NS_RE = /\bt\(\s*`([A-Za-z0-9_-]+):\$\{/g;
const HOOK_NS_RE = /useTranslation\(\s*(?:\[([^\]]+)\]|(['"])([^'"]+)\2)?/g;

const used = new Set(); // "ns:base.key"
const dynamicNS = new Set();

for (const f of walk(srcDir)) {
  const src = readFileSync(f, 'utf8');
  const hook = [...src.matchAll(HOOK_NS_RE)];
  // The hook's default namespace: useTranslation('ns') or the first of the list.
  let defNS = '';
  for (const h of hook) {
    if (h[3]) {
      defNS = h[3];
      break;
    }
    if (h[1]) {
      const first = h[1].match(/(['"])([^'"]+)\1/);
      if (first) {
        defNS = first[2];
        break;
      }
    }
  }
  for (const m of src.matchAll(STATIC_RE)) {
    const key = m[2];
    if (key.includes('${')) continue;
    const colon = key.indexOf(':');
    if (colon > 0) used.add(`${key.slice(0, colon)}:${baseKey(key.slice(colon + 1))}`);
    else if (defNS) used.add(`${defNS}:${baseKey(key)}`);
    // Keys without a namespace and without a hook default are skipped: the
    // script cannot tell which namespace they resolve against.
  }
  for (const m of src.matchAll(NS_OPT_RE)) used.add(`${m[4]}:${baseKey(m[2])}`);
  for (const m of src.matchAll(DYNAMIC_NS_RE)) dynamicNS.add(m[1]);
}

const en = readCatalog('en');
const enBases = new Map(); // ns -> Set(base)
for (const [ns, flat] of en) {
  enBases.set(ns, new Set([...flat.keys()].map(baseKey)));
}

// Coded core errors (issue #39, phase 3): every apperr.New/Wrap code in the
// Go tree (test files excluded) is looked up by the UI as errors:<code>, so
// the keys count as used here and must exist in en and in every shipped
// locale (checked below; missing entries fail the run).
function walkGo(dir, files = []) {
  let entries;
  try {
    entries = readdirSync(dir);
  } catch {
    return files;
  }
  for (const e of entries) {
    const p = path.join(dir, e);
    if (statSync(p).isDirectory()) walkGo(p, files);
    else if (e.endsWith('.go') && !e.endsWith('_test.go')) files.push(p);
  }
  return files;
}

// Go source without comments, string contents, or NewNotice's own body.
function bareGo(src) {
  const bare = src.replace(/\/\/.*|\/\*[\s\S]*?\*\/|"(?:\\.|[^"\\\n])*"|`[^`]*`|'(?:\\[^']+|\\'|[^'\\])'/g, (s) => (s[0] === '"' ? '""' : s[0] === '`' ? '``' : ' '));
  return bare.replace(/^func NewNotice\([\s\S]*?^\}/m, 'func NewNotice(');
}

// The composite literal at i, up to the brace that closes it.
function literal(src, i) {
  let depth = 0;
  for (let j = src.indexOf('{', i); j < src.length; j++) {
    if (src[j] === '{') depth++;
    else if (src[j] === '}' && --depth === 0) return src.slice(i, j + 1);
  }
  return src.slice(i);
}

// Go source with comments and string contents blanked out, same length: safe
// to match brackets in, and an index in it is an index in the source.
const blankGo = (src) =>
  src.replace(/\/\/.*|\/\*[\s\S]*?\*\/|"(?:\\.|[^"\\\n])*"|`[^`]*`|'(?:\\[^']+|\\'|[^'\\])'/g, (s) => s.replace(/[^\n]/g, ' '));

// The keys of the map literal that opens at i.
function mapKeys(src, blank, i) {
  let depth = 0;
  let end = i;
  for (; end < blank.length; end++) {
    if (blank[end] === '{') depth++;
    else if (blank[end] === '}' && --depth === 0) break;
  }
  // A key's colon is still there once strings and comments are blanked out.
  return [...src.slice(i, end).matchAll(/"([A-Za-z]\w*)"\s*:/g)].filter((m) => blank[i + m.index + m[0].length - 1] === ':').map((m) => m[1]);
}

// The param names a coded call passes: from the map literal in the call, none
// for nil, from the literal a variable of the same function was last set to and
// the keys added to it since. Null when unreadable.
function paramsOf(src, blank, open) {
  let depth = 0;
  let end = open;
  let last = open + 1; // where the last argument starts
  for (; end < blank.length; end++) {
    if ('([{'.includes(blank[end])) depth++;
    else if (')]}'.includes(blank[end]) && --depth === 0) break;
    else if (blank[end] === ',' && depth === 1 && blank.slice(end + 1).match(/^\s*[^\s)]/)) last = end + 1;
  }
  const arg = blank.slice(last, end).trim().replace(/,$/, '');
  if (arg === 'nil') return [];
  if (arg.startsWith('map[string]string{')) return mapKeys(src, blank, blank.indexOf('{', last));
  if (!/^\w+$/.test(arg)) return null;
  const start = blank.lastIndexOf('\nfunc ', open) + 1;
  const set = [...blank.slice(start, open).matchAll(new RegExp(`\\b${arg}\\s*:?=\\s*map\\[string\\]string\\{`, 'g'))].at(-1);
  if (!set) return null;
  const from = start + set.index;
  const added = [...src.slice(from, open).matchAll(new RegExp(`\\b${arg}\\["(\\w+)"\\]\\s*=(?!=)`, 'g'))].map((m) => m[1]);
  return [...mapKeys(src, blank, from + set[0].length - 1), ...added];
}

const goCodes = new Set();
const goCalls = []; // { code, params, file }
let badNotices = 0;
for (const dir of goDirs) {
  for (const f of walkGo(dir)) {
    const src = readFileSync(f, 'utf8');
    const blank = blankGo(src);
    for (const m of src.matchAll(/(?:apperr\.(?:New|Wrap)|\bNewNotice)\(\s*"([A-Za-z0-9.]+)"/g)) {
      goCodes.add(m[1]);
      const params = paramsOf(src, blank, m.index + m[0].indexOf('('));
      if (params && m[0].startsWith('apperr.Wrap')) params.push('error'); // Wrap adds the cause's text itself
      goCalls.push({ code: m[1], params, file: path.relative(repoRoot, f) });
    }
    // A notice's code must be readable here: written out in NewNotice, never
    // passed as a variable nor set by hand. Elsewhere a code may only be
    // copied: from an apperr error, or from another notice.
    const bare = bareGo(src);
    const bad = [
      ...[...bare.matchAll(/(func )?\bNewNotice\((?!\s*")/g)].filter((m) => !m[1]),
      ...[...bare.matchAll(/\b(?:Notice|SessionEvent)\{/g)].filter((m) => /\bCode:(?!\s*(?:apperr\.CodeOf\(|[\w.]+\.Code\b))/.test(literal(bare, m.index))),
      ...bare.matchAll(/\.Code\s*=\s*["`]/g),
    ];
    // Same for errors: apperr.New and apperr.Wrap take the code written out.
    if (path.basename(path.dirname(f)) !== 'apperr' && /\bapperr\.Error\{/.test(bare)) {
      console.error(`${path.relative(repoRoot, f)}: make coded errors with apperr.New or apperr.Wrap, so this check can read their code`);
      badNotices++;
    }
    for (const _ of bad) {
      console.error(`${path.relative(repoRoot, f)}: a coded notice needs types.NewNotice("the.code", …) with the code written out`);
      badNotices++;
    }
  }
}
for (const code of goCodes) used.add(`errors:${code}`);

let missing = 0;
for (const u of [...used].sort()) {
  const colon = u.indexOf(':');
  const ns = u.slice(0, colon);
  const key = u.slice(colon + 1);
  // Core codes are reported below with their origin; skip the generic line.
  if (ns === 'errors' && goCodes.has(key)) continue;
  const bases = enBases.get(ns);
  if (!bases) {
    console.error(`missing namespace in en: ${ns} (used by ${u})`);
    missing++;
  } else if (!bases.has(key)) {
    console.error(`missing key in en: ${u}`);
    missing++;
  }
}

const unused = [];
for (const [ns, bases] of enBases) {
  for (const b of bases) {
    if (dynamicNS.has(ns)) continue;
    if (!used.has(`${ns}:${b}`)) unused.push(`${ns}:${b}`);
  }
}
for (const u of unused.sort()) console.warn(`warning: unused key in en: ${u}`);

// Coded core errors (issue #39, phase 3): every apperr.New/Wrap code in the
// Go tree (test files excluded) is looked up by the UI as errors:<code>, so
// it must exist in en and in every shipped locale. Missing entries fail the
// run; the keys also count as used, so they never warn as unused.
for (const code of [...goCodes].sort()) {
  const bases = enBases.get('errors');
  if (!bases || !bases.has(code)) {
    console.error(`missing key in en: errors:${code} (core code)`);
    missing++;
  }
}
const frFlat = readCatalog('fr').get('errors');
if (frFlat) {
  const frBases = new Set([...frFlat.keys()].map(baseKey));
  for (const code of [...goCodes].sort()) {
    if (!frBases.has(code)) {
      console.error(`missing key in fr: errors:${code} (core code)`);
      missing++;
    }
  }
} else if (goCodes.size > 0) {
  console.error('missing namespace in fr: errors (core codes)');
  missing++;
}

// A placeholder the code gives no value for reaches the user as "{{name}}".
let unfilled = 0;
for (const lang of ['en', 'fr']) {
  const flat = readCatalog(lang).get('errors') ?? new Map();
  for (const { code, params, file } of goCalls) {
    const texts = [...flat].filter(([k]) => baseKey(k) === code).map(([, v]) => String(v)).join(' ');
    const names = new Set([...texts.matchAll(/\{\{\s*(\w+)/g)].map((m) => m[1]));
    if (!params && names.size > 0) {
      console.error(`${file}: ${code} shows ${[...names].join(', ')}, but its params can't be read here: write the map out`);
      unfilled++;
      continue;
    }
    for (const name of names) {
      if (params.includes(name)) continue;
      console.error(`${file}: ${code} passes no "${name}", which its ${lang} text shows`);
      unfilled++;
    }
  }
}

// Per-locale completeness (informational).
let langs = [];
try {
  langs = readdirSync(localesDir).filter((e) => statSync(path.join(localesDir, e)).isDirectory());
} catch {
  /* no locales dir in fixture-less runs */
}
for (const lang of langs.sort()) {
  if (lang === 'en' || lang === 'en-XA') continue;
  const catalog = readCatalog(lang);
  let total = 0;
  let have = 0;
  for (const [ns, bases] of enBases) {
    const flat = catalog.get(ns);
    const got = flat ? new Set([...flat.keys()].map(baseKey)) : new Set();
    for (const b of bases) {
      total++;
      if (got.has(b)) have++;
    }
  }
  const pct = total === 0 ? 100 : Math.round((have / total) * 100);
  console.log(`locale ${lang}: ${have}/${total} keys (${pct}%)`);
}

if (badNotices > 0) {
  console.error(`i18n:check failed: ${badNotices} code(s) it can't read`);
  process.exit(1);
}
if (unfilled > 0) {
  console.error(`i18n:check failed: ${unfilled} placeholder(s) without a value`);
  process.exit(1);
}
if (missing > 0) {
  console.error(`i18n:check failed: ${missing} missing key(s) in en`);
  process.exit(1);
}
console.log(`i18n:check ok: ${used.size} keys used, all present in en`);
