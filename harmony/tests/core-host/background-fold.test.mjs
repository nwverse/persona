// Only the NAPI binary is replaced: the host helper and the ArkTS registry execute their real dispatch paths.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostBackgroundFold } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const { version, cases } = read('spec/fixtures/background-fold/cases.json');
const { names, additional_settled_locks: extra } = read('native/app-core/tests/background_fold_manifest.json');
assert.equal(version, 1);
assert.equal(cases.length, 20);
assert.equal(new Set(names).size, 20);
assert.deepEqual(cases.map(c => c.name), names, 'exact ordered background round manifest');
assert.deepEqual(cases.filter(c => !c.folds && !c.lock).map(c => c.name), Object.keys(extra));
const rounds = cases.map(({ name, items, folds, lock = extra[name], marked }) => ({
  name, input: { items }, expected: { folds, ...(lock && { lock }), ...(marked && { marked }) },
}));

const ambiguous = JSON.stringify({ items: [rounds[0].input.items[0], {
  role: 'assistant', kind: 'tool_use', seq: 2, id: 'use', tool_name: 'persona_tool_call', tool_use_id: 'call',
  tool_input: 'envelope',
}, { role: 'user', kind: 'tool_result', seq: 3, id: 'result', tool_use_id: 'call', text: '{}' }] })
  .replace('"envelope"', '{"name":"ask_user","name":"read_file"}');

test('ArkTS host: 20/20 background rounds, settled locks and marked items', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const { name, input, expected } of rounds) {
    const actual = await host.projection('background_fold', input);
    assert.deepEqual(actual, expected, name);
    assert.notDeepEqual(actual, { ...expected, folds: !expected.folds }, name);
  }
  for (const bad of [[], {}, { items: [] }, { items: [[]] }, cases[0]]) {
    await assert.rejects(host.projection('background_fold', bad), /background_fold:/);
  }
  await assert.rejects(host.projectionJSON(`{"kind":"background_fold","input":${ambiguous}}`), /background_fold:/);
  await host.end();
});

test('NativeCore: optional background hook replays 20/20 and leaves the TS reader available on failure', async t => {
  t.after(() => {
    delete native.coreProjectBackgroundFold;
    delete native.coreProjectInbox;
    resetNativeCoreProjections();
  });
  const { projectBackgroundFoldOr } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
  const { buildUnifiedBackgroundGroup } = await import('../../entry/src/main/ets/core/UnifiedBackgroundFold.ts');
  const { input } = rounds[0];
  const fallback = () => JSON.stringify({ folds: buildUnifiedBackgroundGroup(input.items).collapsed });
  const project = () => JSON.parse(projectBackgroundFoldOr(JSON.stringify(input), fallback));
  assert.ok(!registerNativeCoreProjections().includes('coreProjectBackgroundFold'));
  assert.deepEqual(project(), { folds: false });
  Object.defineProperty(native, 'coreProjectBackgroundFold', {
    configurable: true, get() { throw new Error('older module'); },
  });
  native.coreProjectInbox = () => 'available';
  assert.ok(registerNativeCoreProjections().includes('coreProjectInbox'));
  assert.equal(getCoreProjections().coreProjectInbox(''), 'available');
  assert.deepEqual(project(), { folds: false });
  delete native.coreProjectBackgroundFold;
  native.coreProjectBackgroundFold = hostBackgroundFold;
  assert.ok(registerNativeCoreProjections().includes('coreProjectBackgroundFold'));
  registerCoreProjections({ coreProjectSort: () => 'unchanged' });
  const hook = getCoreProjections().coreProjectBackgroundFold;
  for (const { name, input, expected } of rounds) {
    const raw = projectBackgroundFoldOr(JSON.stringify(input), () => assert.fail(`unexpected TS fallback: ${name}`));
    assert.deepEqual(JSON.parse(raw), expected, name);
  }
  assert.equal(hook('{}'), '');
  assert.equal(hook(ambiguous), '', 'a duplicate dispatcher key must reach the decoder');
  native.coreProjectBackgroundFold = () => { throw new Error('module unavailable'); };
  assert.equal(hook(JSON.stringify(input)), '');
  assert.deepEqual(project(), { folds: false });
  registerCoreProjections({ coreProjectBackgroundFold: () => { throw new Error('replay unavailable'); } });
  assert.deepEqual(project(), { folds: false });
  assert.equal(getCoreProjections().coreProjectSort(''), 'unchanged');
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectBackgroundFold'), false);
  assert.deepEqual(project(), { folds: false });
});
