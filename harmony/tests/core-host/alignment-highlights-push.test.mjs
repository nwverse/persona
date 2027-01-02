import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { test } from 'node:test';
import { hostSpeakersAlign, hostAgentHighlights, hostTodoPush } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  hasCoreProjection, getCoreProjections } from './native-core-loader.mjs';

// tests/snapshot_napi.sh supplies an isolated host build. CI still exercises the
// same hook registry with the portable helper when no addon is present.
const addon = process.env.PERSONA_SNAPSHOT_NAPI ? createRequire(import.meta.url)(process.env.PERSONA_SNAPSHOT_NAPI) : null;
const hooks = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const read = file => JSON.parse(readFileSync(new URL(`../../../${file}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/alignment_highlights_push_manifest.json');
const suites = [
  { kind: 'speakers_align', count: 23, file: 'speakers-align/cases.json', symbol: 'coreProjectSpeakersAlign',
    bridge: hostSpeakersAlign, invoke: hooks.projectSpeakersAlignOrFallback },
  { kind: 'agent_highlights', count: 4, file: 'agent-highlights/ranking.json', symbol: 'coreProjectAgentHighlights',
    bridge: hostAgentHighlights, invoke: hooks.projectAgentHighlightsOrFallback },
  { kind: 'todo_push', count: 8, file: 'todo-push/todo_decide_push.json', symbol: 'coreProjectTodoPush',
    bridge: hostTodoPush, invoke: hooks.projectTodoPushOrFallback },
];
assert.deepEqual(Object.keys(manifest).sort(), suites.map(s => s.kind).sort());

function compare(actual, expected, name) {
  if (typeof expected === 'number') {
    assert.ok(Number.isFinite(actual) && Math.abs(actual - expected) <= 1e-9, name);
  } else if (expected && typeof expected === 'object') {
    assert.equal(Array.isArray(actual), Array.isArray(expected), name);
    assert.deepEqual(Object.keys(actual).sort(), Object.keys(expected).sort(), name);
    for (const key of Object.keys(expected)) compare(actual[key], expected[key], `${name}.${key}`);
  } else {
    assert.equal(actual, expected, name);
  }
}

function reset() {
  for (const { symbol } of suites) delete native[symbol];
  resetNativeCoreProjections();
}

for (const { kind, count, file, symbol, bridge, invoke } of suites) {
  test(`${kind}: ${count} complete snapshots through host_replay and the registered ${addon ? 'Node-API' : 'helper'} hook`, async t => {
    const host = startCore();
    t.after(() => host.kill());
    t.after(reset);
    if (addon) {
      assert.equal(typeof addon[symbol], 'function', symbol);
      for (const bad of [null, 0, '{', '[]', '{}']) assert.throws(() => addon[symbol](bad));
    }
    native[symbol] = addon ? addon[symbol] : bridge;
    assert.deepEqual(registerNativeCoreProjections(), [symbol]);
    registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hasCoreProjection(symbol), true);
    const doc = read(`spec/fixtures/${file}`);
    assert.equal(doc.version, 1);
    const names = doc.cases.map(c => c.name);
    assert.equal(names.length, count);
    assert.equal(new Set(names).size, count);
    assert.deepEqual(names, manifest[kind]);
    const request = row => kind === 'speakers_align' ? { operation: row.kind, input: row.input } : row.input;
    for (const row of doc.cases) {
      const input = request(row);
      compare(await host.projection(kind, input), row.expected, row.name);
      compare(invoke(JSON.stringify(input), JSON.parse, () => assert.fail(row.name)), row.expected, row.name);
    }
    const first = doc.cases[0];
    for (const bad of [null, [], {}, first, { ...request(first), expected: {} }, { operation: 'future', input: {} }]) {
      await assert.rejects(host.projection(kind, bad), new RegExp(`${kind}:`));
    }
    const raw = JSON.stringify(request(first));
    const padded = raw.replace('{', '{' + ' '.repeat(512 * 1024 - Buffer.byteLength(raw)));
    const call = getCoreProjections()[symbol];
    for (const bad of ['{', '[]{}', 'null', '{}', padded.replace('{', '{ ')]) assert.equal(call(bad), '');
    compare(JSON.parse(call(padded)), first.expected, first.name);
    await host.end();
  });

  test(`${kind}: optional exports fail independently and fall back exactly once`, t => {
    t.after(reset);
    const fallback = () => {
      let calls = 0;
      const result = invoke('{}', text => JSON.parse(text)?.valid, () => { ++calls; return 'fallback'; });
      assert.equal(calls, 1);
      assert.equal(result, 'fallback');
    };
    fallback();
    Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('unavailable'); } });
    const sibling = suites.find(s => s.kind !== kind);
    native[sibling.symbol] = sibling.bridge;
    assert.deepEqual(registerNativeCoreProjections(), [sibling.symbol]);
    assert.equal(hasCoreProjection(symbol), false);
    fallback();
    resetNativeCoreProjections();
    registerCoreProjections(native);
    assert.equal(hasCoreProjection(symbol), false);
    assert.equal(getCoreProjections()[sibling.symbol], sibling.bridge);
    fallback();
    reset();
    for (const failure of [() => { throw new Error('native'); }, () => '', () => '{', () => '{}']) {
      native[symbol] = failure;
      assert.deepEqual(registerNativeCoreProjections(), [symbol]);
      fallback();
    }
    reset();
    assert.equal(hasCoreProjection(symbol), false);
  });
}
