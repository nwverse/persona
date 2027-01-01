// Both paths call the real Rust helper. The second also exercises the production ArkTS registry,
// substituting the helper only for the device's native module.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostInbox } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/inbox_manifest.json');
const counts = {
  'item_state.json': 2, 'hub_order.json': 3, 'sections.json': 6, 'filters.json': 9,
  'agents.json': 6, 'ties.json': 2, 'status.json': 3, 'bar.json': 23,
  'bar_landing.json': 7, 'bar_search.json': 4,
};
assert.deepEqual(Object.keys(manifest.files).sort(), Object.keys(counts).sort());
const cases = [];
for (const [file, count] of Object.entries(counts)) {
  const doc = read(`spec/fixtures/inbox/${file}`);
  const { operation, cases: names } = manifest.files[file];
  assert.equal(doc.schema_version, 1, file);
  assert.equal(doc.operation, operation, file);
  assert.equal(new Set(names).size, count, file);
  assert.deepEqual(doc.cases.map(c => c.name), names, file);
  for (const { name, input, expected } of doc.cases) {
    const request = { operation, input };
    if (operation === 'inbox_list') request.section_titles = manifest.section_titles;
    cases.push({ name: `${file}/${name}`, request, expected });
  }
}
assert.equal(cases.length, 65);

test('ArkTS host: 65/65 complete Inbox snapshots and traces, with refusal and comparison controls', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const { name, request, expected } of cases) {
    const actual = await host.projection('inbox', request);
    assert.deepEqual(actual, expected, name);
    const wrong = structuredClone(expected);
    delete wrong[Object.keys(wrong)[0]];
    assert.notDeepEqual(actual, wrong, name);
  }
  const empty = { operation: 'hub_inbox_order', input: { items: [] } };
  const trace = cases.find(c => c.request.operation === 'inbox_bar_search').request;
  for (const bad of [{}, [], ['hub_inbox_order', empty.input], { ...empty, expected: {} },
    { ...empty, operation: 'inbox_row' }, { ...empty, input: { items: [{}] } },
    { operation: trace.operation, input: { ...trace.input, steps: [{ query: 'q', pick: 'done' }] } }]) {
    await assert.rejects(host.projection('inbox', bad), /inbox:/);
  }
  assert.deepEqual(await host.projection('inbox', empty), { ids: [] });
  await host.end();
});

const { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } = await import('./native-core-loader.mjs');

test('NativeCore: optional Inbox hook replays 65/65, survives merging and fails back explicitly', t => {
  t.after(() => {
    delete native.coreProjectInbox;
    resetNativeCoreProjections();
  });
  assert.ok(!registerNativeCoreProjections().includes('coreProjectInbox'));
  assert.equal(hasCoreProjection('coreProjectInbox'), false);
  native.coreProjectInbox = hostInbox;
  assert.ok(registerNativeCoreProjections().includes('coreProjectInbox'));
  registerCoreProjections({ coreProjectSort: () => '' });
  const hook = getCoreProjections().coreProjectInbox;
  for (const { name, request, expected } of cases) {
    assert.deepEqual(JSON.parse(hook(JSON.stringify(request))), expected, name);
  }
  const { request, expected } = cases.find(c => c.name === 'ties.json/equal_times_use_id_extension');
  const offsets = structuredClone(request);
  offsets.input.items[0].updated_at = '2026-01-01T05:30:10+05:30';
  offsets.input.items[2].done_at = '2025-12-31T20:00:20-04:00';
  offsets.input.interactions[0].created_at = '2026-01-01T08:00:10+08:00';
  assert.deepEqual(JSON.parse(hook(JSON.stringify(offsets))), expected);
  offsets.input.items[0].updated_at = 'invalid';
  assert.equal(hook(JSON.stringify(offsets)), '');
  assert.equal(hook('not JSON'), '');
  native.coreProjectInbox = () => { throw new Error('module unavailable'); };
  assert.equal(hook(JSON.stringify(request)), '');
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectInbox'), false);
});
