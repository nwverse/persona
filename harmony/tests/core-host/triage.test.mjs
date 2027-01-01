// The device NAPI module is not loaded here. Exercise the real Rust projection and the ArkTS registry.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostTriage } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const read = file => JSON.parse(readFileSync(new URL(`../../../${file}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/triage_manifest.json');
const suites = { 'triage.json': 75, 'groups.json': 14, 'related.json': 3 };
assert.deepEqual(Object.keys(manifest).sort(), Object.keys(suites).sort());
const cases = [];
for (const [file, count] of Object.entries(suites)) {
  const doc = read(`spec/fixtures/triage/${file}`);
  assert.equal(doc.version, 1);
  assert.equal(doc.cases.length, count);
  assert.deepEqual(doc.cases.map(c => c.name), manifest[file], `${file}: exact ordered manifest`);
  const operation = file.slice(0, -5);
  for (const { name, input, expected } of doc.cases) {
    assert.ok(name.trim());
    cases.push({ name, request: { operation, input }, expected });
  }
}
assert.equal(new Set(cases.map(c => c.name)).size, 92);

function compare({ name, request: { operation }, expected }, result) {
  if (operation === 'triage') {
    assert.ok(Number.isFinite(Date.parse(result.last)), `${name}: last activity`);
    const { last, ...decision } = result;
    assert.deepEqual('last' in expected ? result : decision, expected, name);
  } else {
    assert.deepEqual(result, operation === 'groups' ? { cancelled: 0, ...expected } : expected, name);
  }
}

test('ArkTS host: 75 To-do decisions, 14 ordered group lists and 3 related-key sets', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const c of cases) {
    const result = await host.projection('triage', c.request);
    compare(c, result);
    const wrong = structuredClone(result);
    if (c.request.operation === 'triage') wrong.rule = 'wrong';
    else if (c.request.operation === 'groups') wrong.cancelled++;
    else wrong.keys.push('extra');
    assert.throws(() => compare(c, wrong), assert.AssertionError);
  }
  const { operation, input } = cases[0].request;
  for (const bad of [null, {}, [], [operation, input], { operation: 'groups', input }, { operation: 'unknown', input },
    { operation, input, expected: {} }, { operation, input: { ...input, now: 'bad' } },
    { operation, input: { ...input, sessions: [input.sessions[0], input.sessions[0]] } }]) {
    await assert.rejects(host.projection('triage', bad), /triage:/);
  }
  await assert.rejects(host.projectionJSON('not JSON'), /not valid JSON/);
  await host.end();
});

test('Triage is optional, survives later registrations and distinguishes refusal from zero tasks', t => {
  t.after(() => {
    delete native.coreProjectTriage;
    resetNativeCoreProjections();
  });
  assert.ok(!registerNativeCoreProjections().includes('coreProjectTriage'));
  assert.equal(hasCoreProjection('coreProjectTriage'), false);
  native.coreProjectTriage = hostTriage;
  assert.ok(registerNativeCoreProjections().includes('coreProjectTriage'));
  registerCoreProjections({ coreProjectSort: () => '' });
  const hook = getCoreProjections().coreProjectTriage;
  for (const c of cases) compare(c, JSON.parse(hook(JSON.stringify(c.request))));
  const empty = JSON.stringify({ operation: 'groups', input: { now: '2026-11-10T12:00:00Z', sessions: [], todos: [], include_quiet: true } });
  assert.deepEqual(JSON.parse(hook(empty)), { sections: {}, open: 0, shelved: 0, finished: 0, cancelled: 0 });
  assert.equal(hook('{}'), '');
  native.coreProjectTriage = () => { throw new Error('unavailable'); };
  assert.equal(hook(empty), '');
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectTriage'), false);
});
