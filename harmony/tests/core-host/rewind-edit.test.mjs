import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostRewindEdit } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectRewindEditOrFallback } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { harmonyRewindEdit } = await import('../support/rewind-edit.mjs');
const read = file => JSON.parse(readFileSync(new URL(`../../../${file}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/rewind_edit_manifest.json');
const counts = { eligibility: 36, rewind_points: 26, branch_view: 8 };
const symbol = 'coreProjectRewindEdit';
const kind = 'rewind_edit';

function* corpus() {
  assert.deepEqual(Object.keys(manifest).sort(), Object.keys(counts).sort());
  for (const [operation, count] of Object.entries(counts)) {
    const { version, cases } = read(`spec/fixtures/rewind-edit/${operation}.json`);
    const names = cases.map(c => c.name);
    assert.equal(version, 1);
    assert.equal(names.length, count);
    assert.equal(new Set(names).size, count);
    assert.deepEqual(names, manifest[operation]);
    assert.notDeepEqual(names.toReversed(), manifest[operation]);
    for (const { name, input, expected } of cases) yield { name, request: { operation, input }, expected };
  }
}

const invalid = [null, [], {}, { operation: 'branch_view', input: {} }, { operation: 'unknown', input: {} }];
test('rewind_edit: all 36 edits, 26 points and 8 views match both fixtures and the real HarmonyOS readers', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const { name, request, expected } of corpus()) {
    const actual = await host.projection(kind, request);
    assert.deepEqual(actual, expected, name);
    assert.deepEqual(actual, harmonyRewindEdit(request), name);
  }
  for (const bad of invalid) await assert.rejects(host.projection(kind, bad), /rewind_edit:/);
  const { request } = corpus().next().value;
  const duplicate = JSON.stringify({ kind, input: request }).replace('"full"', '"read_only","viewer_role":"full"');
  await assert.rejects(host.projectionJSON(duplicate), /rewind_edit:/);
  await host.end();
});

test('guest replies outside the shared cases: HarmonyOS checks ownership before guest access', () => {
  const { request } = corpus().next().value;
  request.input.session.guest = true;
  request.input.item.role = 'assistant';
  const ts = harmonyRewindEdit(request);
  const core = JSON.parse(hostRewindEdit(JSON.stringify(request)));
  assert.deepEqual([ts.block_reason, ts.action_label], ['non_user_item', 'none']);
  assert.deepEqual([core.block_reason, core.action_label], ['guest', 'edit_as_new']);
  for (const result of [ts, core]) assert.equal(result.can_rewind, false);
});

test('the optional rewind hook survives partial registration; failures fall back to pure TS exactly once', t => {
  function reset() {
    delete native[symbol];
    delete native.coreProjectSort;
    resetNativeCoreProjections();
  }
  t.after(reset);
  function compare(rows, expectedFallbacks) {
    for (const { name, request, expected } of rows) {
      let calls = 0;
      const decode = json => {
        const value = JSON.parse(json);
        // Let the caller reject a well-formed but unsupported result, too.
        return typeof (value?.can_rewind ?? value?.viewing_history) === 'boolean' ? value : undefined;
      };
      const result = projectRewindEditOrFallback(JSON.stringify(request), decode, () => {
        calls++;
        return harmonyRewindEdit(request);
      });
      assert.equal(calls, expectedFallbacks, name);
      assert.deepEqual(result, expected, name);
    }
  }
  registerNativeCoreProjections();
  assert.equal(hasCoreProjection(symbol), false);
  compare(corpus(), 1);
  Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('old binding'); } });
  native.coreProjectSort = () => '[]';
  assert.deepEqual(registerNativeCoreProjections(), ['coreProjectSort']);
  reset();
  native[symbol] = hostRewindEdit;
  assert.deepEqual(registerNativeCoreProjections(), [symbol]);
  registerCoreProjections({ coreProjectSort: () => '[]' });
  assert.equal(hasCoreProjection(symbol), true);
  compare(corpus(), 0);
  for (const bad of ['{', ...invalid.map(v => JSON.stringify(v))]) assert.equal(getCoreProjections()[symbol](bad), '');
  const samples = [...corpus()].filter((_, i) => [0, 36, 62].includes(i));
  for (const fail of [() => { throw new Error('failed call'); }, () => '', () => '{', () => '{}']) {
    native[symbol] = fail;
    compare(samples, 1);
  }
  let calls = 0;
  assert.throws(() => projectRewindEditOrFallback('{}', () => undefined, () => {
    calls++;
    throw new Error('reader failed');
  }), /reader failed/);
  assert.equal(calls, 1);
  reset();
  assert.equal(hasCoreProjection(symbol), false);
  compare(samples, 1);
});
