import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { hostDueGroups, hostAttentionDecay, hostScreenInput } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';
import { projectDueGroupsOrFallback, projectAttentionDecayOrFallback, projectScreenInputOrFallback }
  from '../../entry/src/main/ets/core/CoreProjections.ts';
import { computeDueGroups, computeDueBoundaryWaitMs, projectDueBuckets, projectFallbackDueBuckets,
  PERSONAL_TODOS_DUE_KEYS } from '../../entry/src/main/ets/core/TodoDueBuckets.ts';

const file = name => fileURLToPath(new URL('../../../' + name, import.meta.url));
const { manifest, cases } = JSON.parse(execFileSync('python3', ['-I', file('native/app-core/tests/due_decay_scroll_cases.py')]));
const source = JSON.parse(readFileSync(file('spec/fixtures/due-groups/cases.json'), 'utf8')).cases;
const suites = [
  { kind: 'due_groups', symbol: 'coreProjectDueGroups', hook: hostDueGroups, project: projectDueGroupsOrFallback,
    names: { due_board: 'due', due_personal: 'due', due_calendar: 'due', due_join: 'due', due_fallback: 'due', due_wait: 'wait' } },
  { kind: 'attention_decay', symbol: 'coreProjectAttentionDecay', hook: hostAttentionDecay, project: projectAttentionDecayOrFallback,
    names: { stats: 'stats', policy: 'policy' } },
  { kind: 'screen_input', symbol: 'coreProjectScreenInput', hook: hostScreenInput, project: projectScreenInputOrFallback,
    names: { decode: 'valid', encode: 'valid', invalid: 'invalid' } },
];
const counts = { due: 9, wait: 9, stats: 4, policy: 11, valid: 9, invalid: 6 };
assert.deepEqual(Object.keys(manifest).sort(), Object.keys(counts).sort());
assert.deepEqual(Object.keys(cases).sort(), suites.flatMap(s => Object.keys(s.names)).sort());

function* rows(suite) {
  for (const [key, list] of Object.entries(suite.names)) {
    const names = cases[key].map(row => row.name);
    assert.equal(names.length, counts[list]);
    assert.equal(new Set(names).size, counts[list]);
    assert.deepEqual(names, manifest[list]);
    assert.notDeepEqual(names.toReversed(), manifest[list]);
    yield* cases[key];
  }
}

const bad = [null, [], {}, { expected: {} }];
test('ArkTS host frames return all 93 complete results, including null waits and scroll refusals', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const suite of suites) {
    for (const { name, input, expected } of rows(suite)) {
      assert.deepEqual(await host.projection(suite.kind, input), expected, name);
    }
    for (const input of bad) await assert.rejects(host.projection(suite.kind, input), new RegExp(`${suite.kind}:`));
  }
  await assert.rejects(host.projectionJSON('{"kind":"due_groups","input":{"operation":"wait","now_ms":0,"tried":1,"tried":2}}'), /due_groups:/);
  await assert.rejects(host.projection('screen_input', { operation: 'decode', hex: 'gg' }), /screen_input:/);
  const decode = hex => host.projection('screen_input', { operation: 'decode', hex: 'c801010200ffffff' + hex });
  for (const delta of ['7fc00000', '7f800000', 'ff800000']) {
    for (const pair of [delta + '00000000', '00000000' + delta]) assert.deepEqual(await decode(pair), { error: 'delta' });
  }
  const minusZero = await decode('8000000000000000');
  assert.ok(Object.is(minusZero.dy, -0));
  assert.equal(minusZero.hex, 'c8010102000000008000000000000000');
  await host.end();
});

test('the original calendar, hub join and wait readers agree with all shared cases', async t => {
  const host = startCore();
  t.after(() => host.kill());
  const previous = process.env.TZ;
  t.after(() => { if (previous === undefined) delete process.env.TZ; else process.env.TZ = previous; });
  for (const [i, { items, now, zone, name }] of source.entries()) {
    process.env.TZ = zone === 'Local' ? 'UTC' : zone;
    const calendar = computeDueGroups(items, Date.parse(now), zone);
    if (zone === 'Local') {
      // The TS calendar exposes the resolved machine name; the shared label is deliberately anonymous.
      assert.equal(calendar.zone, Intl.DateTimeFormat().resolvedOptions().timeZone);
    }
    const actual = await host.projection('due_groups', cases.due_calendar[i].input);
    assert.deepEqual(actual, zone === 'Local' ? { ...calendar, zone: '' } : calendar, name);
    const fallback = cases.due_fallback[i].input;
    assert.deepEqual(await host.projection('due_groups', fallback), projectFallbackDueBuckets(fallback.items, fallback.now_ms), name);
    const join = cases.due_join[i].input;
    const groups = calendar.groups.map(g => ({ key: g.key, todoIds: g.todo_ids, totalCount: g.total_count, visibleCount: g.visible_count }));
    assert.deepEqual(await host.projection('due_groups', join), projectDueBuckets(groups, PERSONAL_TODOS_DUE_KEYS, join.items, false), name);
  }
  for (const { input } of cases.due_wait) {
    const { boundary_ms, now_ms, tried } = input;
    const iso = boundary_ms === null ? undefined : new Date(boundary_ms).toISOString();
    assert.equal(await host.projection('due_groups', input), computeDueBoundaryWaitMs(iso, now_ms, tried) ?? null);
  }
  await host.end();
});

test('each native hook is optional; partial registration retains it and refusal runs the supplied reader once', t => {
  function reset() {
    for (const { symbol } of suites) delete native[symbol];
    resetNativeCoreProjections();
  }
  t.after(reset);
  function fallback() {
    for (const suite of suites) {
      let calls = 0;
      const read = () => { calls++; return 'pure'; };
      assert.equal(suite.project('{}', raw => JSON.parse(raw)?.unsupported, read), 'pure');
      assert.equal(calls, 1);
    }
  }
  registerNativeCoreProjections();
  fallback();
  for (const missing of suites) {
    reset();
    for (const { symbol, hook } of suites) native[symbol] = hook;
    Object.defineProperty(native, missing.symbol, { configurable: true, get() { throw new Error('old module'); } });
    const names = registerNativeCoreProjections();
    for (const { symbol } of suites) {
      assert.equal(names.includes(symbol), symbol !== missing.symbol);
      assert.equal(hasCoreProjection(symbol), symbol !== missing.symbol);
    }
  }
  reset();
  for (const { symbol, hook } of suites) native[symbol] = hook;
  registerNativeCoreProjections();
  registerCoreProjections({ coreProjectSort: () => '' });
  for (const suite of suites) {
    for (const { input, expected, name } of rows(suite)) {
      const actual = suite.project(JSON.stringify(input), JSON.parse, () => assert.fail(`unexpected fallback for ${name}`));
      assert.deepEqual(actual, expected, name);
    }
    for (const input of [...bad.map(b => JSON.stringify(b)), '{']) assert.equal(getCoreProjections()[suite.symbol](input), '');
  }
  for (const fail of [() => { throw new Error('native'); }, () => '', () => '{', () => '{}']) {
    for (const { symbol } of suites) native[symbol] = fail;
    fallback();
  }
  for (const { project } of suites) {
    let calls = 0;
    assert.throws(() => project('{}', () => undefined, () => { calls++; throw new Error('reader'); }), /reader/);
    assert.equal(calls, 1);
  }
  reset();
  fallback();
});
