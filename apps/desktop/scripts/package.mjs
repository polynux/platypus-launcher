// `node apps/desktop/scripts/package.mjs` (root: `bun run package`):
// builds the UI, the shell and the Go core, then packs a Linux AppImage
// (plus a tar.gz) with electron-builder, configured by
// packaging/electron-builder.yml, and zips the store plugins that aren't
// bundled. Output lands in packaging/dist/, only once everything is built.
// --check: for `bun run package:check`, whose later steps need more tools.
import { execFileSync, spawnSync } from 'node:child_process';
import { chmodSync, existsSync, mkdirSync, readFileSync, readdirSync, renameSync, rmSync, statSync } from 'node:fs';
import path from 'node:path';

const repo = path.resolve(import.meta.dirname, '..', '..', '..');
const desktop = path.join(repo, 'apps', 'desktop');
const ui = path.join(repo, 'apps', 'ui');
const stage = path.join(repo, 'packaging', 'stage');
const coreOut = path.join(stage, 'platypus-core');

// The pinned Electron both the dev shell and the distributable run:
// apps/desktop's exact dependency (bun's isolated layout hides it from
// electron-builder's auto-detection, so pass it explicitly).
const electronVersion = JSON.parse(readFileSync(path.join(desktop, 'package.json'), 'utf8')).devDependencies.electron;

// The app's one version (docs/packaging.md): the artifacts, the shell and the core.
const { version } = JSON.parse(readFileSync(path.join(repo, 'package.json'), 'utf8'));
const dist = path.join(repo, 'packaging', 'dist');
const newDist = path.join(stage, 'dist'); // electron-builder.yml's output
// The builder pinned in apps/desktop (never a floating bunx latest).
const builder = path.join(desktop, 'node_modules', '.bin', 'electron-builder');

// Shipped apart from the app: each is a zip the Plugins page installs (issue #147).
const zippedPlugins = ['amazon-nile', 'epic-legendary', 'gog-gogdl', 'steam-standalone', 'ubisoft-connect'];

const run = (cmd, args, cwd, env = {}) => execFileSync(cmd, args, { cwd, stdio: 'inherit', env: { ...process.env, ...env } });

// Everything the build needs, before the minutes it takes. python3 reads the
// manifests in plugins/install.sh and zips the plugins.
const missing = ['bun', 'go', 'python3', ...(process.argv.includes('--check') ? ['Xvfb', 'podman'] : [])]
  .filter((tool) => spawnSync('sh', ['-c', 'command -v "$0"', tool], { stdio: 'ignore' }).status !== 0);
if (Number(process.versions.node.split('.')[0]) < 22) missing.push(`node 22 or later (this is ${process.versions.node})`);
if (!existsSync(builder)) missing.push('electron-builder (bun install)');
if (missing.length > 0) {
  console.error(`missing: ${missing.join(', ')}`);
  process.exit(1);
}

// The whole folder is packed: nothing from an earlier build may stay in it.
rmSync(stage, { recursive: true, force: true });
mkdirSync(stage, { recursive: true });

console.log('» building the UI');
run('bun', ['run', 'build'], ui);

console.log('» building the shell');
run('node', ['scripts/build.mjs'], desktop);

console.log('» building the Go core (linux-x64, trimmed, no CGO)');
run('go', ['build', '-trimpath', '-ldflags', `-X main.version=${version}`, '-o', coreOut, './cmd/platypus-core'], repo, { CGO_ENABLED: '0', GOOS: 'linux', GOARCH: 'amd64' });
chmodSync(coreOut, 0o755);

console.log('» building the bundled plugins (linux-x64, trimmed, no CGO)');
run('node', ['scripts/bundled-plugins.mjs', path.join(stage, 'bundled-plugins'), '--release'], desktop);

console.log('» packing the AppImage and tar.gz');
run(builder, ['--config', 'packaging/electron-builder.yml', '-c.electronVersion=' + electronVersion, '-c.extraMetadata.version=' + version, '--linux', 'AppImage', 'tar.gz', '--publish', 'never'], repo,
  // gzip's default effort: electron-builder's (9) takes minutes for 1% less.
  { ELECTRON_BUILDER_COMPRESSION_LEVEL: '6' });

console.log('» zipping the other store plugins');
const zipStage = path.join(stage, 'plugins');
for (const id of zippedPlugins) {
  run('sh', ['plugins/install.sh', id], repo, { PLATYPUS_PLUGINS: zipStage, GOFLAGS: '-trimpath', CGO_ENABLED: '0', GOOS: 'linux', GOARCH: 'amd64' });
  const manifest = JSON.parse(readFileSync(path.join(zipStage, id, 'plugin.json'), 'utf8'));
  // python3 is what install.sh needs already; its zipfile keeps the exec bits.
  run('python3', ['-m', 'zipfile', '-c', path.join(newDist, `platypus-plugin-${id}-${manifest.version}.zip`), id], zipStage);
}

rmSync(dist, { recursive: true, force: true });
renameSync(newDist, dist);

console.log('» artifacts in packaging/dist:');
for (const entry of readdirSync(dist)) {
  const p = path.join(dist, entry);
  if (statSync(p).isFile()) console.log(`  ${(statSync(p).size / 1048576).toFixed(1)} MB  ${entry}`);
}
