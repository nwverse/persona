import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { hostModelNames, hostSideFold } from '../agent-view-core.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, registry, resetNativeCoreProjections } from './native-core-loader.mjs';

const { foldSideSessions } = await import('../../entry/src/main/ets/core/SideFold.ts');
const { requestHome } = await import('../../entry/src/main/ets/core/RequestSource.ts');
const { modelDisplayName, modelCompactDisplayName, modelContextSize, sameModelId } = await import('../../entry/src/main/ets/core/ModelDisplay.ts');
const { bindSideFoldCore, clearSideFoldCore } = await import('../../entry/src/main/ets/core/SideFoldProjection.ts');
const { bindModelNamesCore, clearModelNamesCore } = await import('../../entry/src/main/ets/core/ModelNamesProjection.ts');
const read = file => JSON.parse(readFileSync(new URL(`../../../spec/fixtures/${file}`, import.meta.url), 'utf8'));
const sides = read('side-fold/cases.json').cases;
const models = read('model-names/names.json');
const entries = [
  ...models.display.map(([id, name, context]) => [() => [modelDisplayName(id), modelContextSize(id)], [name, context]]),
  ...models.compact.map(([id, short]) => [() => modelCompactDisplayName(id), short]),
  ...models.same.map(([a, b, same]) => [() => sameModelId(a, b), same]),
];
const groups = new Set(['g']);
const drain = () => new Promise(resolve => setImmediate(resolve));
const ix = { machine_id: 'm', session_id: 'kid', folded_under: 'root', folded_side: 'side', body: 'body-private' };

function row(sessionId, state = 'idle', more = {}) {
  return { key: `key-${sessionId}`, sessionId, group: 'g', manager: 'owner', machineId: 'm', title: 'title-private',
    state, countedState: state, status: '', assistant: false, awaitsReply: false, waitsInBackground: false,
    pendingInteractions: 0, updatedAtMs: 1000, stateSinceMs: 0, foldedUnder: '', foldedUnderMachineId: '',
    foldedAs: '', foldedSide: '', parentAgentId: '', origin: '', originRef: '', ...more };
}

function family() {
  return [row('root'), row('side', 'unread', { foldedUnder: 'root', foldedAs: 'side' }),
    row('kid', 'idle', { foldedUnder: 'root', foldedSide: 'side', foldedAs: 'worker' }), row('other')];
}

function page(c) {
  const lookup = item => c.expected.fold[`${item.machine_id}/${item.session_id}`] ?? {};
  return c.input.sessions.filter(s => !s.archived).map(s => {
    const placement = { ...s, ...lookup(s) };
    const counts = placement.children;
    return row(s.session_id, s.state, { key: JSON.stringify([s.machine_id, s.session_id]), machineId: s.machine_id,
      title: s.title, assistant: !!s.assistant, awaitsReply: !!s.awaits_reply, foldedUnder: placement.folded_under ?? '',
      foldedSide: placement.folded_side ?? '', foldedAs: placement.folded_as ?? '', parentAgentId: s.parent_agent_id ?? '',
      children: counts && { total: counts.total, working: counts.working ?? 0, needsYou: counts.needs_you ?? 0,
        workers: counts.workers ?? 0, sides: counts.sides ?? 0, sidesWorking: counts.sides_working ?? 0,
        sidesNeedsYou: counts.sides_needs_you ?? 0, sidesUnread: counts.sides_unread ?? 0 } });
  });
}

// Count actual fallback work only during a synchronous read. Each pure model reader cleans its input;
// the local fold builds a JSON identity index for all rows, including those with no side children.
function measured(read) {
  let clean = 0, identities = 0;
  const replace = String.prototype.replace, stringify = JSON.stringify;
  String.prototype.replace = function (pattern, ...args) {
    if (pattern instanceof RegExp && pattern.source.startsWith('\\x1b')) clean++;
    return replace.call(this, pattern, ...args);
  };
  JSON.stringify = function (value, ...args) {
    if (Array.isArray(value) && value.length === 4 && value[0] === 'g') identities++;
    return stringify.call(this, value, ...args);
  };
  try { return { value: read(), clean, identities }; }
  finally { JSON.stringify = stringify; String.prototype.replace = replace; }
}

function all(rows) {
  return () => [foldSideSessions(rows, groups), requestHome({ interaction: ix }, true), requestHome(ix, false),
    modelDisplayName('seed-lite[1m]'), modelContextSize('seed-lite[1m]'), modelCompactDisplayName(''), sameModelId('a', 'b')];
}

function cleanup(t) {
  t.after(() => {
    delete native.coreProjectSideFold;
    delete native.coreProjectModelNames;
    resetNativeCoreProjections();
    bindSideFoldCore(undefined);
    bindModelNamesCore(undefined);
  });
}

function install(t) {
  cleanup(t);
  const calls = [], tasks = [];
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', async task => { tasks.push(task); return execute(task); });
  native.coreProjectSideFold = input => { calls.push(input); return hostSideFold(input); };
  native.coreProjectModelNames = input => { calls.push(input); return hostModelNames(input); };
  const bound = registerNativeCoreProjections();
  assert.ok(bound.includes('coreProjectSideFold') && bound.includes('coreProjectModelNames'));
  return { calls, tasks };
}

test('production registration transfers one string per job; repeats use current objects and skip the TS work', async t => {
  const rows = family();
  const read = all(rows);
  const pure = measured(read);
  assert.ok(pure.clean > 0);
  assert.equal(pure.identities, rows.length + 2 + 2); // Two parent lookups and two chat identities.
  const { calls, tasks } = install(t);
  assert.deepEqual(read(), pure.value);
  assert.deepEqual(read(), pure.value);
  assert.equal(calls.length, 0);
  assert.deepEqual(tasks.map(task => task.fn.name), ['projectSideFold', 'projectSideFold',
    'projectModelNames', 'projectModelNames', 'projectModelNames']);
  for (const task of tasks) {
    assert.equal(task.args.length, 1);
    assert.equal(typeof task.args[0], 'string');
    assert.doesNotMatch(task.args[0], /private|expected|"chat"|"home"/);
  }
  await drain();
  const hit = measured(read);
  assert.deepEqual(hit.value, pure.value);
  assert.equal(hit.clean, 0);
  assert.equal(hit.identities, 2);
  assert.equal(calls.length, 5);
  const fresh = rows.map(r => ({ ...r, title: 'new-private', key: 'new-' + r.key, updatedAtMs: 4000 }));
  fresh[1].pendingInteractions = 7;
  const result = foldSideSessions(fresh, groups);
  assert.equal(result.listed[1], fresh[3]);
  assert.equal(result.sidesByParent.get(fresh[0].key)[0], fresh[1]);
  assert.equal(result.unreadByParent.get(fresh[0].key).latestTitle, 'new-private');
  assert.equal(result.listed[0].pendingInteractions, 7);
  assert.equal(result.homeByRow.get(fresh[2].key), fresh[0].key);
  assert.equal(tasks.length, 5);
  registry.clearNativeCoreCaches();
  assert.deepEqual(read(), pure.value);
  assert.equal(tasks.length, 10);
  resetNativeCoreProjections();
  await drain();
  assert.deepEqual(measured(read), pure);
  assert.equal(tasks.length, 10);
});

test('each optional export tolerates absence, throwing lookup and invocation without suppressing its sibling', async t => {
  cleanup(t);
  const read = all(family()), expected = read();
  const functions = { coreProjectSideFold: hostSideFold, coreProjectModelNames: hostModelNames };
  for (const key of Object.keys(functions)) for (const mode of ['missing', 'lookup', 'call']) {
    resetNativeCoreProjections();
    const other = Object.keys(functions).find(name => name !== key);
    native[other] = functions[other];
    delete native[key];
    if (mode === 'lookup') Object.defineProperty(native, key, { configurable: true, get() { throw new Error('old module'); } });
    if (mode === 'call') native[key] = () => { throw new Error('unavailable'); };
    const names = registerNativeCoreProjections();
    assert.equal(names.includes(key), mode === 'call');
    assert.ok(names.includes(other));
    assert.deepEqual(read(), expected);
    await drain();
    const hit = measured(read);
    assert.deepEqual(hit.value, expected);
    assert.equal(hit.clean > 0, key === 'coreProjectModelNames');
    assert.equal(hit.identities > 2, key === 'coreProjectSideFold');
    delete native[key];
  }
});

// Reuse one real framed Rust helper. Rebinding before each run also forces identical adjacent cases cold.
function replay(t) {
  cleanup(t);
  const host = startCore();
  t.after(() => host.kill());
  const calls = [];
  return {
    cold() {
      calls.length = 0;
      const worker = kind => raw => {
        // The host helper's framing has a single response reader, unlike the concurrent taskpool.
        const previous = calls.at(-1) ?? Promise.resolve();
        const call = previous.then(() => host.projection(kind, JSON.parse(raw))).then(result => JSON.stringify(result));
        calls.push(call);
        return call;
      };
      bindSideFoldCore(worker('side_fold'));
      bindModelNamesCore(worker('model_names'));
    },
    calls,
    end: () => host.end(),
  };
}

test('all model fixtures reuse validated results, including empty names, context-only reads and false comparisons', async t => {
  const matrix = replay(t);
  assert.equal(entries.length, 164);
  for (const [read, expected] of entries) {
    matrix.cold();
    const cold = measured(read);
    assert.deepEqual(cold.value, expected);
    assert.ok(cold.clean > 0);
    assert.equal(matrix.calls.length, 1);
    await Promise.all(matrix.calls);
    const hit = measured(read);
    assert.deepEqual(hit.value, expected);
    assert.equal(hit.clean, 0);
    assert.equal(matrix.calls.length, 1);
  }
  matrix.cold();
  assert.equal(modelContextSize('a[64k]'), '64K');
  await Promise.all(matrix.calls);
  assert.deepEqual(measured(() => [modelContextSize('a[64k]'), modelDisplayName('a[64k]')]),
    { value: ['64K', 'A'], clean: 0, identities: 0 });
  await matrix.end();
});

test('a real, well-formed but different native answer cannot replace the original TypeScript reader', async t => {
  const matrix = replay(t);
  for (const [read, expected] of [
    [() => modelDisplayName('route/opus[1m]/'), 'Opus[1m]'],
    [() => modelCompactDisplayName('route/opus[1m]/'), 'Opus 1M'],
    [() => sameModelId('vendor/', 'Vendor'), true],
    [() => modelDisplayName('[1m]'), ''],
  ]) {
    matrix.cold();
    assert.equal(read(), expected);
    const native = JSON.parse(await matrix.calls[0]);
    assert.notEqual(native.name ?? native, expected);
    const repeat = measured(read);
    assert.equal(repeat.value, expected);
    assert.ok(repeat.clean > 0);
    assert.equal(matrix.calls.length, 2);
    await Promise.all(matrix.calls);
  }
  await matrix.end();
});

test('hub-decorated side fixtures and bounded combinations preserve rows, full maps, summary metadata and identity', async t => {
  const matrix = replay(t);
  let hits = 0, local = 0;
  async function compare(rows) {
    bindSideFoldCore(undefined);
    const read = () => foldSideSessions(rows, groups);
    const before = measured(read);
    matrix.cold();
    assert.deepEqual(read(), before.value);
    await Promise.all(matrix.calls);
    const after = measured(read);
    assert.deepEqual(after.value, before.value);
    assert.deepEqual([...after.value.homeByRow], [...before.value.homeByRow]);
    assert.deepEqual([...after.value.chatByRow], [...before.value.chatByRow]);
    for (const [key, list] of before.value.sidesByParent) list.forEach((s, i) => assert.equal(after.value.sidesByParent.get(key)[i], s));
    before.value.listed.forEach((s, i) => { if (rows.includes(s)) assert.equal(after.value.listed[i], s); });
    if (matrix.calls.length) {
      hits++;
      assert.equal(matrix.calls.length, 1);
      assert.ok(after.identities < before.identities);
    } else local++;
  }
  assert.equal(sides.length, 15);
  for (const c of sides) await compare(page(c));
  assert.deepEqual([hits, local], [9, 6]);
  const states = ['idle', 'unread', 'needs_you', 'working', 'offline'];
  for (const own of states) for (const state of states) for (const count of states) for (const reverse of [true, false]) {
    const rows = family();
    rows[0].state = own;
    rows[0].awaitsReply = reverse;
    rows[1].state = state;
    rows[1].countedState = count;
    rows[2].pendingInteractions = 1;
    rows[2].stateSinceMs = 35;
    rows[2].countedState = own;
    rows.push(row('s/2', count, { foldedUnder: 'root', foldedAs: 'side', updatedAtMs: 2000 }));
    await compare(reverse ? rows.reverse() : rows);
    await compare([row('root', own, { awaitsReply: reverse, children: { total: 2, working: 1, needsYou: 1, workers: 1,
      sides: 1, sidesWorking: +(state === 'working'), sidesNeedsYou: +(state === 'needs_you'), sidesUnread: +(count === 'unread') } })]);
  }
  assert.deepEqual([hits, local], [509, 6]);
  await matrix.end();
});

test('malformed, rejected, wrong and oversize results stay on TS and can be retried', async t => {
  cleanup(t);
  const rows = family();
  const read = all(rows), expected = measured(read);
  for (const bad of ['', 'null', '{}', '[]', 'invalid', 'x'.repeat(65537), undefined, null, false, 'wrong', 'route', 'order']) {
    let calls = 0;
    const worker = input => {
      calls++;
      if (bad === null) throw new Error('task refused');
      if (bad === false) return Promise.reject(new Error('binding failed'));
      if (bad === 'route' || bad === 'wrong' || bad === 'order') {
        const args = JSON.parse(input);
        if (args.operation === 'display') return Promise.resolve('{"name":"Seed Lite","context":"2M"}');
        if (args.operation === 'compact') return Promise.resolve('"not empty"');
        if (args.operation === 'same') return Promise.resolve('true');
        const page = JSON.parse(hostSideFold(input));
        if (bad === 'order' && page.rows.length) page.rows.reverse();
        else if (bad === 'route') page.cards[0].chat = 'm/other';
        else page.cards[0].home = 'm/other';
        return Promise.resolve(JSON.stringify(page));
      }
      return Promise.resolve(bad);
    };
    bindModelNamesCore(worker);
    bindSideFoldCore(worker);
    assert.deepEqual(read(), expected.value);
    await drain();
    const n = calls;
    const retry = measured(read);
    assert.deepEqual(retry.value, expected.value);
    assert.ok(retry.clean > 0 && retry.identities >= expected.identities);
    assert.ok(calls >= n + 5);
    await drain();
  }
});

test('scope, ordering, placement and model inputs invalidate hits; unsupported snapshots never truncate', async t => {
  const matrix = replay(t);
  const rows = family();
  const variants = [rows.slice().reverse(), rows.map(r => ({ ...r, manager: 'changed' })),
    rows.map(r => ({ ...r, group: 'other' })), rows.map((r, i) => i === 1 ? { ...r, state: 'working' } : r),
    rows.map((r, i) => i === 1 ? { ...r, foldedUnder: 'other' } : r)];
  for (const changed of variants) {
    const allowed = new Set(['g', 'other']);
    bindSideFoldCore(undefined);
    const expected = foldSideSessions(changed, allowed);
    matrix.cold();
    foldSideSessions(rows, groups);
    await Promise.all(matrix.calls);
    assert.deepEqual(foldSideSessions(changed, allowed), expected);
    assert.equal(matrix.calls.length, 2);
    await Promise.all(matrix.calls);
    assert.deepEqual(foldSideSessions(changed, allowed), expected);
    assert.equal(matrix.calls.length, 2);
  }
  const cross = rows.map((r, i) => i === 1 ? { ...r, foldedUnderMachineId: 'other' } : r);
  const mixed = rows.map((r, i) => i === 1 ? { ...r, manager: '' } : r);
  for (const input of [cross, mixed, [...rows, rows[1]], rows.slice(1), [...rows, ...Array.from({length: 125}, (_, i) => row(String(i)))],
    rows.map((r, i) => i ? r : { ...r, sessionId: 'x'.repeat(129) })]) {
    bindSideFoldCore(undefined);
    const expected = foldSideSessions(input, groups);
    matrix.cold();
    assert.deepEqual(foldSideSessions(input, groups), expected);
    assert.equal(matrix.calls.length, 0);
  }
  matrix.cold();
  assert.equal(foldSideSessions(rows, new Set()).listed.length, rows.length);
  assert.deepEqual(requestHome({ ...ix, folded_under_machine_id: 'elsewhere' }, true), { machine: 'elsewhere', session: 'root' });
  const long = 'x'.repeat(513);
  assert.equal(modelDisplayName(long).length, 513);
  assert.equal(modelCompactDisplayName(long).length, 513);
  assert.equal(sameModelId(long, long), true);
  assert.equal(matrix.calls.length, 0);
  for (const id of ['alpha', 'beta']) {
    assert.equal(modelDisplayName(id), id[0].toUpperCase() + id.slice(1));
    assert.equal(sameModelId('alpha', id), id === 'alpha');
    assert.equal(modelCompactDisplayName(id), id[0].toUpperCase() + id.slice(1));
    assert.equal(requestHome({ ...ix, folded_under: id }, true).session, id);
    await Promise.all(matrix.calls);
  }
  assert.equal(matrix.calls.length, 8);
  await matrix.end();
});

test('a late completion after clear or rebind cannot fill or unlock the new generation', async t => {
  cleanup(t);
  const read = all(family()), expected = read();
  const pending = [];
  const deferred = input => new Promise(resolve => pending.push(() => resolve(
    JSON.parse(input).operation ? hostModelNames(input) : hostSideFold(input))));
  for (const mode of ['clear', 'rebind']) {
    bindSideFoldCore(deferred);
    bindModelNamesCore(deferred);
    assert.deepEqual(read(), expected);
    assert.equal(pending.length, 5);
    if (mode === 'clear') { clearSideFoldCore(); clearModelNamesCore(); }
    else { bindSideFoldCore(deferred); bindModelNamesCore(deferred); }
    assert.deepEqual(read(), expected);
    assert.equal(pending.length, 10);
    pending.splice(0, 5).forEach(finish => finish());
    await drain();
    const notYet = measured(read);
    assert.ok(notYet.clean > 0 && notYet.identities > 2);
    assert.equal(pending.length, 5);
    pending.splice(0).forEach(finish => finish());
    await drain();
    assert.deepEqual(measured(read), { value: expected, identities: 2, clean: 0 });
  }
});
