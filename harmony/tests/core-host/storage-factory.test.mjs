import assert from 'node:assert/strict';
import { test } from 'node:test';
import { native } from './native-core-loader.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { wire } from './host.mjs';

const { registerNativeCoreStorage } = await import('../../entry/src/main/ets/platform/NativeCore.ets');
const { eraseCoreDirectory } = await import('../../entry/src/main/ets/platform/NativeStorage.ets');
const { fileIo } = await import('@kit.CoreFileKit');

test('real erase adapter visits inactive managers, missing children and links without following them', async t => {
  const visited = [], deleted = [];
  const children = new Map([['root', ['lost', 'work', 'other']], ['root/work', ['chats', 'snapshot.bin']],
    ['root/work/chats', ['tail.bin']], ['root/other', ['link']]]);
  Object.assign(fileIo, {
    async lstat(path) {
      visited.push(path);
      if (path.endsWith('/lost')) throw {code:13900002};
      return {isDirectory: () => children.has(path) || path.endsWith('/link'), isSymbolicLink: () => path.endsWith('/link')};
    },
    listFile: async path => children.get(path),
    unlink: async path => deleted.push(path), rmdir: async path => deleted.push(path),
  });
  t.after(() => { for (const key of Object.keys(fileIo)) delete fileIo[key]; });
  await eraseCoreDirectory('root');
  assert.deepEqual(deleted, ['root/work/chats/tail.bin', 'root/work/chats', 'root/work/snapshot.bin', 'root/work',
    'root/other/link', 'root/other', 'root']);
  children.set('root', ['../neighbor']);
  await assert.rejects(eraseCoreDirectory('root'), /cache_unavailable/);
  assert.equal(visited.at(-1), 'root');
});
const { CoreStorageDriver, registerStorageCoreFactory } = await import('../../entry/src/main/ets/core/CoreStorageDriver.ts');

test('production registration probes the launch ABI and only borrows the handle on the taskpool lane', async t => {
  const trace = [], warnings = [];
  let worker = false, reply;
  const run = taskpool.execute;
  t.mock.method(taskpool, 'execute', async task => {
    assert.equal(worker, false);
    worker = true;
    try { return await run(task); } finally { worker = false; }
  });
  t.mock.method(console, 'warn', message => warnings.push(message));
  t.after(() => {
    registerStorageCoreFactory(null, null);
    for (const key of Object.keys(native)) delete native[key];
  });
  const scope = JSON.stringify(['profile', 'manager']);
  const key = 'snapshot:' + scope;
  const record = (handle, name) => trace.push([handle, name, worker]);
  Object.assign(native, {
    coreConfig: () => new Uint8Array(),
    coreCreate() { record(10, 'create'); return 10; },
    coreDispatch(handle, bytes) {
      const action = wire.decodeAction(bytes);
      record(handle, action.kind);
      if (action.kind === 'save_launch') reply = action.snapshot;
      return true;
    },
    coreFlush(handle) { record(handle, 'wait'); return true; },
    coreDrain() { return new Uint8Array(); },
    coreClose(handle) { record(handle, 'join'); },
  });
  assert.equal(registerNativeCoreStorage(), false);
  const fallback = new CoreStorageDriver('/sandbox');
  assert.equal(fallback.available, false);
  await fallback.save(key, '{}');
  await fallback.close();
  assert.deepEqual(trace, []);
  assert.ok(warnings.length > 0);
  native.coreDrainLaunch = handle => {
    record(handle, 'drain');
    return wire.encodeLaunchPatch({version:1, snapshot:reply});
  };
  assert.equal(registerNativeCoreStorage(), true);
  const driver = new CoreStorageDriver('/sandbox');
  await driver.save(key, '{"sessions":[]}');
  assert.equal(await driver.restore(key, undefined, () => true), '{"sessions":[]}');
  await Promise.all([driver.close(), driver.close()]);
  assert.deepEqual(trace[0], [10, 'create', false]);
  assert.deepEqual(trace.slice(1), ['add_scope', 'tick', 'save_launch', 'wait', 'restore_launch', 'wait', 'drain',
    'tick', 'flush_storage', 'wait', 'join'].map(name => [10, name, true]));

  const retry = new CoreStorageDriver('/sandbox');
  await retry.save(key, '{}');
  let refuse = true, erased = 0;
  const tasks = taskpool.execute;
  t.mock.method(taskpool, 'execute', async task => {
    if (refuse && task.fn.name === 'joinStorage') throw Error('worker rejected');
    return tasks(task);
  });
  fileIo.lstat = async () => { erased++; throw {code:13900002}; };
  t.after(() => { delete fileIo.lstat; });
  await assert.rejects(retry.close(), /storage_close/);
  await assert.rejects(retry.removeHub('profile'), /storage_close/);
  assert.equal(erased, 0, 'a refused join is not a deletion barrier');
  refuse = false;
  await retry.removeHub('profile');
  await retry.close();
  assert.equal(erased, 1);
  assert.equal(trace.filter(([, name]) => name === 'join').length, 2, 'one completed join per handle');
});
