// Real Rust host helper and production ArkTS registry. Only the device NAPI module is replaced.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostAgentBots, hostAttention } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, getCoreProjections, hasCoreProjection, registerCoreProjections,
  registerNativeCoreProjections, resetNativeCoreProjections } from './native-core-loader.mjs';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/agent_summaries_manifest.json');
assert.deepEqual(Object.keys(manifest).sort(), ['attention', 'chats', 'order', 'row']);
function suite(key, rows, count) {
  assert.equal(rows.length, count);
  assert.equal(new Set(manifest[key]).size, count);
  assert.deepEqual(rows.map(c => c.name), manifest[key]);
  return rows;
}
const bots = [
  ...suite('row', read('spec/fixtures/agent-bots/rows.json'), 8).map(({ name, computer, roster, row }) =>
    ({ name, input: { operation: 'row', computer, roster }, expected: row })),
  ...suite('order', read('spec/fixtures/agent-bots/order.json'), 2).map(({ name, rows, pins, order, needsYou }) =>
    ({ name, input: { operation: 'order', rows, pins }, expected: { order, needsYou } })),
  ...suite('chats', read('spec/fixtures/agent-bots/chats.json'), 3).map(({ name, node, mayCreate, response }) =>
    ({ name, input: { operation: 'chats', machineId: 'studio', node, mayCreate }, expected: response })),
];
const doc = read('spec/fixtures/attention/cases.json');
assert.equal(doc.version, 1);
const attention = suite('attention', doc.cases, 6);
const hooks = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const domains = [
  ['agent_bots', bots, 'coreProjectAgentBots', hostAgentBots, hooks.projectAgentBotsOrFallback],
  ['attention', attention, 'coreProjectAttention', hostAttention, hooks.projectAttentionOrFallback],
];

test('ArkTS host: all 13 bot projections and 6 attention summaries, including refusal boundaries', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const [kind, cases] of domains) {
    for (const { name, input, expected } of cases) {
      const actual = await host.projection(kind, input);
      assert.deepEqual(actual, expected, name);
      const wrong = { ...expected };
      delete wrong[Object.keys(expected)[0]];
      assert.notDeepEqual(actual, wrong, name);
    }
    for (const bad of [[], {}, cases[0], { ...cases[0].input, expected: {} }]) {
      await assert.rejects(host.projection(kind, bad), new RegExp(`${kind}:`));
    }
  }
  const grant = '{"operation":"chats","machineId":"m","mayCreate":false,"mayCreate":true,"node":{"bot_id":"b","chats":[]}}';
  await assert.rejects(host.projectionJSON(`{"kind":"agent_bots","input":${grant}}`), /agent_bots:/);
  await assert.rejects(host.projection('attention', { ...attention[0].input, cap: -1 }), /attention:/);
  await host.end();
});

for (const [kind, cases, symbol, real, replay] of domains) {
  test(`NativeCore: ${symbol} replays all ${cases.length} cases and falls back exactly once`, t => {
    const other = domains.find(row => row[0] !== kind)[2];
    t.after(() => {
      delete native[symbol];
      delete native[other];
      resetNativeCoreProjections();
    });
    const input = JSON.stringify(cases[0].input);
    let calls = 0;
    const fallback = () => { calls++; return 'pure TS'; };
    const project = (input, fallback) => replay(input, JSON.parse, fallback);
    assert.ok(!registerNativeCoreProjections().includes(symbol));
    assert.equal(project(input, fallback), 'pure TS');
    Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('older module'); } });
    native[other] = () => 'available';
    assert.ok(registerNativeCoreProjections().includes(other));
    assert.equal(getCoreProjections()[other](''), 'available');
    assert.equal(project(input, fallback), 'pure TS');
    delete native[symbol];
    native[symbol] = real;
    assert.ok(registerNativeCoreProjections().includes(symbol));
    registerCoreProjections({ coreProjectSort: () => 'unrelated' });
    for (const c of cases) {
      const actual = project(JSON.stringify(c.input), () => assert.fail(`unexpected fallback: ${c.name}`));
      assert.deepEqual(actual, c.expected, c.name);
    }
    assert.equal(getCoreProjections()[symbol]('{}'), '');
    assert.equal(project('{}', fallback), 'pure TS');
    native[symbol] = () => { throw new Error('native call failed'); };
    assert.equal(project(input, fallback), 'pure TS');
    native[symbol] = () => 'not JSON';
    assert.equal(project(input, fallback), 'pure TS');
    native[symbol] = () => '{}';
    assert.equal(replay(input, () => undefined, fallback), 'pure TS');
    registerCoreProjections({ [symbol]: () => { throw new Error('hook failed'); } });
    assert.equal(project(input, fallback), 'pure TS');
    let attempts = 0;
    assert.throws(() => project(input, () => { attempts++; throw new Error('TS error'); }), /TS error/);
    assert.equal(attempts, 1);
    assert.equal(getCoreProjections().coreProjectSort(''), 'unrelated');
    resetNativeCoreProjections();
    assert.equal(hasCoreProjection(symbol), false);
    assert.equal(project(input, fallback), 'pure TS');
    assert.equal(calls, 8);
  });
}
