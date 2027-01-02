import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { hostTodoWrites, hostComments, hostMapTiles } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const hooks = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const path = file => fileURLToPath(new URL(`../../../native/app-core/tests/todo_comments_map_${file}`, import.meta.url));
const manifest = JSON.parse(readFileSync(path('manifest.json'), 'utf8'));
const { cases } = JSON.parse(execFileSync('python3', ['-I', path('cases.py')], { encoding: 'utf8' }));
const domains = [
  { kind: 'todo_writes', symbol: 'coreProjectTodoWrites', binding: hostTodoWrites,
    project: hooks.projectTodoWritesOrFallback, counts: { outcome: 24, settle: 3 } },
  { kind: 'comments', symbol: 'coreProjectComments', binding: hostComments,
    project: hooks.projectCommentsOrFallback, counts: { write: 8, read: 6 } },
  { kind: 'map_tiles', symbol: 'coreProjectMapTiles', binding: hostMapTiles,
    project: hooks.projectMapTilesOrFallback, counts: { descriptor: 9, gcj02: 11 } },
];
const ops = domains.flatMap(d => Object.keys(d.counts)).sort();
assert.deepEqual(Object.keys(manifest).sort(), ops);
assert.deepEqual(Object.keys(cases).sort(), ops);

function reset() {
  for (const { symbol } of domains) delete native[symbol];
  resetNativeCoreProjections();
}

function compare(actual, { input, expected, name }) {
  if (input.operation !== 'gcj02') return assert.deepEqual(actual, expected, name);
  assert.deepEqual(Object.keys(actual).sort(), ['lat', 'lon']);
  for (const axis of ['lat', 'lon']) {
    assert.ok(Number.isFinite(actual[axis]) && Math.abs(actual[axis] - expected[axis]) < 1e-8, name);
  }
}

for (const { kind, symbol, binding, project, counts } of domains) {
  test(`${kind}: full host replay and registered ArkTS reader agree`, async t => {
    const host = startCore();
    t.after(() => host.kill());
    t.after(reset);
    native[symbol] = binding;
    assert.deepEqual(registerNativeCoreProjections(), [symbol]);
    registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hasCoreProjection(symbol), true);
    for (const [op, count] of Object.entries(counts)) {
      const rows = cases[op];
      assert.equal(rows.length, count);
      assert.equal(new Set(manifest[op]).size, count);
      assert.deepEqual(rows.map(r => r.name), manifest[op]);
      assert.notDeepEqual(rows.map(r => r.name).reverse(), manifest[op]);
      for (const row of rows) {
        assert.equal(row.input.operation, op);
        compare(await host.projection(kind, row.input), row);
        compare(project(JSON.stringify(row.input), JSON.parse, () => assert.fail(`fallback: ${row.name}`)), row);
      }
    }
    const op = Object.keys(counts)[0];
    for (const bad of [null, [], {}, { operation: 'future', input: {} }, { operation: op, input: [] }]) {
      await assert.rejects(host.projection(kind, bad), new RegExp(`${kind}:`));
    }
    const valid = JSON.stringify(cases[op][0].input);
    const over = valid.replace('{', '{' + ' '.repeat(512 * 1024));
    for (const bad of ['{', '[]{}', valid.replace('{', '{"operation":"duplicate",'), over]) {
      assert.equal(getCoreProjections()[symbol](bad), '');
    }
    await host.end();
  });

  test(`${kind}: an absent, failed or rejected hook falls back exactly once`, t => {
    t.after(reset);
    function fallback(input) {
      let calls = 0;
      const result = project(JSON.stringify(input), raw => {
        const decoded = JSON.parse(raw);
        return decoded?.supported ? decoded : undefined;
      }, () => { ++calls; return input.operation; });
      assert.equal(calls, 1);
      assert.equal(result, input.operation);
    }
    for (const op of Object.keys(counts)) for (const row of cases[op]) fallback(row.input);
    Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('missing symbol'); } });
    const sibling = domains.find(d => d.symbol !== symbol);
    native[sibling.symbol] = sibling.binding;
    assert.deepEqual(registerNativeCoreProjections(), [sibling.symbol]);
    assert.equal(hasCoreProjection(symbol), false);
    reset();
    for (const bad of [() => { throw new Error('call failed'); }, () => '', () => '{', () => '{}']) {
      native[symbol] = bad;
      assert.deepEqual(registerNativeCoreProjections(), [symbol]);
      for (const op of Object.keys(counts)) fallback(cases[op][0].input);
    }
    let calls = 0;
    assert.throws(() => project('{}', () => undefined, () => { ++calls; throw new Error('reader failed'); }), /reader failed/);
    assert.equal(calls, 1);
    reset();
    assert.equal(hasCoreProjection(symbol), false);
  });
}
