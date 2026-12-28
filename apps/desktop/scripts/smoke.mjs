// `node apps/desktop/scripts/smoke.mjs [app]` (root: `bun run package:smoke`):
// runs a packaged app headless and checks that it works. [app] is the AppImage
// (default: the one in packaging/dist) or an installed executable
// (/usr/bin/platypus, see packaging/arch/check.sh). Needs Xvfb.
//
// 1. The app starts on an empty home, its page calls the core, and the core
//    installs the bundled plugins; nothing the AppImage put in the environment
//    reaches the core; SIGTERM ends it all cleanly.
// 2. The packaged core, asked directly, lists the bundled plugins as ready and
//    installs every plugin zip found next to the AppImage, unapproved.
import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { createInterface } from 'node:readline';

const repo = path.resolve(import.meta.dirname, '..', '..', '..');
const dist = path.join(repo, 'packaging', 'dist');
const { version } = JSON.parse(readFileSync(path.join(repo, 'package.json'), 'utf8'));
const target = path.resolve(process.argv[2] ?? path.join(dist, `Platypus-${version}-x86_64.AppImage`));
const isAppImage = target.endsWith('.AppImage');

const scratch = mkdtempSync(path.join(tmpdir(), 'platypus-smoke-'));
const dir = (name) => {
  const p = path.join(scratch, name);
  mkdirSync(p, { recursive: true });
  return p;
};
// A user who never ran Platypus: nothing of the caller's home or session.
const env = {
  PATH: process.env.PATH,
  LANG: 'C.UTF-8',
  HOME: dir('home'),
  XDG_RUNTIME_DIR: dir('run'),
  TMPDIR: dir('tmp'),
  PLATYPUS_DATA_DIR: dir('data'),
  PLATYPUS_CONFIG_DIR: dir('config'),
  PLATYPUS_CACHE_DIR: dir('cache'),
};
const children = [];

/** Starts a child whose output lines are kept, printed, and can be waited for. */
function start(command, args, options) {
  const child = spawn(command, args, { stdio: ['pipe', 'pipe', 'pipe'], ...options });
  children.push(child);
  const lines = [];
  const waiting = new Set();
  const wake = () => waiting.forEach((check) => check());
  for (const stream of [child.stdout, child.stderr]) {
    createInterface({ input: stream }).on('line', (line) => {
      lines.push(line);
      wake();
    });
  }
  const exited = new Promise((resolve) => {
    child.once('error', (err) => (lines.push(String(err)), resolve(null)));
    child.once('close', (code) => resolve(code));
  });
  let over = false;
  void exited.then(() => ((over = true), wake()));
  const line = (pattern, ms = 60_000) =>
    new Promise((resolve, reject) => {
      const fail = (why) => done(() => reject(new Error(`${why} ${pattern}:\n${lines.join('\n')}`)));
      const timer = setTimeout(() => fail(`${ms / 1000} s without`), ms);
      const done = (settle) => {
        clearTimeout(timer);
        waiting.delete(check);
        settle();
      };
      const check = () => {
        const found = lines.map((l) => pattern.exec(l)).find(Boolean);
        if (found) done(() => resolve(found));
        else if (over) fail('ended without');
      };
      waiting.add(check);
      check();
    });
  return { child, lines, line, exited };
}

const within = (promise, ms, what) => {
  let timer;
  const late = new Promise((_, reject) => (timer = setTimeout(() => reject(new Error(`${what}: still waiting after ${ms / 1000} s`)), ms)));
  return Promise.race([promise, late]).finally(() => clearTimeout(timer));
};
const step = (text) => console.log(`» ${text}`);

async function checkApp(command, resources, bundled) {
  // -displayfd: Xvfb picks a free display itself and says which.
  const xvfb = start('Xvfb', ['-displayfd', '1', '-screen', '0', '1280x800x24', '-nolisten', 'tcp']);
  const display = (await xvfb.line(/^(\d+)$/, 15_000))[1];

  // Where user namespaces are blocked the AppImage asks before it runs without
  // the sandbox (src/sandbox.ts); this is the "don't ask again" answer.
  writeFileSync(path.join(dir('config/platypus-shell'), 'no-sandbox-accepted'), '');

  const app = start(command, ['--mute-audio'], {
    env: { ...env, DISPLAY: `:${display}`, ...(isAppImage && { APPDIR: path.dirname(command), APPIMAGE: target, ARGV0: target }) },
  });
  const [, shell, core] = await app.line(/^Platypus (\S+) ready \(core (\S+)\)$/);
  assert.equal(shell, version, 'the shell has another version than package.json');
  assert.equal(core, version, 'the core has another version than package.json');
  step(`the page and the core ${core} answer`);

  for (const { id, version: v } of bundled) {
    await app.line(new RegExp(`installed the bundled ${id} plugin \\(v${v.replaceAll('.', '\\.')}\\)`));
  }
  step(`installed on first start: ${bundled.map((p) => p.id).join(', ')}`);

  // AppRun and Electron exec in place, so this pid is the shell's.
  const { pid } = app.child;
  const cores = readFileSync(`/proc/${pid}/task/${pid}/children`, 'utf8').trim().split(' ')
    .filter((p) => readFileSync(`/proc/${p}/cmdline`, 'utf8').startsWith(path.join(resources, 'platypus-core')));
  assert.equal(cores.length, 1, 'expected one core under the shell');
  const leaked = readFileSync(`/proc/${cores[0]}/environ`, 'utf8').split('\0')
    .filter((v) => isAppImage && (v.includes(path.dirname(command)) || /^(APPDIR|APPIMAGE|ARGV0)=/.test(v)));
  assert.deepEqual(leaked, [], 'the core inherited the AppImage environment');
  const sandboxed = !readFileSync(`/proc/${pid}/cmdline`, 'utf8').split('\0').includes('--no-sandbox');
  step(sandboxed ? 'runs with the Chromium sandbox' : 'runs without the Chromium sandbox: this system blocks user namespaces');

  app.child.kill('SIGTERM');
  assert.equal(await within(app.exited, 40_000, 'quitting'), 0, app.lines.join('\n'));
  assert.ok(!existsSync(`/proc/${cores[0]}`), 'the core outlived the shell');
  assert.ok(existsSync(path.join(env.PLATYPUS_CONFIG_DIR, 'platypus-shell', 'window-state.json')), 'no window was saved on quit');
  step('SIGTERM quits the shell and the core');
  xvfb.child.kill('SIGTERM');
  await xvfb.exited;
}

async function checkCore(resources, bundled) {
  const core = start(path.join(resources, 'platypus-core'), [], { env });
  let id = 0;
  const call = async (method, ...params) => {
    core.child.stdin.write(JSON.stringify({ jsonrpc: '2.0', id: ++id, method, params }) + '\n');
    const n = id;
    const [text] = await core.line(new RegExp(`^\\{.*"id":${n}[,}].*$`));
    const answer = JSON.parse(text);
    assert.equal(answer.error, undefined, `${method}: ${JSON.stringify(answer.error)}`);
    return answer.result;
  };
  assert.equal((await call('initialize', { protocol: '1.0' })).info.version, version);

  const status = async (pluginId) => (await call('ListStorePlugins')).find((p) => p.id === pluginId)?.status;
  for (const p of bundled) assert.equal(await status(p.id), 'ready', p.id);
  step('the core lists the bundled plugins as ready');

  const zips = isAppImage ? readdirSync(path.dirname(target)).filter((f) => /^platypus-plugin-.*\.zip$/.test(f)) : [];
  for (const zip of zips) {
    const installed = await call('InstallPluginZip', path.join(path.dirname(target), zip), false);
    // No code runs before the user approves it.
    assert.equal(await status(installed.id), 'unapproved', zip);
    step(`${zip} installs, waiting for approval`);
  }
  core.child.stdin.end();
  assert.equal(await within(core.exited, 40_000, 'stopping the core'), 0);
}

try {
  let command = realpathSync(target);
  if (isAppImage) {
    // Unpacked by its own runtime rather than mounted: FUSE isn't everywhere.
    execFileSync(target, ['--appimage-extract'], { cwd: scratch, stdio: 'ignore' });
    command = path.join(scratch, 'squashfs-root', 'AppRun');
    const desktop = readFileSync(path.join(scratch, 'squashfs-root', 'io.github.polynux.platypus.desktop'), 'utf8');
    assert.match(desktop, /^Exec=AppRun %U$/m, 'the desktop entry must not turn the sandbox off');
    assert.ok(existsSync(path.join(scratch, 'squashfs-root', '.DirIcon')), 'no icon');
  }
  const resources = path.join(path.dirname(command), 'resources');
  const bundled = readdirSync(path.join(resources, 'plugins'))
    .map((id) => JSON.parse(readFileSync(path.join(resources, 'plugins', id, 'plugin.json'), 'utf8')));
  assert.deepEqual(bundled.map((p) => p.id).sort(), ['linux-compat', 'runner', 'steam']);
  await checkApp(command, resources, bundled);
  await checkCore(resources, bundled);
  console.log(`smoke test passed: ${path.basename(target)}`);
} finally {
  // Only a failure leaves any running.
  for (const c of children) if (c.exitCode === null && c.signalCode === null) c.kill('SIGKILL');
  rmSync(scratch, { recursive: true, force: true });
}
