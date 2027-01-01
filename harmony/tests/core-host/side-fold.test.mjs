// Exercise the same Rust projection as NAPI without pretending to load a device library.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostSideFold } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectSideFoldOrFallback } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { foldedSideState, rollupFromChildren } = await import('../../entry/src/main/ets/core/SideFold.ts');
const read = file => JSON.parse(readFileSync(new URL(`../../../${file}`, import.meta.url), 'utf8'));
const { version, cases } = read('spec/fixtures/side-fold/cases.json');
const names = cases.map(c => c.name);
assert.equal(version, 1);
assert.equal(cases.length, 15);
assert.equal(new Set(names).size, 15);
assert.ok(names.every(name => name.trim()));
assert.deepEqual(names, read('native/app-core/tests/side_fold_manifest.json'));

test('ArkTS host: all 15 side folds include exact counts, ordered root states and card routes', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const { name, input, expected } of cases) {
    const got = await host.projection('side_fold', input);
    assert.deepEqual(got, expected, name);
    const wrong = structuredClone(expected);
    wrong.rows[0].state = 'wrong';
    assert.notDeepEqual(got, wrong, name);
  }
  const { sessions, interactions } = cases[0].input;
  for (const bad of [null, {}, [sessions, interactions, false], { sessions, interactions, expected: {} },
    { sessions: [sessions[0], sessions[0]], interactions }, { sessions, interactions: [[]] },
    { sessions: [{ ...sessions[0], children: [] }], interactions, paged: true }]) {
    await assert.rejects(host.projection('side_fold', bad), /side_fold:/);
  }
  await host.end();
});

test('Optional side fold retains the pure-TS reader on absence, refusal, bad JSON, exception and reset', t => {
  t.after(() => {
    delete native.coreProjectSideFold;
    resetNativeCoreProjections();
  });
  const page = cases.find(c => c.input.paged);
  const input = JSON.stringify(page.input);
  let calls = 0;
  const pureTS = () => {
    calls++;
    return page.input.sessions.map(s => {
      const c = s.children;
      const rollup = rollupFromChildren({ sides: c.sides, sidesWorking: c.sides_working ?? 0,
        sidesNeedsYou: c.sides_needs_you ?? 0, sidesUnread: c.sides_unread ?? 0 });
      return { id: `${s.machine_id}/${s.session_id}`, state: foldedSideState(s.state, s.awaits_reply, rollup) };
    });
  };
  const rows = () => projectSideFoldOrFallback(input, raw => JSON.parse(raw).rows, pureTS);
  assert.ok(!registerNativeCoreProjections().includes('coreProjectSideFold'));
  assert.deepEqual(rows(), page.expected.rows);
  native.coreProjectSideFold = hostSideFold;
  assert.ok(registerNativeCoreProjections().includes('coreProjectSideFold'));
  registerCoreProjections({ coreProjectSort: () => '' });
  const hook = getCoreProjections().coreProjectSideFold;
  for (const c of cases) {
    assert.deepEqual(JSON.parse(hook(JSON.stringify(c.input))), c.expected, c.name);
  }
  assert.deepEqual(rows(), page.expected.rows);
  const empty = JSON.stringify({ sessions: [], interactions: [] });
  assert.deepEqual(projectSideFoldOrFallback(empty, JSON.parse, pureTS), { fold: {}, rows: [], cards: [] });
  assert.equal(calls, 1);
  assert.equal(hook('{}'), '');
  native.coreProjectSideFold = () => { throw new Error('unavailable'); };
  assert.equal(hook(empty), '');
  assert.deepEqual(rows(), page.expected.rows);
  native.coreProjectSideFold = () => 'bad JSON';
  assert.deepEqual(rows(), page.expected.rows);
  native.coreProjectSideFold = () => '{}';
  assert.deepEqual(rows(), page.expected.rows);
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectSideFold'), false);
  assert.deepEqual(rows(), page.expected.rows);
  assert.equal(calls, 5);
});
