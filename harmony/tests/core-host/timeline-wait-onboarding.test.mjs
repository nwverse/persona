import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostTimelineHighlights, hostTodoWait, hostOnboarding } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectTimelineHighlightsOrFallback, projectTodoWaitOrFallback, projectOnboardingOrFallback } =
  await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { applyStarSeqOverlay, classifyItemsTimelineHighlights, normalizeHighlightOrigin, normalizeHighlightMarks } =
  await import('../../entry/src/main/ets/core/TimelineHighlights.ts');
const { rowSummary, detailLines } = await import('../../entry/src/main/ets/core/TodoWaitText.ts');
const { parseTodoWaitKind } = await import('../../entry/src/main/ets/models/TodoWaitWire.ets');
const read = file => JSON.parse(readFileSync(new URL(`../../../${file}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/timeline_wait_onboarding_manifest.json');
assert.deepEqual(Object.keys(manifest).sort(), ['onboarding', 'star_seq', 'timeline_highlights', 'todo_wait']);

function cases(key, path, count) {
  const doc = read('spec/fixtures/' + path);
  if (key !== 'onboarding') assert.equal(doc.version, 1);
  const names = doc.cases.map(row => row.name);
  assert.equal(names.length, count);
  assert.equal(new Set(names).size, count);
  assert.ok(names.every(name => typeof name === 'string' && name.length > 0));
  assert.deepEqual(names, manifest[key]);
  assert.notDeepEqual(names.toReversed(), manifest[key]);
  return doc.cases;
}

function setup({ name, enabled, operations }) {
  const owners = new Map();
  const expected = [];
  for (const event of operations) {
    if (event.op === 'restart') continue;
    const steps = owners.get(event.owner) ?? { computer: 'pending', claude: 'pending', model: 'pending', first_message: 'pending' };
    if (enabled && event.step && !event.want_duplicate) steps[event.step] = event.op === 'skip' ? 'skipped' : 'completed';
    owners.set(event.owner, steps);
    if (event.want_step) assert.equal(steps[event.want_step], event.want_step_status, name);
    const next = { steps: { ...steps }, enabled: event.want_enabled, status: event.want_status, next: event.want_next,
      writes: event.want_writes, duplicate: event.want_duplicate };
    if (event.want_receipt !== undefined) next.receipt = event.want_receipt;
    expected.push(next);
  }
  const events = operations.map(op => Object.fromEntries(Object.entries(op).filter(([key]) => !key.startsWith('want_'))));
  return { name, input: { enabled, operations: events }, expected };
}

const turns = cases('timeline_highlights', 'timeline-highlights/cases.json', 7);
const stars = cases('star_seq', 'timeline-highlights/star-seq-cases.json', 3);
const waits = cases('todo_wait', 'todo-wait/todo_wait.json', 14).map(row => ({ ...row, expected: row.expected.wait }));
const traces = cases('onboarding', 'onboarding/cases.json', 8).map(setup);
const replays = [
  { kind: 'timeline_highlights', rows: [...turns, ...stars], symbol: 'coreProjectTimelineHighlights',
    bind: hostTimelineHighlights, call: projectTimelineHighlightsOrFallback },
  { kind: 'todo_wait', rows: waits, symbol: 'coreProjectTodoWait', bind: hostTodoWait, call: projectTodoWaitOrFallback },
  { kind: 'onboarding', rows: traces, symbol: 'coreProjectOnboarding', bind: hostOnboarding, call: projectOnboardingOrFallback },
];

function timeline(input) {
  return { inputs: input.items ? classifyItemsTimelineHighlights(input.items, input.pending_tool_use_ids, input.starred_item_ids)
    : applyStarSeqOverlay(input.inputs, input.stars) };
}

const invalid = [null, [], {}, { expected: {} }];
test('ArkTS host frames: all 7+3 timeline cases, 14 waits and 8 resumable setup traces', async t => {
  const host = startCore();
  t.after(() => host.kill());
  const reasons = new Set();
  for (const { kind, rows } of replays) {
    for (const { name, input, expected } of rows) {
      const actual = await host.projection(kind, input);
      assert.deepEqual(actual, expected, name);
      if (kind === 'timeline_highlights') assert.deepEqual(actual, timeline(input), name);
      if (kind === 'todo_wait' && actual !== null) {
        assert.equal(parseTodoWaitKind(actual.kind), expected.kind);
        reasons.add(actual.kind);
        const now = Date.parse(input.now);
        for (const reader of [rowSummary, detailLines]) assert.deepEqual(reader(actual, now), reader(expected, now), name);
      }
    }
    for (const bad of invalid) await assert.rejects(host.projection(kind, bad), new RegExp(`${kind}:`));
  }
  assert.equal(reasons.size, 9);
  assert.equal(traces.flatMap(t => t.input.operations).length, 34);
  assert.equal(traces.flatMap(t => t.expected).length, 31);
  for (const [source, wire] of [['patrol', 'scheduled_task'], ['side_conversation', 'conversation']]) {
    const input = { items: [{ id: 'line1#0', seq: 1, role: 'user', kind: 'text', text: 'Check', source: { kind: source } }],
      starred_item_ids: ['line1#0'] };
    const original = timeline(input);
    assert.equal(original.inputs[0].origin, wire);
    assert.deepEqual(await host.projection('timeline_highlights', { ...input, origin_format: 'wire' }), original);
    assert.equal((await host.projection('timeline_highlights', input)).inputs[0].origin, normalizeHighlightOrigin(wire));
  }
  const marks = ['error', 'changed_files', 'decision', 'interrupted', 'conclusion', 'starred', 'delivered', 'needs_you'];
  for (const origin of ['supervision', 'conversation', 'scheduled_task', 'extension', 'system']) {
    const inputs = [{ id: 'u', seq: 1, marks, changed_files: 3, origin }];
    const projected = await host.projection('timeline_highlights', { inputs, stars: [] });
    // The old count field disappears. The same spelling inside marks is an opaque wire value.
    assert.deepEqual(projected, { inputs: [{ id: 'u', seq: 1,
      marks: [...normalizeHighlightMarks(marks), 'changed_files'], origin: normalizeHighlightOrigin(origin) }] });
    assert.deepEqual(normalizeHighlightMarks(projected.inputs[0].marks), normalizeHighlightMarks(marks));
  }
  const future = [{ id: 'hidden', seq: 1, origin: 'later', marks: ['error'] },
    { id: 'kept', seq: 2, origin: 'later', marks: ['z', 'decision', 'a', 'z'] }];
  assert.deepEqual(await host.projection('timeline_highlights', { inputs: future, stars: [{ item_id: 'kept' }] }),
    { inputs: [{ id: 'kept', seq: 2, origin: 'later', marks: ['starred', 'decision', 'z', 'a'] }] });
  await assert.rejects(host.projectionJSON('{"kind":"timeline_highlights","input":{"items":[],"items":[]}}'), /timeline_highlights:/);
  await assert.rejects(host.projection('onboarding', { enabled: true, operations: [{ op: 'restart', want_writes: 1 }] }), /onboarding:/);
  await host.end();
});

test('optional native replays: missing, throwing and invalid hooks fall back once; JSON null never does', t => {
  function clear() {
    for (const { symbol } of replays) delete native[symbol];
    resetNativeCoreProjections();
  }
  t.after(clear);
  const fallback = [() => timeline(turns[0].input), () => rowSummary(waits[0].expected, Date.parse(waits[0].input.now)),
    () => JSON.parse('[{"status":"not_started"}]')];
  function checkFallback() {
    for (const [i, { call }] of replays.entries()) {
      let calls = 0;
      const actual = call('{}', raw => JSON.parse(raw)?.unsupported, () => { calls++; return fallback[i](); });
      assert.deepEqual(actual, fallback[i]());
      assert.equal(calls, 1);
    }
  }
  clear();
  registerNativeCoreProjections();
  checkFallback();
  for (const missing of replays) {
    clear();
    for (const { symbol, bind } of replays) native[symbol] = bind;
    Object.defineProperty(native, missing.symbol, { configurable: true, get() { throw new Error('older library'); } });
    const names = registerNativeCoreProjections();
    for (const { symbol } of replays) {
      assert.equal(names.includes(symbol), symbol !== missing.symbol);
      assert.equal(hasCoreProjection(symbol), symbol !== missing.symbol);
    }
  }
  clear();
  for (const { symbol, bind } of replays) native[symbol] = bind;
  registerNativeCoreProjections();
  registerCoreProjections({ coreProjectSort: () => '' });
  let calls = 0;
  for (const { call, symbol, rows } of replays) {
    for (const { name, input, expected } of rows) {
      assert.deepEqual(call(JSON.stringify(input), JSON.parse, () => { calls++; }), expected, name);
    }
    for (const bad of [...invalid.map(v => JSON.stringify(v)), '{']) assert.equal(getCoreProjections()[symbol](bad), '');
  }
  assert.equal(calls, 0);
  for (const fail of [() => { throw new Error('native'); }, () => '', () => '{', () => '{}']) {
    for (const { symbol } of replays) native[symbol] = fail;
    checkFallback();
  }
  for (const { call } of replays) {
    let count = 0;
    assert.throws(() => call('{}', () => undefined, () => { count++; throw new Error('reader'); }), /reader/);
    assert.equal(count, 1);
  }
  clear();
  for (const { symbol } of replays) assert.equal(hasCoreProjection(symbol), false);
  checkFallback();
});
