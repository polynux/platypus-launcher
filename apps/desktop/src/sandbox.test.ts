import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { acceptNoSandbox, appArmorBlocks } from './sandbox.ts';

test('running without the sandbox is asked each time until the user says not to', async (t) => {
  const dir = mkdtempSync(path.join(tmpdir(), 'platypus-sandbox-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  let asked = 0;
  const answer = (accepted: boolean, remember: boolean) => async () => (asked++, { accepted, remember });
  assert.equal(await acceptNoSandbox(dir, answer(true, false)), true);
  // Quitting with the box ticked must not count as accepting.
  assert.equal(await acceptNoSandbox(dir, answer(false, true)), false);
  assert.equal(await acceptNoSandbox(dir, answer(true, true)), true);
  assert.equal(asked, 3);
  assert.equal(await acceptNoSandbox(dir, answer(false, false)), true);
  assert.equal(asked, 3);
});

test('the sysctl is only blamed when it is on', () => {
  assert.equal(appArmorBlocks(() => '1\n'), true);
  assert.equal(appArmorBlocks(() => '0\n'), false);
  assert.equal(appArmorBlocks(() => { throw new Error('ENOENT'); }), false);
});
