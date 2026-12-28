import assert from 'node:assert/strict';
import { test } from 'node:test';
import { coreEnv, dropAppImageEnv, resolveUserData } from './userdata.ts';

test('userData stays default without overrides, follows config then data', () => {
  assert.equal(resolveUserData({}, '/def'), '/def');
  assert.equal(resolveUserData({ PLATYPUS_CONFIG_DIR: '/cfg', PLATYPUS_DATA_DIR: '/data' }, '/def'), '/cfg/platypus-shell');
  assert.equal(resolveUserData({ PLATYPUS_DATA_DIR: '/data' }, '/def'), '/data/platypus-shell');
});

test('relative overrides are ignored', () => {
  assert.equal(resolveUserData({ PLATYPUS_CONFIG_DIR: 'rel/cfg', PLATYPUS_DATA_DIR: 'rel/data' }, '/def'), '/def');
});

test('the core inherits PLATYPUS_* variables', () => {
  const env = coreEnv({ PATH: '/bin', PLATYPUS_DATA_DIR: '/data', PLATYPUS_PLUGINS: '/plugins' } as NodeJS.ProcessEnv);
  assert.equal(env.PLATYPUS_DATA_DIR, '/data');
  assert.equal(env.PLATYPUS_PLUGINS, '/plugins');
  assert.equal(env.PATH, '/bin');
});

test('what the AppImage added to the environment never reaches the children', () => {
  const added = {
    APPDIR: '/tmp/.mount_P', APPIMAGE: '/home/u/P.AppImage', ARGV0: './P.AppImage', OWD: '/home/u',
    PATH: '/tmp/.mount_P:/tmp/.mount_P/usr/sbin:/usr/bin:/bin',
    LD_LIBRARY_PATH: '/tmp/.mount_P/usr/lib',
    XDG_DATA_DIRS: '/tmp/.mount_P/usr/share/:/usr/share/',
    GSETTINGS_SCHEMA_DIR: '/tmp/.mount_P/usr/share/glib-2.0/schemas:/opt/schemas',
    HOME: '/home/u',
  };
  const { APPDIR: _, ...byHand } = added; // an unpacked AppRun, without the AppImage runtime
  for (const env of [added, byHand] as NodeJS.ProcessEnv[]) {
    dropAppImageEnv(env, '/tmp/.mount_P', (p) => p === '/tmp/.mount_P/AppRun');
    assert.deepEqual(env, { PATH: '/usr/bin:/bin', XDG_DATA_DIRS: '/usr/share/', GSETTINGS_SCHEMA_DIR: '/opt/schemas', HOME: '/home/u' });
  }
});

test('outside an AppImage the environment stays as it is', () => {
  const env = { PATH: '/bin:', LD_LIBRARY_PATH: '/opt/lib' } as NodeJS.ProcessEnv;
  dropAppImageEnv(env, '/usr/lib/platypus', () => false);
  assert.deepEqual(env, { PATH: '/bin:', LD_LIBRARY_PATH: '/opt/lib' });
});
