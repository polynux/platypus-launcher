import assert from 'node:assert/strict';
import { existsSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { ACCEPTED_FILE, acceptNoSandbox, appArmorBlocks, forgetNoSandbox } from './sandbox.ts';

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

test('an answer that can\'t be stored still counts, and is asked again', async (t) => {
  const dir = mkdtempSync(path.join(tmpdir(), 'platypus-sandbox-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(path.join(dir, 'file'), '');
  const userData = path.join(dir, 'file', 'shell'); // no folder can be made there
  let asked = 0;
  const answer = async () => (asked++, { accepted: true, remember: true });
  assert.equal(await acceptNoSandbox(userData, answer), true);
  assert.equal(await acceptNoSandbox(userData, answer), true);
  assert.equal(asked, 2);
  assert.doesNotThrow(() => forgetNoSandbox(userData));
});

test('a sandboxed start forgets the answer', async (t) => {
  const dir = mkdtempSync(path.join(tmpdir(), 'platypus-sandbox-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  assert.equal(await acceptNoSandbox(dir, async () => ({ accepted: true, remember: true })), true);
  assert.ok(existsSync(path.join(dir, ACCEPTED_FILE)));
  forgetNoSandbox(dir);
  assert.equal(await acceptNoSandbox(dir, async () => ({ accepted: false, remember: false })), false);
});

test('the sysctl is only blamed when it is on', () => {
  assert.equal(appArmorBlocks(() => '1\n'), true);
  assert.equal(appArmorBlocks(() => '0\n'), false);
  assert.equal(appArmorBlocks(() => { throw new Error('ENOENT'); }), false);
});
