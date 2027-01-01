// Use the production registry with the host helper in place of NAPI. No page changes readers.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostCountsViews, hostTokenCount } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';
import { projectCountsViewsOrFallback, projectTokenCountOrFallback } from '../../entry/src/main/ets/core/CoreProjections.ts';
import { reduceCountsViews } from '../../entry/src/main/ets/core/CountsView.ts';
import { TokenFormat } from '../../entry/src/main/ets/core/TokenFormat.ts';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/counts_manifest.json');
function cases(kind, file, count) {
  const doc = read(file);
  assert.equal(doc.version, 1);
  assert.equal(doc.cases.length, count);
  const names = doc.cases.map(c => c.name);
  assert.deepEqual(names, manifest[kind]);
  assert.equal(new Set(names).size, count);
  return doc.cases;
}

function pureViews({ given, when }) {
  const before = {};
  for (const { hub, manager, view } of given.kept) (before[hub] ??= {})[manager] = view;
  const after = reduceCountsViews(before, when);
  const kept = [];
  const totals = {};
  for (const hub of Object.keys(after).sort()) {
    for (const manager of Object.keys(after[hub]).sort()) {
      const view = after[hub][manager];
      kept.push({ hub, manager, view });
      for (const [id, { n }] of Object.entries(view.counts)) totals[id] = (totals[id] ?? 0) + n;
    }
  }
  return { kept, totals };
}

const suites = [
  { kind: 'counts_views', key: 'coreProjectCountsViews', binding: hostCountsViews,
    project: projectCountsViewsOrFallback, pure: pureViews,
    rows: cases('counts_views', 'spec/fixtures/counts/views.json', 14).map(({ name, given, when, then }) =>
      ({ name, input: { given, when }, expected: then })),
    bad: [{ given: { kept: [] }, when: { event: 'missing', hub: 'h' } }, { given: { kept: [] }, when: { event: 'arrived', hub: 'h' } }],
    duplicate: '{"given":{"kept":[]},"when":{"event":"signedOut","event":"restarted","hub":"h"}}' },
  { kind: 'token_count', key: 'coreProjectTokenCount', binding: hostTokenCount,
    project: projectTokenCountOrFallback, pure: ({ tokens }) => ({ text: TokenFormat.count(tokens) }),
    rows: cases('token_count', 'spec/fixtures/token-count/cases.json', 26),
    bad: [[1], { tokens: 1.5 }, { tokens: '0' }, { tokens: 1, text: 'wrong' }], duplicate: '{"tokens":0,"tokens":1}' },
];

for (const { kind, key, binding, project, pure, rows, bad, duplicate } of suites) {
  test(`${kind}: all ${rows.length} cases through Rust, a registered hook and the real pure-TS reader`, async t => {
    const host = startCore();
    t.after(() => {
      host.kill();
      delete native[key];
      resetNativeCoreProjections();
    });
    assert.ok(!registerNativeCoreProjections().includes(key));
    for (const { name, input, expected } of rows) {
      assert.deepEqual(project(JSON.stringify(input), JSON.parse, () => pure(input)), expected, name);
    }
    native[key] = binding;
    assert.ok(registerNativeCoreProjections().includes(key));
    registerCoreProjections({ coreProjectSort: () => '' });
    assert.ok(hasCoreProjection(key));
    for (const { name, input, expected } of rows) {
      assert.deepEqual(await host.projection(kind, input), expected, name);
      assert.deepEqual(project(JSON.stringify(input), JSON.parse, () => assert.fail(`fallback: ${name}`)), expected, name);
    }
    const reject = new RegExp(`${kind}:`);
    for (const input of [null, [], {}, ...bad]) {
      await assert.rejects(host.projection(kind, input), reject);
      assert.equal(getCoreProjections()[key](JSON.stringify(input)), '');
    }
    await assert.rejects(host.projectionJSON(`{"kind":"${kind}","input":${duplicate}}`), reject);
    assert.equal(getCoreProjections()[key](duplicate), '');
    const raw = JSON.stringify(rows[0].input);
    await assert.rejects(host.projectionJSON(`{"kind":"other","kind":"${kind}","input":${raw}}`), reject);
    await host.end();
  });

  test(`${kind}: absent or throwing exports are isolated; fallback runs once per failed read`, async t => {
    const other = suites.find(s => s.key !== key);
    t.after(() => {
      delete native[key];
      delete native[other.key];
      resetNativeCoreProjections();
    });
    const { input, expected } = rows[0];
    const raw = JSON.stringify(input);
    let calls = 0;
    const read = () => project(raw, json => {
      const result = JSON.parse(json);
      return kind === 'token_count' ? (typeof result.text === 'string' ? result : undefined)
        : (Array.isArray(result.kept) && result.totals ? result : undefined);
    }, () => { calls++; return pure(input); });
    Object.defineProperty(native, key, { configurable: true, get() { throw new Error('older module'); } });
    native[other.key] = other.binding;
    const bound = registerNativeCoreProjections();
    assert.ok(!bound.includes(key) && bound.includes(other.key));
    assert.deepEqual(read(), expected);
    delete native[key];
    native[key] = () => { throw new Error('unavailable'); };
    registerNativeCoreProjections();
    assert.equal(getCoreProjections()[key](raw), '');
    assert.deepEqual(read(), expected);
    // Drain each failed read before the next fake replaces its binding.
    await new Promise(resolve => setImmediate(resolve));
    for (const invalid of ['', 'bad JSON', '{}']) {
      native[key] = () => invalid;
      assert.deepEqual(read(), expected);
      await new Promise(resolve => setImmediate(resolve));
    }
    resetNativeCoreProjections();
    assert.equal(hasCoreProjection(key), false);
    assert.deepEqual(read(), expected);
    assert.equal(calls, 6);
  });
}

test('counts_views: extension counts survive an equal revision and multiple hubs', () => {
  const view = { epoch: 'e', rev: 2, as_of: 1, build: 'b', counts: { extension: { n: 3, rows: ['a', 'b'] } },
    totals: { copied: 9 }, metadata: { open: true } };
  const row = { hub: 'a', manager: 'one', view };
  const input = { given: { kept: [{ ...row, hub: 'b' }, row] },
    when: { event: 'arrived', ...row, view: { ...view, as_of: 3, counts: {} } } };
  const expected = { kept: [row, { ...row, hub: 'b' }], totals: { extension: 6 } };
  assert.deepEqual(pureViews(input), expected);
  assert.deepEqual(JSON.parse(hostCountsViews(JSON.stringify(input))), expected);
});

test('token_count: binary64 parity is explicit, and raw Int64 text does not round through JS', () => {
  for (const n of [1005, -1255, 9995, 1234567890123456, Number.MAX_SAFE_INTEGER]) {
    const input = JSON.stringify({ tokens: n, rounding: 'binary64' });
    assert.deepEqual(JSON.parse(hostTokenCount(input)), { text: TokenFormat.count(n) });
  }
  assert.equal(hostTokenCount('{"tokens":9214999999999999999}'), '{"text":"9210000T"}');
  assert.equal(hostTokenCount('{"tokens":-9223372036854775808}'), '{"text":"-9220000T"}');
});
