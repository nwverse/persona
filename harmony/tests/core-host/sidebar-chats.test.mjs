// The host helper substitutes only for the device NAPI module, not for the ArkTS registry.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostSidebarChats } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const { schema_version, operation, cases } = read('spec/fixtures/sidebar-chats/cases.json');
const manifest = read('native/app-core/tests/sidebar_chats_manifest.json');
assert.equal(schema_version, 1);
assert.equal(operation, 'sidebar_chats');
assert.equal(cases.length, 39);
assert.equal(new Set(manifest).size, 39);
assert.deepEqual(cases.map(c => c.name), manifest, 'exact ordered sidebar chat manifest');

test('ArkTS host: 39/39 sidebar chat snapshots, including empty groups and the empty sidebar', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const { name, input, expected } of cases) {
    const actual = await host.projection('sidebar_chats', input);
    assert.deepEqual(actual, expected, name);
    const wrong = structuredClone(expected);
    if (wrong.groups.length) wrong.groups[0].chats.push('extra');
    else wrong.recent.push('extra');
    assert.notDeepEqual(actual, wrong, name);
  }
  const input = cases[0].input;
  const row = input.conversations[0];
  for (const bad of [{}, [], { ...input, assistant: [] }, { ...input, recent_limit: -1 },
    { ...input, conversations: [row, row] }, { ...input, conversations: [{ ...row, updated_at: 'bad' }] },
    { ...input, filed: { dir: 's' } }, { ...input, expected: {} }]) {
    await assert.rejects(host.projection('sidebar_chats', bad), /sidebar_chats:/);
  }
  await assert.rejects(host.projectionJSON('not JSON'), /not valid JSON/);
  await host.end();
});

test('NativeCore: optional sidebar hook replays 39/39 and fails back without fabricating empty sections', t => {
  t.after(() => {
    delete native.coreProjectSidebarChats;
    resetNativeCoreProjections();
  });
  assert.ok(!registerNativeCoreProjections().includes('coreProjectSidebarChats'));
  assert.equal(hasCoreProjection('coreProjectSidebarChats'), false);
  native.coreProjectSidebarChats = hostSidebarChats;
  assert.ok(registerNativeCoreProjections().includes('coreProjectSidebarChats'));
  registerCoreProjections({ coreProjectSort: () => '' });
  const hook = getCoreProjections().coreProjectSidebarChats;
  for (const { name, input, expected } of cases) {
    assert.deepEqual(JSON.parse(hook(JSON.stringify(input))), expected, name);
  }
  assert.equal(hook('{}'), '');
  native.coreProjectSidebarChats = () => { throw new Error('module unavailable'); };
  assert.equal(hook(JSON.stringify(cases[0].input)), '');
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectSidebarChats'), false);
});
