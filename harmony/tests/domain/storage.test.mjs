import { test } from 'node:test';
import assert from 'node:assert/strict';
import { CoreStorageDriver, executeStorageBatch } from '../../entry/src/main/ets/core/CoreStorageDriver.ts';

const scope = JSON.stringify(['hub/../a|b', '']);
const key = 'snapshot:' + scope;
const other = 'snapshot:' + JSON.stringify(['hub/../a|b', 'named']);
const chat = 'transcript:' + JSON.stringify([scope, 'session', 'm/|', 's']);
const text = '{"sessions":[{"title":"sensitive","title":"second"}]}';

function recording(t) {
  const actions = [], erased = [];
  let closes = 0;
  const driver = new CoreStorageDriver('/sandbox', () => ({
    async execute(batch) { actions.push(...batch.actions); return ''; },
    close() { closes++; },
  }), async path => erased.push([path, actions.at(-1).kind]));
  t.after(() => driver.close());
  return { driver, actions, erased, closes: () => closes };
}

test('launch updates do not slide the first tick or the per-scope minute; close cancels timers', async t => {
  t.mock.timers.enable({apis: ['Date', 'setTimeout'], now: 100_000});
  const {driver, actions, closes} = recording(t);
  const ticks = () => actions.filter(a => a.kind === 'tick').map(a => a.now_unix);
  const elapse = async ms => { t.mock.timers.tick(ms); await new Promise(resolve => setImmediate(resolve)); };
  await driver.save(key, text);
  await elapse(1000);
  await driver.save(key, '{}');
  await elapse(999);
  assert.deepEqual(ticks(), [100, 101]);
  await elapse(1);
  assert.deepEqual(ticks(), [100, 101, 102]);
  await driver.save(key, text);
  await driver.save(other, text);
  await elapse(2000);
  assert.equal(ticks().at(-1), 104);
  await elapse(57_999);
  assert.equal(ticks().at(-1), 104);
  await elapse(1);
  assert.equal(ticks().at(-1), 162);
  await driver.save(key, '{}');
  await driver.close();
  const count = actions.length;
  await elapse(120_000);
  await driver.close();
  assert.equal(actions.length, count);
  assert.equal(actions.at(-1).kind, 'flush_storage');
  assert.equal(closes(), 1);
});

test('unpair fences both manager scopes before erasing their common hashed directory, never its neighbor', async t => {
  const {driver, actions, erased} = recording(t);
  const neighbor = 'snapshot:' + JSON.stringify(['hub/../a|bc', '']);
  for (const id of [key, other, neighbor]) await driver.save(id, text);
  await driver.removeHub('hub/../a|b');
  const adds = actions.filter(a => a.kind === 'add_scope');
  assert.equal(new Set(adds.map(a => a.path)).size, 3);
  assert.ok(adds.every(a => /^\/sandbox\/[a-f0-9]{64}\/[a-f0-9]{64}$/.test(a.path)));
  assert.deepEqual(actions.filter(a => a.kind === 'remove_scope').map(a => a.id), adds.slice(0, 2).map(a => a.id));
  assert.deepEqual(erased, [[adds[0].path.slice(0, -65), 'remove_scope']]);
  assert.equal(adds[1].path.slice(0, -65), erased[0][0]);
  assert.notEqual(adds[2].path.slice(0, -65), erased[0][0]);
  await driver.save(neighbor, '{}');
  assert.equal(actions.filter(a => a.kind === 'add_scope').length, 3);
});

test('bounded failure traces: unavailable, rejected, timed out and stale reads return a miss without disclosing input', async t => {
  const warnings = [];
  t.mock.method(console, 'warn', (...args) => warnings.push(args.join(' ')));
  for (const failure of ['absent', 'open', 'dispatch', 'flush', 'drain', 'zero', 'stale', 'close']) {
    let current = true, closed = 0;
    const port = {
      dispatch: () => failure !== 'dispatch', flush: () => failure !== 'flush',
      drainLaunch: () => {
        if (failure === 'drain') throw Error(text);
        if (failure === 'stale') current = false;
        return {version: failure === 'zero' ? 0 : 1, snapshot: { sessions_json: '[' + text + ']' }};
      },
    };
    const driver = new CoreStorageDriver('/sensitive/path', failure === 'absent' ? null : () => {
      if (failure === 'open') throw Error(text);
      return {
        execute: batch => executeStorageBatch(port, batch),
        close() { closed++; if (failure === 'close') throw Error(text); },
      };
    });
    const value = await driver.restore(key, undefined, () => current);
    assert.equal(value, failure === 'close' ? text : '', failure);
    if (failure === 'close') await assert.rejects(driver.close(), /storage_close/);
    else await driver.close();
    assert.equal(closed, ['absent', 'open'].includes(failure) ? 0 : 1);
    assert.equal(await driver.restore(chat, '', () => true), '');
  }
  assert.ok(warnings.length >= 7);
  assert.doesNotMatch(warnings.join('\n'), /sensitive|hub|title|sessions|second|path/);
});

test('a timeout returns to the TS path before a slow native join; disposal and erase await the join', async t => {
  t.mock.method(console, 'warn', () => {});
  const release = Promise.withResolvers();
  const steps = [];
  const driver = new CoreStorageDriver('/sandbox', () => ({
    async execute() { throw Error('timeout'); },
    async close() { steps.push('closing'); await release.promise; steps.push('joined'); },
  }), async () => {steps.push('erase');});
  try {
    assert.equal(await driver.restore(key, undefined, () => true), '');
    const purge = driver.removeHub('hub/../a|b');
    const close = driver.close();
    await new Promise(resolve => setImmediate(resolve));
    assert.deepEqual(steps, ['closing']);
    release.resolve();
    await Promise.all([purge, close, driver.close()]);
    assert.deepEqual(steps, ['closing', 'joined', 'erase']);
  } finally { release.resolve(); }
});

test('a queued restore cancelled by close never publishes, even if its worker arrives late', async () => {
  const started = Promise.withResolvers(), hold = Promise.withResolvers();
  const driver = new CoreStorageDriver('/sandbox', () => ({
    async execute() { started.resolve(); return hold.promise; }, close() {},
  }));
  const result = driver.restore(key, undefined, () => true);
  await started.promise;
  const closing = driver.close();
  hold.resolve(text);
  assert.equal(await result, '');
  await closing;
});
