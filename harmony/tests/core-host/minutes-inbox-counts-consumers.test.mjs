import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { hostCountsViews, hostInboxSources, hostMinutesWait } from '../agent-view-core.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, registerCoreProjections, resetNativeCoreProjections } from './native-core-loader.mjs';
import { InboxSourceChoiceEntry, inboxStoredSourceVisibility, parseInboxSourceChoiceEntries } from '../support/inbox-sources.mjs';

const { clearCoreProjectionCaches } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { resolveMinutesWait } = await import('../../entry/src/main/ets/core/MinutesWait.ts');
const { bindMinutesWaitCore, projectedMinutesWait } = await import('../../entry/src/main/ets/core/MinutesWaitProjection.ts');
const { bindInboxSourcesCore, projectedInboxChoices, projectedInboxVisibility } =
  await import('../../entry/src/main/ets/core/InboxSourcesProjection.ts');
const { canonicalMetricCount, parseCountsFrame, parseCountsViewObject, utf8ByteLength } =
  await import('../../entry/src/main/ets/core/CountsView.ts');
const { bindCountsViewsCore, projectedCountsView, projectedMetricCount } =
  await import('../../entry/src/main/ets/core/CountsViewProjection.ts');

const functions = { coreProjectMinutesWait: hostMinutesWait, coreProjectInboxSources: hostInboxSources,
  coreProjectCountsViews: hostCountsViews };
const tr = { mode: 'hub', state: 'finishing', final_done: 60, end: 150, text: 'not part of progress' };
const offers = { lark: false, mail: true };
const stored = { known: true, lark: true, mail: false };
const choices = [{ source: ' mail ', name: ' First ', source_label: ' x ', other: 'not an option' },
  { source: 'mail', name: 'Second', source_label: 'x' }, { source: 'mail' }, { source: ' ' }];
const metric = 'agents_needs_you';
const view = { epoch: 'e', rev: 1, as_of: 2, build: 'b', counts: {
  agents_needs_you: { n: 3, keys: [{ id: 'row', cards: ['card'] }] }, todos_needs_you: { n: 0 }, persona_cards: { n: 1 }
}, totals: { agents_needs_you: 17 } };
const kept = { hub: { b: view, a: { ...view, rev: 2 } }, other: { a: view } };
const features = ['counts_view'];
const roster = [{ id: 'b', online: true, counts_view: true }, { id: 'a', online: false }, { id: 'c', online: true, installing: 'update' }];
const make = (source, label, name) => new InboxSourceChoiceEntry(source, label, name);
const wait = () => resolveMinutesWait(tr, 'pending', false);
const presence = () => inboxStoredSourceVisibility(offers, stored);
const options = () => parseInboxSourceChoiceEntries({ source_options: choices });
const parse = () => parseCountsFrame(JSON.stringify({ type: 'counts', manager: 'b', view })).view;
const badge = () => canonicalMetricCount(kept, 'hub', features, roster, metric);
const reads = [wait, presence, options, parse, badge];
const readAll = () => reads.map(fn => fn());
const fail = () => assert.fail('unexpected local computation');
const probes = [() => projectedMinutesWait(tr, 'pending', false, fail),
  () => projectedInboxVisibility(offers, stored.known, stored, fail), () => projectedInboxChoices(choices, make, fail),
  () => projectedCountsView(view, JSON.stringify(view), fail),
  () => projectedMetricCount(kept, 'hub', features, roster, metric, undefined, fail)];
const drain = () => new Promise(resolve => setImmediate(resolve));
function reset() {
  for (const name of Object.keys(functions)) delete native[name];
  resetNativeCoreProjections();
}
function bind(run) {
  bindMinutesWaitCore(input => run(hostMinutesWait, input));
  bindInboxSourcesCore(input => run(hostInboxSources, input));
  bindCountsViewsCore(input => run(hostCountsViews, input));
}
function hot(expected) {
  assert.deepEqual(probes.map(fn => fn()), expected);
  assert.deepEqual(readAll(), expected);
}

test('five real reads schedule one transferable string per task and reuse the complete validated answer', async t => {
  reset();
  t.after(reset);
  const expected = readAll();
  const tasks = [], calls = [];
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', task => { tasks.push(task); return execute(task); });
  for (const [name, run] of Object.entries(functions)) native[name] = raw => { calls.push(name); return run(raw); };
  assert.deepEqual(registerNativeCoreProjections().sort(), Object.keys(functions).sort());
  for (let i = 0; i < 12; i++) assert.deepEqual(readAll(), expected);
  assert.deepEqual(calls, []);
  assert.deepEqual(tasks.map(task => task.fn.name), ['projectMinutesWait', 'projectInboxSources', 'projectInboxSources',
    'projectCountsViews', 'projectCountsViews']);
  assert.ok(tasks.every(task => task.args.length === 1 && typeof task.args[0] === 'string'));
  const [line, visibility, entries, arrival, sum] = tasks.map(task => JSON.parse(task.args[0]));
  assert.deepEqual(line, { minutes_state: 'pending', has_minutes: false,
    transcription: { mode: 'hub', state: 'finishing', final_done: 60, end: 150 } });
  assert.deepEqual(visibility, { operation: 'presence', input: { offers, stored_sources: { lark: true, mail: false } } });
  assert.equal(entries.operation, 'options');
  assert.equal(entries.input.source_options[0].source, ' mail ');
  assert.equal(entries.input.source_options[0].other, undefined);
  assert.deepEqual(arrival.when.view, view);
  assert.equal(arrival.when.event, 'arrived');
  assert.deepEqual(sum.given.kept.map(row => row.manager), ['a', 'b']);
  assert.deepEqual(sum.given.kept[0].view.counts, { agents_needs_you: { n: 3 } });
  await drain();
  assert.equal(calls.length, 5);
  hot(expected);
  const [lineHit, flagsHit, optionsHit, parsed, total] = readAll();
  assert.equal(total, 6);
  assert.equal(optionsHit[0].displayLabel(), 'First');
  assert.ok(optionsHit[0].matches('mail', 'x'));
  lineHit.line = 'writing';
  flagsHit.mail = false;
  optionsHit[0].name = 'changed';
  parsed.counts[metric].keys[0].cards.pop();
  hot(expected);
  for (const clear of [clearCoreProjectionCaches, () => registerCoreProjections({ coreProjectSort: () => '' })]) {
    const before = tasks.length;
    clear();
    assert.deepEqual(readAll(), expected);
    assert.equal(tasks.length, before + 5);
    await drain();
    hot(expected);
  }
  resetNativeCoreProjections();
  assert.deepEqual(readAll(), expected);
  assert.equal(tasks.length, 15);
});

test('clear, reset and rebind fence stale answers and do not release a newer flight', async t => {
  reset();
  t.after(reset);
  const expected = readAll();
  for (const action of ['clear', 'reset', 'bind']) {
    const pending = [];
    const attach = () => bind((project, raw) => new Promise(resolve => pending.push(() => resolve(project(raw)))));
    attach();
    for (let i = 0; i < 10; i++) assert.deepEqual(readAll(), expected);
    assert.equal(pending.length, 5);
    const old = pending.splice(0);
    if (action === 'clear') clearCoreProjectionCaches();
    if (action === 'reset') {
      resetNativeCoreProjections();
      assert.deepEqual(readAll(), expected);
      assert.equal(pending.length, 0);
    }
    if (action !== 'clear') attach();
    assert.deepEqual(readAll(), expected);
    old.forEach(finish => finish());
    await drain();
    for (const probe of probes) assert.throws(probe, /unexpected local/);
    assert.deepEqual(readAll(), expected);
    assert.equal(pending.length, 5);
    pending.splice(0).forEach(finish => finish());
    await drain();
    hot(expected);
    assert.equal(pending.length, 0);
  }
});

test('unavailable exports, worker faults, duplicate fields and structurally valid disagreements stay local', async t => {
  reset();
  t.after(reset);
  const expected = readAll();
  for (const name of Object.keys(functions)) for (const mode of ['absent', 'lookup', 'throw']) {
    reset();
    Object.assign(native, functions);
    if (mode === 'absent') delete native[name];
    if (mode === 'lookup') Object.defineProperty(native, name, { configurable: true, get() { throw Error('old module'); } });
    if (mode === 'throw') native[name] = () => { throw Error('native'); };
    assert.deepEqual(registerNativeCoreProjections().sort(), Object.keys(functions).filter(n => n !== name || mode === 'throw').sort());
    assert.deepEqual(readAll(), expected);
    await drain();
    assert.deepEqual(readAll(), expected);
    await drain();
  }
  reset();
  for (const bad of [undefined, null, false, '', 'null', '[]', '{}', '{', 1, 'throw', 'reject', 'x'.repeat(65537),
    '{"line":"checking","done_minutes":1,"total_minutes":4}', '{"line":"checking","done_minutes":"1","total_minutes":3}',
    '{"lark":false,"mail":true}', '{"lark":false,"lark":true,"mail":true}', '{"lark":true,"mail":true,"extra":true}',
    '[{"source":"mail","source_label":"x","name":"First","display_label":"First"}]',
    '{"kept":[],"totals":{"agents_needs_you":6}}', 'corrupt']) {
    let calls = 0;
    bind((project, raw) => {
      calls++;
      if (bad === 'throw') throw Error('native');
      if (bad === 'reject') return Promise.reject(Error('refused'));
      if (bad === 'corrupt') return Promise.resolve(project(raw).replace('"e"', '"other"').replace('"First"', '"other"')
        .replace('"checking"', '"writing"').replace('"lark":true', '"lark":false'));
      return Promise.resolve(bad);
    });
    assert.deepEqual(readAll(), expected);
    await drain();
    assert.deepEqual(readAll(), expected);
    assert.equal(calls, 10);
    await drain();
  }
  Object.assign(native, functions);
  registerNativeCoreProjections();
  t.mock.method(taskpool, 'execute', () => { throw Error('refused'); });
  assert.deepEqual(readAll(), expected);
  await drain();
  assert.deepEqual(readAll(), expected);
});

test('equal displays still need the exact seconds, offers, choice order, revision and manager scope', async t => {
  reset();
  t.after(reset);
  let calls = 0;
  bind(async (project, raw) => { calls++; return project(raw); });
  const expected = readAll();
  await drain();
  hot(expected);
  assert.equal(calls, 5);
  const changed = [() => resolveMinutesWait({ ...tr, final_done: 61 }, 'pending', false),
    () => inboxStoredSourceVisibility({ ...offers, lark: true }, stored),
    () => parseInboxSourceChoiceEntries({ source_options: [choices[0], choices[2], choices[1], choices[3]] }),
    () => parseCountsViewObject({ ...view, rev: view.rev + 1 }),
    () => canonicalMetricCount(kept, 'hub', features.slice().reverse().concat('extra'), roster, metric)];
  const updated = expected.slice();
  updated[3] = { ...view, rev: view.rev + 1 };
  assert.deepEqual(changed.map(fn => fn()), updated);
  assert.equal(calls, 10);
  await drain();
  assert.deepEqual(changed.map(fn => fn()), updated);
  assert.equal(calls, 10);
  assert.equal(resolveMinutesWait(tr, 'pending', true).line, 'none');
  assert.equal(inboxStoredSourceVisibility({ lark: false, mail: false }, { ...stored, known: false }).mail, true);
  assert.equal(parseInboxSourceChoiceEntries({ source_options: [...choices].reverse() })[1].name, 'Second');
  assert.equal(canonicalMetricCount(kept, 'other', features, roster, metric, 'a'), 3);
  assert.equal(calls, 14);
  await drain();
});

test('every working set is bounded, including zero badges and unknown storage', async t => {
  reset();
  t.after(reset);
  let calls = 0;
  bind(async (project, input) => { calls++; return project(input); });
  for (const [capacity, read] of [
    [8, i => resolveMinutesWait({ ...tr, end: i + 1 }, 'pending', false)],
    [8, i => inboxStoredSourceVisibility({ lark: !!(i & 1), mail: !!(i & 2) }, { known: i !== 8, lark: !!(i & 4), mail: false })],
    [1, i => parseInboxSourceChoiceEntries({ source_options: [{ source: 'mail', name: String(i) }] })],
    [2, i => parseCountsViewObject({ ...view, rev: i })],
    [6, i => canonicalMetricCount({ hub: { a: { ...view, rev: i } } }, 'hub', features, roster, 'todos_needs_you', 'a')]
  ]) {
    clearCoreProjectionCaches();
    calls = 0;
    for (let i = 0; i <= capacity; i++) { read(i); await drain(); }
    assert.equal(calls, capacity + 1);
    read(1);
    assert.equal(calls, capacity + 1);
    read(0);
    assert.equal(calls, capacity + 2);
    await drain();
  }
});

test('unsupported snapshots stay complete and local without a truncated request', t => {
  reset();
  t.after(reset);
  let calls = 0;
  bind(() => { calls++; return Promise.resolve(''); });
  const rows = Array.from({ length: 129 }, (_, i) => ({ source: `source-${i}` }));
  assert.equal(parseInboxSourceChoiceEntries({ source_options: rows }).length, 129);
  const entry = parseInboxSourceChoiceEntries({ source_options: [{ source: ' a ', name: 1 }] })[0];
  assert.equal(entry.displayLabel(), 'a');
  const wait = resolveMinutesWait({ ...tr, final_done: -0 }, 'pending', false);
  assert.ok(Object.is(wait.doneMinutes, -0));
  assert.deepEqual(resolveMinutesWait({ ...tr, end: Infinity }, 'pending', false), { line: 'checking' });
  assert.equal(canonicalMetricCount(kept, 'hub', features, Array(65).fill(roster[0]), metric), 195);
  assert.equal(calls, 0);
});

test('the byte guard runs before lookup; non-wire values and local-only row shapes cannot reuse a valid view', async t => {
  reset();
  t.after(reset);
  let calls = 0;
  bindCountsViewsCore(async raw => { calls++; return hostCountsViews(raw); });
  const exact = { ...view, build: '界' + 'x'.repeat(16384 - utf8ByteLength(JSON.stringify(view)) - 2) };
  assert.equal(utf8ByteLength(JSON.stringify(exact)), 16384);
  assert.deepEqual(parseCountsViewObject(exact), exact);
  await drain();
  assert.deepEqual(parseCountsViewObject(exact), exact);
  assert.equal(parseCountsViewObject(exact, 16383), undefined);
  assert.equal(parseCountsViewObject({ ...exact, build: exact.build + 'x' }), undefined);
  assert.equal(parseCountsFrame({ type: 'counts', manager: 'm', view: { ...exact, build: exact.build + 'x' } }).valid, false);
  assert.equal(calls, 1);
  const zero = { ...view, rev: 0 };
  assert.deepEqual(parseCountsViewObject(zero), zero);
  await drain();
  assert.ok(Object.is(parseCountsViewObject({ ...zero, rev: -0 }).rev, -0));
  assert.equal(parseCountsViewObject({ ...zero, rev: 8, toJSON: () => zero }).rev, 8);
  const invalid = { ...view, counts: { [metric]: { n: 1, keys: [{ id: '' }] } } };
  assert.equal(parseCountsViewObject(invalid), undefined);
  const future = { ...view, counts: { [metric]: { n: 1, held: [{ id: 'r', why: 'future' }] } } };
  for (let i = 0; i < 2; i++) {
    assert.deepEqual(parseCountsViewObject(future).counts[metric].held[0], { id: 'r', why: { unknown: 'future' }, rawWhy: 'future' });
    await drain();
  }
  assert.equal(calls, 2);
});

test('full scoped signature, not a copied total, epoch or rev alone, selects each badge', async t => {
  reset();
  t.after(reset);
  let calls = 0;
  bindCountsViewsCore(async raw => { calls++; return hostCountsViews(raw); });
  const live = { hub: { a: structuredClone(kept.hub.a), b: structuredClone(kept.hub.b) } };
  const list = structuredClone(roster);
  const count = (id = metric, manager) => canonicalMetricCount(live, 'hub', features, list, id, manager);
  assert.equal(count(), 6);
  await drain();
  assert.equal(count(), 6);
  assert.equal(calls, 1);
  live.hub.a.counts[metric].n = 1;
  assert.equal(count(), 4);
  await drain();
  assert.equal(count(metric, 'a'), 1);
  await drain();
  assert.equal(count('todos_needs_you'), 0);
  await drain();
  assert.equal(count('persona_cards'), 2);
  await drain();
  assert.equal(calls, 5);
  list[1].online = true;
  assert.equal(count(), undefined);
  list[1].counts_view = true;
  assert.equal(count(), 4);
  await drain();
  assert.equal(calls, 6);
  delete live.hub.b.counts[metric];
  assert.equal(count(), undefined);
  delete live.hub.b;
  assert.equal(count(), undefined);
  assert.equal(canonicalMetricCount(kept, 'hub', [], roster, metric), undefined);
  assert.equal(canonicalMetricCount(kept, 'hub', features, [roster[0], roster[0]], metric), 6);
  assert.equal(canonicalMetricCount(kept, 'hub', features, [roster[0], roster[0]], metric, 'b'), undefined);
  assert.equal(calls, 6);
});

test('all shared wait lines, presence cases, choices and count samples compare cold and hot against the real Rust helper', async t => {
  reset();
  t.after(reset);
  const fixtures = name => JSON.parse(readFileSync(new URL(`../../../spec/fixtures/${name}.json`, import.meta.url))).cases;
  const cases = [];
  for (const row of fixtures('minutes-wait/cases')) cases.push([row.name, () => resolveMinutesWait(row.transcription, row.minutes_state, row.has_minutes)]);
  for (const { name, input } of fixtures('inbox-sources/presence')) cases.push([name, () => inboxStoredSourceVisibility(input.offers,
    { known: !!input.stored_sources, lark: true, mail: true, ...input.stored_sources })]);
  for (const { name, input } of fixtures('inbox-sources/options')) cases.push([name, () => parseInboxSourceChoiceEntries(input)]);
  for (const { name, expected } of fixtures('counts/view_samples')) cases.push([name, () => parseCountsViewObject(expected.view)]);
  cases.push(['badge', badge], ['equal rounded minute, distinct seconds', () => resolveMinutesWait({ ...tr, final_done: 119.99999999999999 }, 'pending', false)],
    ['modified label', () => parseInboxSourceChoiceEntries({ source_options: choices.slice().reverse() })]);
  const original = cases.map(([, read]) => read());
  const host = startCore();
  t.after(() => host.kill());
  let calls = 0, pending;
  bind((fn, raw) => {
    calls++;
    const kind = fn === hostCountsViews ? 'counts_views' : fn === hostMinutesWait ? 'minutes_wait' : 'inbox_sources';
    pending = host.projection(kind, JSON.parse(raw)).then(JSON.stringify);
    return pending;
  });
  let hits = 0;
  for (const [i, [name, read]] of cases.entries()) {
    clearCoreProjectionCaches();
    calls = 0;
    assert.deepEqual(read(), original[i], name);
    await pending;
    const again = read();
    assert.deepEqual(again, original[i], name);
    assert.equal(JSON.stringify(again), JSON.stringify(original[i]), name);
    if (calls === 1) hits++;
    await pending;
  }
  assert.ok(hits >= 30, `validated repeats: ${hits}`);
  await host.end();
});
