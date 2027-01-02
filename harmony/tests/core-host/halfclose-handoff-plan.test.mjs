import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import { test } from 'node:test';
import { halfcloseCases, handoffCases, planCases, receiptCases, webHandoff } from '../../../native/app-core/tests/halfclose_handoff_plan_cases.mjs';
import * as hooks from '../../entry/src/main/ets/core/CoreProjections.ts';
import { hostPortHalfclose, hostHandoffTodoSync, hostPlanSnapshot } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';

const addon = process.env.PERSONA_SNAPSHOT_NAPI ? createRequire(import.meta.url)(process.env.PERSONA_SNAPSHOT_NAPI) : null;
const suites = [
  { kind: 'port_halfclose', rows: halfcloseCases, host: hostPortHalfclose,
    symbol: 'coreProjectPortHalfclose', project: hooks.projectPortHalfcloseOrFallback },
  { kind: 'handoff_todo_sync', rows: handoffCases, host: hostHandoffTodoSync,
    symbol: 'coreProjectHandoffTodoSync', project: hooks.projectHandoffTodoSyncOrFallback },
  { kind: 'plan_snapshot', rows: planCases, host: hostPlanSnapshot,
    symbol: 'coreProjectPlanSnapshot', project: hooks.projectPlanSnapshotOrFallback },
];

for (const { kind, rows, host, symbol, project } of suites) {
  test(`${kind}: ${rows.length} complete results through host replay and ${addon ? 'Node-API' : 'helper'} hook`, async t => {
    const core = startCore();
    t.after(() => core.kill());
    t.after(hooks.resetCoreProjections);
    if (addon) {
      assert.equal(typeof addon[symbol], 'function');
      for (const bad of [null, 0, '{', '{}', '[]']) assert.throws(() => addon[symbol](bad));
    }
    hooks.registerCoreProjections({ [symbol]: addon ? addon[symbol] : host });
    hooks.registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hooks.hasCoreProjection(symbol), true);
    for (const { name, input, expected } of rows) {
      assert.deepEqual(await core.projection(kind, input), expected, name);
      assert.deepEqual(project(JSON.stringify(input), JSON.parse, () => assert.fail(name)), expected, name);
    }
    for (const bad of [null, [], {}, rows[0], { ...rows[0].input, expected: null }]) {
      await assert.rejects(core.projection(kind, bad), new RegExp(`${kind}:`));
    }
    const raw = JSON.stringify(rows[0].input);
    for (const bad of ['{', raw + '{}', raw.replace('{', '{' + ' '.repeat(512 * 1024))]) {
      assert.equal(project(bad, JSON.parse, () => 'local'), 'local');
    }
    await core.end();
  });

  test(`${kind}: a throwing export or decoder cannot break a sibling, reset, or run the fallback twice`, t => {
    t.after(hooks.resetCoreProjections);
    const raw = JSON.stringify(rows[0].input);
    function local() {
      let calls = 0;
      assert.equal(project(raw, text => JSON.parse(text).known, () => { ++calls; return 'local'; }), 'local');
      assert.equal(calls, 1);
    }
    local();
    const sibling = suites.find(s => s.kind !== kind);
    const partial = { [sibling.symbol]: () => 'false' };
    Object.defineProperty(partial, symbol, { get() { throw new Error('unavailable'); } });
    hooks.registerCoreProjections(partial);
    assert.equal(hooks.hasCoreProjection(symbol), false);
    local();
    for (const bad of [() => { throw new Error('offline'); }, () => '', () => '{', () => '{}']) {
      hooks.registerCoreProjections({ [symbol]: bad });
      local();
      assert.equal(sibling.project('{}', JSON.parse, () => assert.fail('lost sibling')), false);
    }
    let calls = 0;
    assert.throws(() => project(raw, () => undefined, () => { ++calls; throw new Error('fallback failed'); }), /fallback failed/);
    assert.equal(calls, 1);
    hooks.resetCoreProjections();
    assert.equal(hooks.hasCoreProjection(symbol), false);
    assert.equal(hooks.hasCoreProjection(sibling.symbol), false);
    local();
  });
}

test('reset restores the real pure TypeScript watermark reader, including legacy refetches', () => {
  hooks.registerCoreProjections({ coreProjectHandoffTodoSync: () => 'null' });
  hooks.resetCoreProjections();
  for (const { name, input, expected } of handoffCases) {
    const result = hooks.projectHandoffTodoSyncOrFallback(JSON.stringify(input), JSON.parse, () => webHandoff(input));
    assert.deepEqual(result, expected, name);
  }
});

test('timestamp prefixes and duplicate plan fields reach both readers unchanged', async t => {
  const core = startCore();
  t.after(() => core.kill());
  t.after(hooks.resetCoreProjections);
  hooks.registerCoreProjections({ coreProjectPlanSnapshot: addon ? addon.coreProjectPlanSnapshot : hostPlanSnapshot });
  for (const { name, raw, expected } of receiptCases) {
    assert.deepEqual(await core.projectionJSON(`{"kind":"plan_snapshot","input":${raw}}`), expected, name);
    assert.deepEqual(hooks.projectPlanSnapshotOrFallback(raw, JSON.parse, () => assert.fail(name)), expected, name);
  }
  await core.end();
});

test('a confirmed Codex clear is distinct from an unanswered call and a repeated receipt', t => {
  t.after(hooks.resetCoreProjections);
  hooks.registerCoreProjections({ coreProjectPlanSnapshot: addon ? addon.coreProjectPlanSnapshot : hostPlanSnapshot });
  const call = { tool_use_id: 'a', tool: 'update_plan', input: { plan: [] }, result: 'Plan updated' };
  const raw = JSON.stringify({ calls: [{ ...call, result: null }, call, { ...call, tool_use_id: 'b' }] });
  assert.deepEqual(hooks.projectPlanSnapshotOrFallback(raw, JSON.parse, () => assert.fail('unexpected fallback')),
    { plan_snapshots: [null, { items: [], total: 0, done: 0 }, null] });
});
