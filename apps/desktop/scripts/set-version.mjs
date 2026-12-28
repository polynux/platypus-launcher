// `node apps/desktop/scripts/set-version.mjs 0.3.0` (root: `bun run set-version 0.3.0`):
// writes the app's version where it can't be derived. The root package.json is
// the source; the UI, the shell and the core take theirs from it when they are
// built. The Arch package needs its own copy (makepkg reads PKGBUILD alone),
// and apps/desktop/src/version.test.ts fails when the two disagree.
import { readFileSync, writeFileSync } from 'node:fs';
import path from 'node:path';

const version = process.argv[2] ?? '';
// No pre-release suffix: Arch refuses a hyphen in pkgver.
if (!/^\d+\.\d+\.\d+$/.test(version)) {
  console.error('usage: set-version.mjs <major.minor.patch>');
  process.exit(2);
}
const repo = path.resolve(import.meta.dirname, '..', '..', '..');

function replace(file, edits) {
  const p = path.join(repo, file);
  let text = readFileSync(p, 'utf8');
  for (const [pattern, to] of edits) {
    if (!pattern.test(text)) throw new Error(`${file}: nothing matches ${pattern}`);
    text = text.replace(pattern, to);
  }
  writeFileSync(p, text);
}

replace('package.json', [[/"version": "[^"]*"/, `"version": "${version}"`]]);
replace('packaging/arch/PKGBUILD', [[/^pkgver=.*$/m, `pkgver=${version}`], [/^pkgrel=.*$/m, 'pkgrel=1']]);
// What makepkg --printsrcinfo derives from those two.
replace('packaging/arch/.SRCINFO', [
  [/^\tpkgver = .*$/m, `\tpkgver = ${version}`],
  [/^\tpkgrel = .*$/m, '\tpkgrel = 1'],
  [/^\tprovides = platypus-launcher=.*$/m, `\tprovides = platypus-launcher=${version}`],
  [/\/v[\d.]+\/Platypus-[\d.]+-x64/, `/v${version}/Platypus-${version}-x64`],
]);
console.log(`» version ${version}. Next: bun run package, then bun run package:arch (checksums).`);
