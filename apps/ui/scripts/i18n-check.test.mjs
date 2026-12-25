// Fixture test for the i18n:check script (issue #39): missing keys fail,
// unused keys warn, per-locale completeness is reported. Black-box through a
// temp fixture so the script's real CLI surface is what is tested.
import { describe, it, expect, afterEach } from 'vitest';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, writeFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';

const script = path.resolve(import.meta.dirname, './i18n-check.mjs');
const dirs = [];

afterEach(() => {
  while (dirs.length) rmSync(dirs.pop(), { recursive: true, force: true });
});

function fixture({ locales, src }) {
  const dir = mkdtempSync(path.join(tmpdir(), 'i18n-check-'));
  dirs.push(dir);
  for (const [rel, content] of Object.entries(locales)) {
    const p = path.join(dir, 'locales', rel);
    mkdirSync(path.dirname(p), { recursive: true });
    writeFileSync(p, typeof content === 'string' ? content : JSON.stringify(content));
  }
  for (const [rel, content] of Object.entries(src)) {
    const p = path.join(dir, 'src', rel);
    mkdirSync(path.dirname(p), { recursive: true });
    writeFileSync(p, content);
  }
  return dir;
}

function run(dir) {
  try {
    const out = execFileSync(process.execPath, [script, '--locales', path.join(dir, 'locales'), '--src', path.join(dir, 'src')], {
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    return { exit: 0, stdout: out.toString(), stderr: '' };
  } catch (err) {
    return { exit: err.status ?? 1, stdout: (err.stdout ?? '').toString(), stderr: (err.stderr ?? '').toString() };
  }
}

function runGo(dir, source) {
  const go = path.join(dir, 'go');
  mkdirSync(go, { recursive: true });
  writeFileSync(path.join(go, 'a.go'), source);
  try {
    execFileSync(process.execPath, [script, '--locales', path.join(dir, 'locales'), '--src', path.join(dir, 'src'), '--go', go], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
    return { exit: 0, stderr: '' };
  } catch (err) {
    return { exit: err.status ?? 1, stderr: (err.stderr ?? '').toString() };
  }
}

describe('i18n:check', () => {
  it('fails on keys used in code but missing from en', () => {
    const dir = fixture({
      locales: {
        'en/a.json': { ok: 'fine', unused: 'never used', items_one: 'one', items_other: 'many' },
        'fr/a.json': { ok: 'bon' },
      },
      src: {
        'f.ts': `import { t } from './x';\nconst a = t('a:ok');\nconst b = t('a:missing');\nconst c = t('a:items', { count: 2 });\n`,
      },
    });
    const r = run(dir);
    expect(r.exit).toBe(1);
    expect(r.stderr).toMatch(/missing key in en: a:missing/);
    expect(r.stderr).toMatch(/warning: unused key in en: a:unused/);
    expect(r.stdout).toMatch(/locale fr: 1\/3 keys/);
  });

  it('passes when every used key exists', () => {
    const dir = fixture({
      locales: { 'en/a.json': { ok: 'fine' }, 'fr/a.json': { ok: 'bon' } },
      src: { 'f.ts': `const a = t('a:ok');\n` },
    });
    const r = run(dir);
    expect(r.exit).toBe(0);
    expect(r.stdout).toMatch(/i18n:check ok/);
  });

  it('resolves bare keys against the file hook default', () => {
    const dir = fixture({
      locales: { 'en/a.json': { heading: 'Hi' } },
      src: { 'f.tsx': `const { t } = useTranslation('a');\nconst h = <h1>{t('heading')}</h1>;\n` },
    });
    expect(run(dir).exit).toBe(0);
  });

  it('fails on core codes missing from the errors catalogs', () => {
    const dir = fixture({
      locales: {
        'en/errors.json': { game: { running: 'X is running.' } },
        'fr/errors.json': { game: { running: 'X est en cours.' } },
      },
      src: { 'f.ts': `const a = 1;\n` },
    });
    const go = path.join(dir, 'go');
    mkdirSync(go, { recursive: true });
    writeFileSync(
      path.join(go, 'a.go'),
      `package x\nimport "platypus/internal/apperr"\n` +
        `var _ = apperr.New("game.running", "X is running", nil)\n` +
        `var _ = apperr.Wrap("game.gone", nil, nil)\n`,
    );
    const runGo = () => {
      try {
        const out = execFileSync(
          process.execPath,
          [script, '--locales', path.join(dir, 'locales'), '--src', path.join(dir, 'src'), '--go', go],
          { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] },
        );
        return { exit: 0, stdout: out.toString(), stderr: '' };
      } catch (err) {
        return { exit: err.status ?? 1, stdout: (err.stdout ?? '').toString(), stderr: (err.stderr ?? '').toString() };
      }
    };
    const r = runGo();
    expect(r.exit).toBe(1);
    expect(r.stderr).toMatch(/missing key in en: errors:game\.gone \(core code\)/);
    expect(r.stderr).toMatch(/missing key in fr: errors:game\.gone \(core code\)/);
  });

  const notices = (fr) => fixture({
    locales: { 'en/errors.json': { launch: { asked: 'Asked' } }, 'fr/errors.json': fr },
    src: { 'f.ts': 'const a = 1;\n' },
  });

  it('reads the codes of core notices', () => {
    const ok = notices({ launch: { asked: 'Demandé' } });
    expect(runGo(ok, 'package x\nvar n = types.NewNotice(\n\t"launch.asked", "Asked", nil)\nfunc NewNotice(code, message string) {}\n').exit).toBe(0);
    const r = runGo(notices({ launch: {} }), 'package x\nvar n = types.NewNotice("launch.asked", "Asked", nil)\nvar m = types.NewNotice("launch.typo", "Asked", nil)\n');
    expect(r.exit).toBe(1);
    expect(r.stderr).toMatch(/missing key in fr: errors:launch\.asked/);
    expect(r.stderr).toMatch(/missing key in en: errors:launch\.typo/);
  });

  it('refuses a notice code it cannot read', () => {
    const dir = notices({ launch: { asked: 'Demandé' } });
    for (const line of ['types.NewNotice(code, "Asked", nil)', 'types.Notice{Message: "Asked", Code: "launch.typo"}', 'types.Notice{\n\tMessage: "Asked",\n\tCode:    "launch.asked",\n}',
      'types.Notice{Message: "Asked }", Params: map[string]string{"a": "b"}, Code: "launch.typo"}', 'types.Notice{Message: "Asked", Code: someConst}', 'types.SessionEvent{GameID: id, Code: "launch.typo"}',
      '[]types.Notice{{Message: "Asked", Code: `launch.typo`}}', 'types.Notice{}\nfunc f() { n.Code = "launch.typo" }']) {
      const r = runGo(dir, `package x\nvar n = ${line}\n`);
      expect(r.exit, line).toBe(1);
      expect(r.stderr).toMatch(/needs types\.NewNotice/);
    }
    // A code taken from an apperr error or another notice is checked where
    // that one is made; comments, strings and other types' codes don't count.
    for (const line of ['types.Notice{Message: m, Code: apperr.CodeOf(err)}', 'types.SessionEvent{Message: n.Message, Code: n.Code, Params: n.Params}', 'types.Notice{Message: "Code: x"} // Code: "y"', '&jsonrpc.Error{Code: -32000, Message: "no"}']) {
      expect(runGo(dir, `package x\nvar n = ${line}\nfunc NewNotice(code string) Notice {\n\treturn Notice{Code: code}\n}\n`).exit, line).toBe(0);
    }
  });

  it('fails on a placeholder the Go call gives no value for', () => {
    const text = { x: { failed: '{{title}}: {{error}}', plain: 'No' } };
    const dir = fixture({ locales: { 'en/errors.json': text, 'fr/errors.json': text }, src: { 'f.ts': 'const a = 1;\n' } });
    const go = (call) => runGo(dir, `package x\nvar e = ${call}\n`);
    for (const call of ['apperr.New("x.failed", "a, nil", nil)', 'apperr.New("x.failed", f("(", b), map[string]string{"title": g("}")})',
      'types.NewNotice("x.failed", "m", map[string]string{\n\t"error": e,\n})']) {
      const r = go(call);
      expect(r.exit, call).toBe(1);
      expect(r.stderr).toMatch(/x\.failed passes no "(title|error)"/);
    }
    // Params it can't read may lack a value too, and so may a hand-made error's.
    for (const call of ['apperr.New("x.failed", "m", params)', 'apperr.New("x.failed", "m", paramsFor(t))']) expect(go(call).stderr, call).toMatch(/can't be read here/);
    expect(go('&apperr.Error{Code: "x.plain"}').stderr).toMatch(/make coded errors with apperr\.New/);
    const known = (call) => go(`1\nfunc f() {\n\tabout := map[string]string{"title": t, "error": e}\n\t_ = ${call}\n}`);
    expect(known('apperr.New("x.failed", "m", about)').exit).toBe(0);
    expect(known('apperr.New("x.failed", "m", other)').exit).toBe(1);
    const body = (code) => go(`1\nfunc a() {\n\tp := map[string]string{"title": t}\n${code}`);
    expect(body('\tp["error"] = e\n\t_ = apperr.New("x.failed", "m", p)\n}').exit).toBe(0);
    expect(body('}\nfunc b(p map[string]string) {\n\t_ = apperr.New("x.plain", "m", p)\n\t_ = apperr.New("x.failed", "m", p)\n}').stderr).toMatch(/can't be read here/);
    expect(go('apperr.New("x.failed", "m", map[string]string{"title": `"error": `, /* "error": */})').stderr).toMatch(/passes no "error"/);
    // Wrap adds the cause itself.
    for (const call of ['apperr.Wrap("x.failed", err, map[string]string{"title": t})', 'apperr.New("x.failed", "m", map[string]string{"title": t, "error": e.Error()})',
      'apperr.New("x.plain", "m", params)', 'apperr.New("x.plain", "m", nil)']) {
      expect(go(call).exit, call).toBe(0);
    }
  });
});
