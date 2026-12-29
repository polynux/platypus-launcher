// `node apps/desktop/scripts/smoke.mjs [app]` (root: `bun run package:smoke`):
// runs a packaged app headless and checks that it works. [app] is the AppImage
// (default: the one in packaging/dist) or an installed executable
// (/usr/bin/platypus, see packaging/arch/build.sh). Needs Xvfb.
//
// 1. The app starts on an empty home, its page calls the core, and the core
//    installs the bundled plugins; nothing the AppImage put in the environment
//    reaches the core; SIGTERM ends it all cleanly. An AppImage is run as its
//    runtime runs it, and again as an unpacked AppRun started by hand.
// 2. The Chromium sandbox is on wherever the system allows it. Elsewhere
//    Chromium must confirm AppRun's probe by refusing to start as it is, and
//    the app says so and waits, with nothing else started.
// 3. The packaged core, asked directly, lists the bundled plugins as ready and
//    installs the plugin zips next to the AppImage, unapproved.
import assert from 'node:assert/strict';
import { execFileSync, spawn, spawnSync } from 'node:child_process';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { createInterface } from 'node:readline';

const repo = path.resolve(import.meta.dirname, '..', '..', '..');
const dist = path.join(repo, 'packaging', 'dist');
const { version } = JSON.parse(readFileSync(path.join(repo, 'package.json'), 'utf8'));
const target = path.resolve(process.argv[2] ?? path.join(dist, `Platypus-${version}-x86_64.AppImage`));
const isAppImage = target.endsWith('.AppImage');

// What package.mjs zips; none may be missing.
const zippedPlugins = ['amazon-nile', 'epic-legendary', 'gog-gogdl', 'steam-standalone', 'ubisoft-connect'];

const scratch = mkdtempSync(path.join(tmpdir(), 'platypus-smoke-'));
const dir = (name) => {
  const p = path.join(scratch, name);
  mkdirSync(p, { recursive: true });
  return p;
};
// The system's unshare may be allowed what Platypus is not (AppArmor answers
// per program): this one always is, and the app must not go by it.
writeFileSync(path.join(dir('bin'), 'unshare'), '#!/bin/sh\nexit 0\n', { mode: 0o755 });

/** A user who never ran Platypus: nothing of the caller's home or session. */
const newUser = (name) => ({
  PATH: `${path.join(scratch, 'bin')}:${process.env.PATH}`,
  LANG: 'C.UTF-8',
  HOME: dir(`${name}/home`),
  XDG_RUNTIME_DIR: dir(`${name}/run`),
  TMPDIR: dir(`${name}/tmp`),
  PLATYPUS_DATA_DIR: dir(`${name}/data`),
  PLATYPUS_CONFIG_DIR: dir(`${name}/config`),
  PLATYPUS_CACHE_DIR: dir(`${name}/cache`),
});
const marker = (env) => path.join(env.PLATYPUS_CONFIG_DIR, 'platypus-shell', 'no-sandbox-accepted');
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

/** The pids of the cores running under a shell. */
const coresOf = (pid, resources) => readFileSync(`/proc/${pid}/task/${pid}/children`, 'utf8').trim().split(' ').filter(Boolean)
  .filter((p) => readFileSync(`/proc/${p}/cmdline`, 'utf8').startsWith(path.join(resources, 'platypus-core')));

/** Without the "don't ask again" answer, a run without the sandbox stops at the notice (src/sandbox.ts). */
async function checkNotice(command, resources, display) {
  const env = newUser('notice');
  const app = start(command, ['--mute-audio'], { env: { ...env, DISPLAY: display } });
  await app.line(/prevents Platypus from isolating the pages/);
  assert.deepEqual(coresOf(app.child.pid, resources), [], 'the core started before the answer');
  app.child.kill('SIGTERM');
  assert.equal(await within(app.exited, 40_000, 'quitting at the notice'), 0, app.lines.join('\n'));
  assert.deepEqual(readdirSync(env.PLATYPUS_DATA_DIR), [], 'something ran before the answer');
  step('this system blocks the Chromium sandbox: the app says so and waits');
}

/** The probe said no: a wrong no would cost the sandbox, so Chromium has to refuse to start too. */
async function checkBlocked(resources, display) {
  const app = start(path.join(resources, '..', 'platypus'), ['--mute-audio'], { env: { ...newUser('blocked'), DISPLAY: display } });
  const [line] = await app.line(/^.*(FATAL.*sandbox| ready \(core ).*$/);
  assert.match(line, /FATAL/, 'the probe says the sandbox is blocked, but Chromium starts with it');
  await within(app.exited, 40_000, 'Chromium refusing to start');
}

async function checkApp(command, resources, bundled, { env, display, sandbox, runtimeEnv }) {
  // The "don't ask again" answer: used without the sandbox, forgotten with it.
  mkdirSync(path.dirname(marker(env)));
  writeFileSync(marker(env), '');

  const app = start(command, ['--mute-audio'], { env: { ...env, DISPLAY: display, ...runtimeEnv } });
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
  const cores = coresOf(pid, resources);
  assert.equal(cores.length, 1, 'expected one core under the shell');
  const leaked = readFileSync(`/proc/${cores[0]}/environ`, 'utf8').split('\0')
    .filter((v) => isAppImage && (v.includes(path.dirname(command)) || /^(APPDIR|APPIMAGE|ARGV0|OWD)=/.test(v)));
  assert.deepEqual(leaked, [], 'the core inherited the AppImage environment');
  const sandboxed = !readFileSync(`/proc/${pid}/cmdline`, 'utf8').split('\0').includes('--no-sandbox');
  assert.equal(sandboxed, sandbox, `the system ${sandbox ? 'allows' : 'blocks'} the sandbox`);
  assert.equal(existsSync(marker(env)), !sandboxed, 'only a run without the sandbox keeps the "don\'t ask again" answer');
  step(`runs ${sandboxed ? 'with' : 'without'} the Chromium sandbox`);

  app.child.kill('SIGTERM');
  assert.equal(await within(app.exited, 40_000, 'quitting'), 0, app.lines.join('\n'));
  assert.ok(!existsSync(`/proc/${cores[0]}`), 'the core outlived the shell');
  assert.ok(existsSync(path.join(env.PLATYPUS_CONFIG_DIR, 'platypus-shell', 'window-state.json')), 'no window was saved on quit');
  step('SIGTERM quits the shell and the core');
}

async function checkCore(resources, bundled, env) {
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

  for (const pluginId of isAppImage ? zippedPlugins : []) {
    const zip = readdirSync(path.dirname(target)).find((f) => f.startsWith(`platypus-plugin-${pluginId}-`) && f.endsWith('.zip'));
    assert.ok(zip, `no zip of ${pluginId} next to the AppImage`);
    const installed = await call('InstallPluginZip', path.join(path.dirname(target), zip), false);
    assert.equal(installed.id, pluginId);
    // No code runs before the user approves it.
    assert.equal(await status(pluginId), 'unapproved', zip);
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

  // -displayfd: Xvfb picks a free display itself and says which.
  const xvfb = start('Xvfb', ['-displayfd', '1', '-screen', '0', '1280x800x24', '-nolisten', 'tcp']);
  const display = `:${(await xvfb.line(/^(\d+)$/, 15_000))[1]}`;
  // The installed package can always use the sandbox: its helper is setuid.
  const sandbox = !isAppImage || spawnSync(path.join(resources, 'platypus-core'), ['userns-probe'], { stdio: 'ignore' }).status === 0;
  if (!sandbox) {
    await checkBlocked(resources, display);
    await checkNotice(command, resources, display);
  }
  const env = newUser('user');
  if (isAppImage) {
    const runtimeEnv = { APPDIR: path.dirname(command), APPIMAGE: target, ARGV0: target, OWD: scratch };
    await checkApp(command, resources, bundled, { env: newUser('mounted'), display, sandbox, runtimeEnv });
    step('again, as an unpacked AppRun started by hand');
  }
  await checkApp(command, resources, bundled, { env, display, sandbox });
  xvfb.child.kill('SIGTERM');
  await xvfb.exited;
  await checkCore(resources, bundled, env);
  console.log(`smoke test passed: ${path.basename(target)}`);
} finally {
  // Only a failure leaves any running.
  for (const c of children) if (c.exitCode === null && c.signalCode === null) c.kill('SIGKILL');
  rmSync(scratch, { recursive: true, force: true });
}
