import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { hostFoldChanges, hostSidebarChats } from '../agent-view-core.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, registry, resetNativeCoreProjections } from './native-core-loader.mjs';

const { ResourceRow } = await import('../../entry/src/main/ets/models/Wire.ets');
const { assistantSidebarChats, ScheduledChatOrigins } = await import('../../entry/src/main/ets/models/AssistantRecentChats.ets');
const { orthogonalSidebarChats } = await import('../../entry/src/main/ets/models/OrthogonalSidebarChats.ets');
const { bindSidebarChatsCore } = await import('../../entry/src/main/ets/core/SidebarChatProjection.ts');
const { bindFoldChangesCore } = await import('../../entry/src/main/ets/core/FoldChangesProjection.ts');
const { extractTurnChangesFromRaw, turnChangesFromWork } = await import('../../entry/src/main/ets/core/WorkPresentation.ts');
const { projectToolTurn } = await import('../../entry/src/main/ets/core/Domain.ts');
const fixtures = name => JSON.parse(readFileSync(new URL(`../../../spec/fixtures/${name}/cases.json`, import.meta.url))).cases;
const drain = () => new Promise(resolve => setImmediate(resolve));
const chat = (id, fields = {}) => ResourceRow.from({ machine_id: 'm', session_id: id, title: 'private-topic', ...fields }, 'conversation');
const history = new ScheduledChatOrigins([], []);
const sidebarReaders = [assistantSidebarChats, orthogonalSidebarChats];

function sidebar(reader, rows, options = {}, order = [], running, limit, tasks = history, grouped = new Set()) {
  return () => reader(rows, 'main', 'm', options, tasks, 'group', 'manager', order, running,
    ...(reader === orthogonalSidebarChats ? [grouped] : []), limit);
}

// A successful dispatch alone is not proof of consumption. Count the old row sort and byPath fold
// while the synchronous reader runs, never across an await or another test.
function readSidebar(read) {
  const sort = Array.prototype.sort;
  let sorts = 0;
  Array.prototype.sort = function (...args) {
    if (this[0] instanceof ResourceRow) sorts++;
    return sort.apply(this, args);
  };
  try { return { result: read(), sorts }; }
  finally { Array.prototype.sort = sort; }
}

function readChanges(read) {
  const forEach = Map.prototype.forEach;
  let folds = 0;
  Map.prototype.forEach = function (...args) {
    const first = this.values().next().value;
    if (first && typeof first === 'object' && 'add' in first && 'created' in first) folds++;
    return forEach.apply(this, args);
  };
  try { return { result: read(), folds }; }
  finally { Map.prototype.forEach = forEach; }
}

function sameSidebar(before, after) {
  assert.deepEqual(after, before);
  for (const section of ['directions', 'pinned', 'recent']) {
    after[section].forEach((row, i) => assert.equal(row, before[section][i]));
  }
}

function paired(id, tool, args, error = false) {
  return [{ kind: 'tool_use', tool_use_id: id, tool_name: tool, tool_input: args },
    { kind: 'tool_result', tool_use_id: id, is_error: error, text: 'private-receipt' }];
}

function changeReaders(items, cwd = '') {
  const records = items.map((item, i) => ({ id: `row-${i}`, seq: i + 1, ...item }));
  const work = projectToolTurn('turn', records, false);
  const raw = JSON.stringify(records);
  return [() => extractTurnChangesFromRaw(raw), () => turnChangesFromWork(work, cwd)];
}

function install(t) {
  const tasks = [];
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', async task => {
    tasks.push(task);
    return execute(task);
  });
  native.coreProjectSidebarChats = hostSidebarChats;
  native.coreProjectFoldChanges = hostFoldChanges;
  registerNativeCoreProjections();
  t.after(() => {
    delete native.coreProjectSidebarChats;
    delete native.coreProjectFoldChanges;
    resetNativeCoreProjections();
  });
  return tasks;
}

// Use one persistent helper per matrix. Bind resets the cache so identical adjacent inputs are cold.
function replay(t, bind, kind) {
  const host = startCore();
  t.after(() => { bind(undefined); host.kill(); });
  let pending;
  let calls = 0;
  return {
    start() {
      calls = 0;
      pending = undefined;
      bind(raw => {
        calls++;
        pending = host.projection(kind, JSON.parse(raw)).then(result => JSON.stringify(result));
        return pending;
      });
    },
    async ready() { await pending; return calls; },
    calls: () => calls,
    end: () => host.end(),
  };
}

const edits = [
  ...paired('private-1', 'Write', { file_path: './private-a', content: 'private-source\n' }),
  ...paired('private-2', 'Edit', { path: 'private-b', old_string: 'a\nb', new_string: 'a\nc' }),
  ...paired('private-3', 'MultiEdit', { file_path: './private-a', edits: [{ old_string: 'a', new_string: 'b\nc' }] }),
];

test('production registration transfers one string per task, consumes both caches and fences clearing and reset', async t => {
  const rows = [chat('a'), chat('b', { updated_at: '2026-10-02T00:00:00Z' })];
  const read = sidebar(orthogonalSidebarChats, rows);
  const [, work] = changeReaders(edits, '/private-root');
  const expected = readSidebar(read), pure = readChanges(work);
  assert.equal(expected.sorts, 1);
  assert.equal(pure.folds, 1);
  assert.equal(pure.result.files[0].created, true);
  assert.equal(pure.result.files[0].path, '/private-root/private-a');
  assert.equal(pure.result.files[0].additions, 4);
  const tasks = install(t);
  assert.deepEqual(readSidebar(read), expected);
  assert.deepEqual(readChanges(work), pure);
  assert.equal(tasks.length, 2);
  for (const task of tasks) {
    assert.equal(task.args.length, 1);
    assert.equal(typeof task.args[0], 'string');
    assert.ok(!task.args[0].includes('private'));
  }
  assert.deepEqual(tasks.map(task => task.fn.name), ['projectSidebarChats', 'projectFoldChanges']);
  await drain();
  const hit = readSidebar(read);
  assert.equal(hit.sorts, 0);
  sameSidebar(expected.result, hit.result);
  assert.deepEqual(readChanges(work), { result: pure.result, folds: 0 });
  const fresh = rows.map(row => row.copy());
  const next = readSidebar(sidebar(assistantSidebarChats, fresh));
  assert.equal(next.sorts, 0);
  assert.equal(next.result.recent[0], fresh[1]);
  const [, other] = changeReaders(edits, '/other');
  const changed = readChanges(other);
  assert.equal(changed.folds, 0);
  assert.equal(changed.result.files[0].path, '/other/private-a');
  assert.equal(tasks.length, 2);
  registry.clearNativeCoreCaches();
  assert.deepEqual(readSidebar(read), expected);
  assert.deepEqual(readChanges(work), pure);
  resetNativeCoreProjections();
  await drain();
  assert.deepEqual(readSidebar(read), expected);
  assert.deepEqual(readChanges(work), pure);
  assert.equal(tasks.length, 4);
});

test('both sidebar readers preserve all 39 shared input rosters, including the finer same-millisecond tie', async t => {
  const matrix = replay(t, bindSidebarChatsCore, 'sidebar_chats');
  const cases = fixtures('sidebar-chats');
  assert.equal(cases.length, 39);
  for (const reader of sidebarReaders) {
    let hits = 0, small = 0, incompatible = 0;
    for (const { name, input } of cases) {
      const a = input.assistant;
      const rows = input.conversations.map(record => ResourceRow.from(record, 'conversation'));
      const read = () => reader(rows, a.main ?? '', a.machine_id, a, history, '', '', a.conversation_order ?? [],
        new Set(input.running), ...(reader === orthogonalSidebarChats ? [new Set()] : []), input.recent_limit);
      bindSidebarChatsCore(undefined);
      const pure = read();
      matrix.start();
      sameSidebar(pure, read());
      const calls = await matrix.ready();
      const warm = readSidebar(read);
      sameSidebar(pure, warm.result);
      if (calls === 0) {
        assert.ok(pure.recent.length < 2, name);
        small++;
      } else if (name === 'same_millisecond') {
        assert.equal(warm.sorts, 1);
        incompatible++;
      } else {
        assert.equal(warm.sorts, 0, name);
        hits++;
      }
      assert.equal(matrix.calls(), calls);
    }
    assert.deepEqual({ hits, small, incompatible }, { hits: 29, small: 9, incompatible: 1 });
  }
  await matrix.end();
});

test('real sidebar contract infers attention for blank state and uses task_chats only for a blank origin', async t => {
  const host = startCore();
  t.after(() => host.kill());
  const one = (fields, task_chats, show = false) => host.projection('sidebar_chats', {
    assistant: { machine_id: 'hub', recent_task_chats: show }, task_chats,
    conversations: [{ machine_id: 'm', session_id: 'row', ...fields }] });
  const legacy = { status: 'blocked', pending_interactions: 1 };
  assert.deepEqual((await one(legacy)).waiting, ['row']);
  assert.deepEqual((await one({ ...legacy, state: '' })).waiting, ['row']);
  assert.deepEqual((await one({ ...legacy, state: 'idle' })).recent, ['row']);
  for (const status of ['idle', 'working', 'blocked', 'done', 'offline', 'future']) {
    for (const pending_interactions of [0, 1]) for (const turn_error of ['', 'failed']) {
      const row = { status, pending_interactions, turn_error };
      const missing = await one(row);
      for (const state of [null, '', ' \t']) assert.deepEqual(await one({ ...row, state }), missing);
    }
  }
  for (const origin of [undefined, null, '', '  ', ' task ', 'user', 'channel', 'future']) {
    const trimmed = origin?.trim();
    for (const membership of [undefined, null, [], ['other'], [' row ']]) {
      for (const show of [false, true]) {
        const hidden = !show && (trimmed === 'task' || (!trimmed && membership?.[0] === ' row '));
        assert.deepEqual((await one({ origin }, membership, show)).recent, hidden ? [] : ['row']);
      }
    }
  }
  await host.end();
});

test('scope, pins, direction modes, scheduled history, activity, manual order and every limit mode remain local', async t => {
  const matrix = replay(t, bindSidebarChatsCore, 'sidebar_chats');
  const tasks = new ScheduledChatOrigins([{ run_session_id: 'run' }], []);
  let seen = 0;
  for (const reader of sidebarReaders) for (const origin of [undefined, '', '  ', ' task ', 'task', 'channel', 'spawned']) {
    for (const state of [undefined, '', 'working', 'background_waiting', 'unread', 'needs_you']) {
      const rows = [chat('main'), chat('main', { machine_id: 'other' }), chat('leader'), chat('pinned', { origin: 'task' }),
        chat('run', { origin }), chat('background'), chat('archived', { archived: true }), chat('foreign', { manager: 'other' }),
        chat('aside', { origin: ' aside ' }), chat('outside').copy('other'), chat('first'), chat('second'), chat('z', { state,
          status: 'working', pending_interactions: 1 }), chat('b', { updated_at: '2026-09-03T09:00:00+01:00' }), chat('a')];
      for (const show of [false, true]) for (const limit of [undefined, -1, 0, 1, 5, 8]) for (const active of [false, true]) {
        const options = { main: 'main', leaders: ['leader'], pinned_conversations: ['pinned'],
          background_supervisor: 'background', recent_task_chats: show };
        const order = active ? ['first', 'second', 'first', 'missing'] : [];
        const read = sidebar(reader, rows, options, order, active ? new Set(['b']) : undefined, limit, tasks, new Set(['leader']));
        bindSidebarChatsCore(undefined);
        const pure = read();
        if (limit === 0) {
          assert.equal(pure.recent.includes(rows[4]), show || origin === 'spawned');
          assert.ok(pure.recent.includes(rows[1]));
        }
        matrix.start();
        sameSidebar(pure, read());
        assert.equal(await matrix.ready(), 1);
        const hit = readSidebar(read);
        assert.equal(hit.sorts, 0);
        assert.equal(matrix.calls(), 1);
        sameSidebar(pure, hit.result);
        seen++;
      }
    }
  }
  assert.equal(seen, 2016);
  await matrix.end();
});

test('both turn readers replay all 13 runs without changing byte order, exactness, paths or created flags', async t => {
  const matrix = replay(t, bindFoldChangesCore, 'fold_changes');
  const localOnly = new Set(['codex_whole_file', 'only_successful_edits', 'no_edits']);
  const cases = fixtures('fold-changes');
  assert.equal(cases.length, 13);
  let hits = 0;
  for (const { name, input } of cases) for (const read of changeReaders(input.items, '/fixture')) {
    bindFoldChangesCore(undefined);
    const pure = readChanges(read);
    matrix.start();
    assert.deepEqual(readChanges(read), pure);
    assert.equal(await matrix.ready(), localOnly.has(name) ? 0 : 1, name);
    const warm = readChanges(read);
    assert.equal(JSON.stringify(warm.result), JSON.stringify(pure.result), name);
    assert.equal(warm.folds, localOnly.has(name) ? pure.folds : 0, name);
    if (!localOnly.has(name)) hits++;
  }
  assert.equal(hits, 20);
  await matrix.end();
});

test('real conditional fold admits only exact matches for multiline edits, receipt history and repeated paths', async t => {
  const matrix = replay(t, bindFoldChangesCore, 'fold_changes');
  const texts = ['', 'A', 'B', 'A\n', 'A\nB', 'A\nB\nC', 'x\nB\ny', '\n', 'A\r\n', 'C\nB\nA'];
  let hits = 0, declined = 0, count = 0;
  for (const old_string of texts) for (const new_string of texts) for (const base of ['Edit', 'MultiEdit']) {
    if (!old_string && !new_string) continue;
    const pair = { old_string, new_string };
    const edit = paired('two', base, { path: 'file', ...(base === 'Edit' ? pair : { edits: [pair] }) });
    const items = [...paired('one', 'Write', { path: './file', content: 'first\n' }), ...edit,
      ...paired('three', 'Edit', { path: '../second', old_string: 'x', new_string: 'z' })];
    for (const read of changeReaders(items, '/work/')) {
      bindFoldChangesCore(undefined);
      const pure = readChanges(read);
      assert.equal(pure.folds, 1);
      matrix.start();
      assert.deepEqual(readChanges(read), pure);
      assert.equal(await matrix.ready(), 1);
      const warm = readChanges(read);
      assert.equal(JSON.stringify(warm.result), JSON.stringify(pure.result));
      if (old_string === 'A\nB\nC' && new_string === 'x\nB\ny') {
        // Rust retains the middle line. The local prefix/suffix algorithm counts all three changed.
        assert.equal(warm.folds, 1);
      }
      if (warm.folds) {
        assert.equal(await matrix.ready(), 2);
        declined++;
      } else {
        assert.equal(matrix.calls(), 1);
        hits++;
      }
      count++;
    }
  }
  // 81 pairs have no common line within the changed middle. The other 18 require TS,
  // for each of two tools and two real readers.
  assert.deepEqual({ count, hits, declined }, { count: 396, hits: 324, declined: 72 });
  await matrix.end();
});

test('a second diff header resets the native hunk but cannot drop a locally counted line on a repeat read', async t => {
  const matrix = replay(t, bindFoldChangesCore, 'fold_changes');
  const diff = '@@ -1 +1 @@\n-old\n+first\ndiff --git a/next b/next\n+outside';
  for (const read of changeReaders(paired('id', 'Edit', { path: 'file', diff }))) {
    bindFoldChangesCore(undefined);
    const pure = readChanges(read);
    assert.equal(pure.result.totalAdditions, 2);
    assert.equal(pure.folds, 1);
    matrix.start();
    assert.deepEqual(readChanges(read), pure);
    assert.equal(await matrix.ready(), 1);
    assert.deepEqual(readChanges(read), pure);
    assert.equal(await matrix.ready(), 2);
  }
  await matrix.end();
});

test('unbound, failed, empty, oversized, malformed, truncated and valid but incorrect replies keep the TS result', async t => {
  t.after(resetNativeCoreProjections);
  const read = sidebar(assistantSidebarChats, [chat('a'), chat('b')]);
  const [raw, work] = changeReaders(edits, '/work');
  const pure = readSidebar(read), expected = [readChanges(raw), readChanges(work)];
  assert.equal(pure.sorts, 1);
  const section = { directions: [], groups: [], waiting: [], pinned: [], recent: ['a', 'b'] };
  const bad = ['', 'not JSON', '{"changes":[', '{"recent":', 'null', '[]', '{}', 'x'.repeat(65537),
    ...[['a'], ['a', 'a'], ['a', 'foreign'], ['b', 'a']].map(recent => JSON.stringify({ ...section, recent })),
    JSON.stringify({ ...section, waiting: ['b'] }), JSON.stringify({ changes: [] }),
    JSON.stringify({ changes: [{ path: '0', add: 4, del: 1, exact: true }, { path: '1', add: 1, del: 0, exact: true }] }),
    null];
  for (const value of bad) {
    const worker = async () => { if (value === null) throw new Error('refused'); return value; };
    bindSidebarChatsCore(worker);
    assert.deepEqual(readSidebar(read), pure);
    await drain();
    assert.deepEqual(readSidebar(read), pure);
    for (const [index, reader] of [raw, work].entries()) {
      bindFoldChangesCore(worker);
      assert.deepEqual(readChanges(reader), expected[index]);
      await drain();
      assert.deepEqual(readChanges(reader), expected[index]);
    }
  }
});

test('unsupported inputs never enqueue a truncated snapshot or change which calls count', async t => {
  t.after(resetNativeCoreProjections);
  const rows = Array.from({ length: 129 }, (_, i) => chat(String(i)));
  const reads = [sidebar(assistantSidebarChats, rows, {}, [], undefined, 0),
    sidebar(orthogonalSidebarChats, [chat('x'), chat('x', { machine_id: 'other' })]),
    sidebar(assistantSidebarChats, [chat('a'), chat('b', { updated_at: 'long'.repeat(17) })]),
    sidebar(orthogonalSidebarChats, rows.slice(0, 2), {}, Array(129).fill('a'))];
  const local = reads.map(read => read());
  assert.equal(local[0].recent.length, 129);
  let calls = 0;
  const never = async () => { calls++; return ''; };
  bindSidebarChatsCore(never);
  reads.forEach((read, i) => sameSidebar(local[i], read()));
  const write = { file_path: 'a', content: 'x\ny' };
  for (const items of [paired('id', 'Write', write, true), paired('id', 'Write', write).slice(0, 1),
    paired('id', 'NotebookEdit', { notebook_path: 'file' }), paired('id', 'Write', { ...write, content: 'x'.repeat(16385) }),
    paired('id', 'Write', { ...write, content: '\n'.repeat(1024) }),
    [...paired('dup', 'Write', write), ...paired('dup', 'Write', write)],
    // The raw format uses work_fold; inspectionSteps receives Domain's fold record.
    [...edits, ...['work_fold', 'fold'].map(kind => ({ kind, fold: { changes: [{ path: 'a', add: 5, del: 3, exact: false }] } }))],
    Array.from({ length: 129 }, (_, i) => paired(String(i), 'Write', write)).flat()]) {
    for (const reader of changeReaders(items, '/work')) {
      bindFoldChangesCore(undefined);
      const expected = readChanges(reader);
      bindFoldChangesCore(never);
      assert.deepEqual(readChanges(reader), expected);
    }
  }
  assert.equal(calls, 0);
});
