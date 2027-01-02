import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostChatExport, hostDueGroups, hostGraphLayout } from '../agent-view-core.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections } from './native-core-loader.mjs';

const core = '../../entry/src/main/ets/core/';
const { clearCoreProjectionCaches } = await import(core + 'CoreProjections.ts');
const { exportChatToMarkdown, formatExportTimestamp, CHAT_EXPORT_DEFAULT_LIMIT } = await import(core + 'ChatExport.ts');
const { bindChatExportCore, projectedChatExport } = await import(core + 'ChatExportProjection.ts');
const { layoutGraph } = await import(core + 'ViewGraphRender.ts');
const { bindGraphLayoutCore, projectedGraphLayout } = await import(core + 'GraphLayoutProjection.ts');
const { computeDueBoundaryWaitMs, projectDueBuckets, projectFallbackDueBuckets, PERSONAL_TODOS_DUE_KEYS: keys } =
  await import(core + 'TodoDueBuckets.ts');
const { bindDueGroupsCore, projectedDueJoin, projectedDueFallback, projectedDueWait } = await import(core + 'DueGroupsProjection.ts');
const functions = { coreProjectChatExport: hostChatExport, coreProjectDueGroups: hostDueGroups, coreProjectGraphLayout: hostGraphLayout };
const drain = () => new Promise(resolve => setImmediate(resolve));
const fail = () => assert.fail('unexpected fallback');
const now = Date.parse('2026-12-10T12:00:00Z');
const tomorrow = new Date(now).setHours(24, 0, 0, 0);
const boundary = new Date(now + 900).toISOString();
const messages = [
  { id: 'private-id', role: 'user', text: 'read /file?token=private-value&x=1', at: now },
  { id: 'two', role: 'work', text: 'private-work' },
  { id: 'three', role: 'assistant', text: 'Ready 🎉', at: now + 2000 }
];
const options = { title: 'Export', machineName: 'private-machine', modelName: 'model' };
const style = { header: '# Export\n\n> private-machine · model', title: 'Export', userSpeaker: 'Me',
  assistantSpeaker: 'Assistant', includeTimestamps: true, includeWorkSteps: false, limit: CHAT_EXPORT_DEFAULT_LIMIT };
const items = [
  { id: 'a', hasDue: false, done: false, failedStart: false, dueDayMs: NaN, dueAtMs: NaN, dueEndMs: NaN },
  { id: 'b', hasDue: true, done: true, failedStart: true, dueAtMs: now, dueEndMs: now, private: 'private-notes' }
];
const groups = [
  { key: 'future', totalCount: 1, visibleCount: 1, todoIds: ['a'] },
  { key: 'later', totalCount: 9, visibleCount: 3, todoIds: ['b', 'a', 'a', 'absent'] }
];
const graph = { type: 'graph', direction: 'down', layout: 'layered', folded: ['root'],
  nodes: ['root', 'a', 'b', 'c'].map(id => ({ id, title: 'private-title', group: id === 'root' ? '' : 'team' })),
  edges: [{ from: 'root', to: 'a', label: 'private-label' }, { from: 'root', to: 'b' }, { from: 'a', to: 'c' }, { from: 'b', to: 'c' }] };
const reads = [() => exportChatToMarkdown(messages, options), () => projectDueBuckets(groups, keys, items, false),
  () => projectFallbackDueBuckets(items, now), () => computeDueBoundaryWaitMs(boundary, now, 0), () => layoutGraph(graph, [])];
const all = () => reads.map(read => read());
const probes = [() => projectedChatExport(messages, style, formatExportTimestamp, fail),
  () => projectedDueJoin(groups, keys, items, false, fail), () => projectedDueFallback(items, now, tomorrow, fail),
  () => projectedDueWait(now + 900, now, 0, fail), () => projectedGraphLayout(graph, [], fail)];
function reset() {
  for (const name of Object.keys(functions)) delete native[name];
  resetNativeCoreProjections();
}
function bind(run) {
  bindChatExportCore(raw => run(hostChatExport, raw));
  bindDueGroupsCore(raw => run(hostDueGroups, raw));
  bindGraphLayoutCore(raw => run(hostGraphLayout, raw));
}

test('real registered workers receive only their bounded inputs and hot readers skip the original computation', async t => {
  reset(); t.after(reset);
  const expected = all(), tasks = [], calls = [];
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', task => { tasks.push(task); return execute(task); });
  for (const [name, run] of Object.entries(functions)) native[name] = raw => { calls.push(name); return run(raw); };
  assert.deepEqual(registerNativeCoreProjections().sort(), Object.keys(functions).sort());
  for (let i = 0; i < 8; i++) assert.deepEqual(all(), expected);
  assert.deepEqual(calls, []);
  assert.deepEqual(tasks.map(x => x.fn.name), ['projectChatExport', 'projectDueGroups', 'projectDueGroups', 'projectDueGroups', 'projectGraphLayout']);
  for (const task of tasks) {
    assert.equal(task.args.length, 1);
    assert.equal(typeof task.args[0], 'string');
    assert.ok(!task.args[0].includes('private-'));
  }
  const [doc, join, fallback, wait, layout] = tasks.map(task => JSON.parse(task.args[0]));
  assert.equal(doc.items.length, 2);
  assert.equal(doc.items[0].ts, formatExportTimestamp(now));
  assert.deepEqual(join.groups[1], { key: 'later', total_count: 9, visible_count: 3, todo_ids: groups[1].todoIds });
  assert.equal(fallback.tomorrow_ms, tomorrow);
  assert.deepEqual(wait, { operation: 'wait', now_ms: now, tried: 0, boundary_ms: now + 900 });
  assert.deepEqual(layout.folded, []);
  await drain();
  assert.deepEqual(probes.map(probe => probe()), expected);
  const hot = all();
  assert.deepEqual(hot, expected);
  hot[0].markdown = '';
  hot[1].buckets[0].ids.pop(); hot[2].undatedIds.pop();
  hot[4].at.clear(); hot[4].depth.clear(); hot[4].folds.clear(); hot[4].frames.length = 0;
  assert.deepEqual(all(), expected);
  const other = { ...graph, edges: graph.edges.map(edge => ({ ...edge, label: 'current' })) };
  const current = projectedGraphLayout(other, [], fail);
  assert.ok(current.edges.every((edge, index) => edge === other.edges[index]));
  assert.deepEqual([...current.at.keys()], current.order);
  assert.deepEqual([...current.depth.keys()], current.order);
  assert.equal(tasks.length, 5);
  assert.equal(calls.length, 5);
  for (const clear of [clearCoreProjectionCaches, () => registerCoreProjections({ coreProjectSort: () => '' })]) {
    const before = tasks.length;
    clear(); assert.deepEqual(all(), expected);
    assert.equal(tasks.length, before + 5);
    await drain();
    assert.deepEqual(probes.map(probe => probe()), expected);
  }
  reset(); assert.deepEqual(all(), expected);
  assert.equal(tasks.length, 15);
});

test('an old completion cannot repopulate a cleared cache or unlock a newer task', async t => {
  reset(); t.after(reset);
  const expected = all();
  registerNativeCoreProjections();
  for (const clear of [clearCoreProjectionCaches, resetNativeCoreProjections, () => registerCoreProjections({ coreProjectSort: () => '' })]) {
    const pending = [];
    const attach = () => bind((run, raw) => new Promise(resolve => pending.push(() => resolve(run(raw)))));
    attach(); all();
    const old = pending.splice(0);
    assert.equal(old.length, 5);
    clear();
    if (clear !== clearCoreProjectionCaches) attach();
    all();
    for (const complete of old) complete();
    await drain();
    for (const probe of probes) assert.throws(probe, /unexpected fallback/);
    assert.equal(pending.length, 5);
    for (const complete of pending) complete();
    await drain();
    assert.deepEqual(probes.map(probe => probe()), expected);
  }
});

test('unavailable symbols, invalid JSON, exceptions and plausible wrong answers cannot become hits', async t => {
  reset(); t.after(reset);
  const expected = all();
  for (const name of Object.keys(functions)) {
    for (const mode of ['missing', 'lookup', 'throw']) {
      reset(); Object.assign(native, functions);
      if (mode === 'missing') delete native[name];
      if (mode === 'lookup') Object.defineProperty(native, name, { configurable: true, get() { throw Error('absent'); } });
      if (mode === 'throw') native[name] = () => { throw Error('unavailable'); };
      const registered = registerNativeCoreProjections();
      assert.equal(registered.includes(name), mode === 'throw');
      assert.deepEqual(all(), expected); await drain();
      assert.deepEqual(all(), expected); await drain();
    }
  }
  reset();
  for (const bad of ['', null, false, 0, '{}', '[]', '{', 'null', 'x'.repeat(65537), 'reject', 'throw', 'changed']) {
    let calls = 0;
    bind((run, raw) => {
      calls++;
      if (bad === 'reject') return Promise.reject(Error('refused'));
      if (bad === 'throw') throw Error('missing');
      if (bad !== 'changed') return Promise.resolve(bad);
      const good = run(raw);
      return Promise.resolve(good === '1900' ? '1901' : good.replace('Ready', 'different')
        .replace('"displayCount":', '"displayCount":9,"displayCount":').replace('"depth":{', '"depth":{"unknown":0,'));
    });
    assert.deepEqual(all(), expected); await drain();
    assert.deepEqual(all(), expected); await drain();
    assert.equal(calls, 10);
  }
  for (const field of ['at', 'depth', 'folds', 'size', 'edges', 'order', 'frames']) {
    let calls = 0;
    bindGraphLayoutCore(async raw => {
      calls++;
      const value = JSON.parse(hostGraphLayout(raw));
      if (field === 'at') value.at.a[0] += 0.5;
      else if (field === 'depth') value.depth.c--;
      else if (field === 'folds') value.folds.a++;
      else value[field].pop();
      return JSON.stringify(value);
    });
    assert.deepEqual(reads[4](), expected[4]); await drain();
    assert.deepEqual(reads[4](), expected[4]); await drain();
    assert.equal(calls, 2);
  }
  t.mock.method(taskpool, 'execute', () => { throw Error('refused'); });
  Object.assign(native, functions); registerNativeCoreProjections();
  assert.deepEqual(all(), expected); await drain();
  assert.deepEqual(all(), expected);
});

test('exact export limits, header policy, work, fences and hidden credentials survive reuse', async t => {
  reset(); t.after(reset);
  const samples = [
    [messages, options], [messages, { ...options, includeTimestamps: false }], [messages, { ...options, title: 'New' }],
    [messages, { ...options, machineName: 'another' }], [messages, { ...options, includeWorkSteps: true }],
    [messages, { ...options, limit: 3, truncatedNotice: 'short {omitted}' }],
    [[{ ...messages[0], text: '```\ncode' }], options], [[{ ...messages[0], text: 'a\n\n## b' }], options],
    [[messages[2], messages[2]], options], [[{ ...messages[0], speaker: 'another' }], options],
    [[{ ...messages[0], text: 'a\n\n---\n\nb' }], options], [[{ ...messages[0], text: '  ' }], options]
  ];
  const original = samples.map(args => exportChatToMarkdown(...args));
  bindChatExportCore(async raw => hostChatExport(raw));
  for (const [i, args] of samples.entries()) {
    assert.deepEqual(exportChatToMarkdown(...args), original[i]); await drain();
    assert.deepEqual(exportChatToMarkdown(...args), original[i]); await drain();
    assert.ok(!original[i].markdown.includes('private-value'));
  }
});

test('bounded work, exact dates and retry stop; non-representable and oversized data stays local once', async t => {
  reset(); t.after(reset);
  let calls = 0, fallbackCalls = 0;
  bind(async (run, raw) => { calls++; return run(raw); });
  const local = () => { fallbackCalls++; return undefined; };
  projectedGraphLayout({ ...graph, nodes: Array(301).fill(graph.nodes[0]) }, [], local);
  projectedGraphLayout({ ...graph, edges: Array(601).fill(graph.edges[0]) }, [], local);
  projectedGraphLayout(graph, Array(301).fill('root'), local);
  projectedChatExport([{ ...messages[0], text: 'x'.repeat(65537) }], style, formatExportTimestamp, local);
  projectedDueJoin(groups, ['later'], items, false, local);
  projectedDueJoin(groups, keys, Array(257).fill(items[0]), false, local);
  projectedDueFallback([{ ...items[1], dueAtMs: null }], now, tomorrow, local);
  projectedDueWait(now, NaN, 1, local);
  assert.equal(calls, 0); assert.equal(fallbackCalls, 8);
  for (let n = 0; n <= 8; n++) {
    assert.equal(computeDueBoundaryWaitMs(boundary, now + n, 0), 1900 - n);
    await drain();
  }
  assert.equal(projectedDueWait(now + 900, now + 1, 0, fail), 1899);
  assert.equal(calls, 9);
  computeDueBoundaryWaitMs(boundary, now, 0); await drain();
  assert.equal(calls, 10);
  for (const at of [undefined, now - 1, now, now + 1, now + 21600000, now + 21600001]) {
    for (const tried of [0, 1, 2, 3]) {
      const wait = computeDueBoundaryWaitMs(at === undefined ? undefined : new Date(at).toISOString(), now, tried);
      await drain(); assert.equal(projectedDueWait(at, now, tried, fail), wait);
    }
  }
});

test('shared directed layouts and both fold overrides preserve the full cold reader including map iteration', async t => {
  reset(); t.after(reset);
  const { cases } = JSON.parse(readFileSync(new URL('../../../spec/fixtures/graph-layout/cases.json', import.meta.url), 'utf8'));
  assert.equal(cases.length, 19);
  const samples = cases.flatMap(({ graph }) => [undefined, [], [graph.nodes[0].id]].map(folds => [graph, folds]));
  samples.push([{ nodes: [{ id: 'constructor' }, { id: '__proto__' }, { id: '10' }, { id: '2' }] }, []]);
  const original = samples.map(args => layoutGraph(...args));
  bindGraphLayoutCore(async raw => hostGraphLayout(raw));
  for (const [index, args] of samples.entries()) {
    assert.deepEqual(layoutGraph(...args), original[index]); await drain();
    const hot = projectedGraphLayout(...args, fail);
    assert.deepEqual(hot, original[index]);
    for (const key of ['at', 'folds', 'depth']) assert.deepEqual([...hot[key]], [...original[index][key]]);
  }
});
