import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { test } from 'node:test';

const repo = path.resolve(import.meta.dirname, '..', '..', '..');
const read = (p: string): string => readFileSync(path.join(repo, p), 'utf8');

// `bun run set-version` writes all three; `bun run package:arch` regenerates .SRCINFO.
test('the Arch package carries the version of the root package.json', () => {
  const { version } = JSON.parse(read('package.json')) as { version: string };
  assert.match(version, /^\d+\.\d+\.\d+$/);
  assert.equal(/^pkgver=(.*)$/m.exec(read('packaging/arch/PKGBUILD'))?.[1], version);
  const srcinfo = read('packaging/arch/.SRCINFO');
  assert.equal(/^\tpkgver = (.*)$/m.exec(srcinfo)?.[1], version);
  assert.ok(srcinfo.includes(`\tprovides = platypus-launcher=${version}\n`));
  assert.ok(srcinfo.includes(`/v${version}/Platypus-${version}-x64.tar.gz\n`));
});

test('no workspace package.json carries a second version', () => {
  for (const p of ['apps/desktop/package.json', 'apps/ui/package.json']) {
    assert.equal((JSON.parse(read(p)) as { version?: string }).version, undefined, p);
  }
});
