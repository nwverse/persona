// Real Rust helper plus the ArkTS registry. The helper stands in for the device NAPI module only.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostSessionSearch } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const { cases, ...context } = read('spec/fixtures/session-search/cases.json');
const manifest = read('native/app-core/tests/session_search_manifest.json');
assert.equal(cases.length, 32);
assert.equal(new Set(manifest).size, 32);
assert.deepEqual(cases.map(c => c.name), manifest, 'exact ordered session search manifest');
const { cases: webCases } = read('spec/fixtures/session-search/web-compat.json');
assert.deepEqual(webCases.map(c => c.name), ['legacy_offline_errors', 'herdr_display_titles']);

function input(c) {
  assert.equal(c.query, c.input.query, c.name);
  return { ...context, query: c.input.query };
}

function compare(c, hits) {
  assert.deepEqual(hits, c.expected, `${c.name}: complete ordered results`);
}

test('ArkTS host: all 32 session search queries and two Web regressions, including successful empty arrays', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const c of cases) {
    const hits = await host.projection('session_search', input(c));
    compare(c, hits);
    const wrong = structuredClone(c);
    if (wrong.expected.length) wrong.expected[0].score++;
    else wrong.expected.push({});
    assert.throws(() => compare(wrong, hits), assert.AssertionError);
  }
  for (const c of webCases) compare(c, await host.projection('session_search', c.input));
  const sample = input(cases[0]);
  const row = sample.sessions[0];
  for (const bad of [{}, [], ['query', context.now, [], context.pins, [], []], context, { ...sample, query: 1 }, { ...sample, now: 'bad' },
    { ...sample, sessions: [row, row] }, { ...sample, interactions: {} }, { ...sample, expected: [] }]) {
    await assert.rejects(host.projection('session_search', bad), /session_search:/);
  }
  await assert.rejects(host.projectionJSON('not JSON'), /not valid JSON/);
  await host.end();
});

const { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } = await import('./native-core-loader.mjs');

test('NativeCore: optional session search replays 32/32 and two Web regressions, survives hook merging and distinguishes failure from []', t => {
  t.after(() => {
    delete native.coreProjectSessionSearch;
    resetNativeCoreProjections();
  });
  assert.ok(!registerNativeCoreProjections().includes('coreProjectSessionSearch'));
  assert.equal(hasCoreProjection('coreProjectSessionSearch'), false);
  native.coreProjectSessionSearch = hostSessionSearch;
  assert.ok(registerNativeCoreProjections().includes('coreProjectSessionSearch'));
  registerCoreProjections({ coreProjectSort: () => '' });
  const hook = getCoreProjections().coreProjectSessionSearch;
  for (const c of cases) compare(c, JSON.parse(hook(JSON.stringify(input(c)))));
  for (const c of webCases) compare(c, JSON.parse(hook(JSON.stringify(c.input))));
  const boundary = { ...input(cases[0]), now: '2026-01-03T17:30:00+05:30', query: 'since:2d parser' };
  compare(cases[0], JSON.parse(hook(JSON.stringify(boundary))));
  assert.equal(hook(JSON.stringify({ ...boundary, now: '2026-01-03T12:00:00.000000001Z' })), '[]');
  assert.equal(hook('{}'), '');
  native.coreProjectSessionSearch = () => { throw new Error('module unavailable'); };
  assert.equal(hook(JSON.stringify(boundary)), '');
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectSessionSearch'), false);
});
