import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostCardActions } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/card_actions_manifest.json');
assert.equal(manifest.length, 33);
const extra = ['supervisor-is-current', 'expired-owner-does-not-fall-through', 'dismissal-is-the-same-instant',
  'review-required-without-secondary-actions'];
const invalid = [null, [], {}, { shape: 'future' }, { shape: 'decision', expired: false, facts: [] },
  { shape: 'interaction', interaction: {} }, { shape: 'reply_draft', expected: {} }];
const absent = { shape: 'interaction', interaction: { kind: 'future' } };

async function replay(project) {
  for (const [file, names] of [['cases', manifest], ['leader-and-review', extra]]) {
    const doc = read(`spec/fixtures/card-actions/${file}.json`);
    assert.equal(doc.schema_version, 1);
    assert.equal(new Set(names).size, names.length);
    assert.deepEqual(doc.cases.map(c => c.name), names);
    for (const { name, input, expected } of doc.cases) {
      const actual = await project(input);
      assert.deepEqual(actual, expected, name);
      assert.notDeepEqual(actual, { ...expected, card_class: 'wrong' }, name);
    }
  }
  assert.deepEqual(await project(absent), {});
}

test('ArkTS host: card actions 33/33 and four direction and review regressions', async t => {
  const host = startCore();
  t.after(() => host.kill());
  await replay(input => host.projection('card_actions', input));
  for (const input of invalid) await assert.rejects(host.projection('card_actions', input), /card_actions:/);
  await host.end();
});

test('NativeCore: optional card hook replays 33/33 plus four and fails distinctly from no card', async t => {
  t.after(() => {
    delete native.coreProjectCardActions;
    resetNativeCoreProjections();
  });
  assert.ok(!registerNativeCoreProjections().includes('coreProjectCardActions'));
  assert.equal(hasCoreProjection('coreProjectCardActions'), false);
  native.coreProjectCardActions = hostCardActions;
  assert.ok(registerNativeCoreProjections().includes('coreProjectCardActions'));
  registerCoreProjections({ coreProjectSort: () => '' });
  const hook = getCoreProjections().coreProjectCardActions;
  await replay(input => JSON.parse(hook(JSON.stringify(input))));
  for (const input of invalid) assert.equal(hook(JSON.stringify(input)), '');
  assert.equal(hook('not JSON'), '');
  native.coreProjectCardActions = () => { throw new Error('unavailable'); };
  assert.equal(hook(JSON.stringify(absent)), '');
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectCardActions'), false);
});
