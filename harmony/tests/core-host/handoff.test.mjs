import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { test } from 'node:test';
import { hostPreviewHandoff, hostPlanContinuation, hostPersonaCards } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import * as hooks from '../../entry/src/main/ets/core/CoreProjections.ts';

// The opt-in Linux pass loads the actual generated callbacks, not a second implementation.
const addon = process.env.PERSONA_SNAPSHOT_NAPI ? createRequire(import.meta.url)(process.env.PERSONA_SNAPSHOT_NAPI) : null;
const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/handoff_manifest.json');
const suites = [
  { kind: 'preview_handoff', count: 36, symbol: 'coreProjectPreviewHandoff', host: hostPreviewHandoff,
    project: hooks.projectPreviewHandoffOrFallback },
  { kind: 'plan_continuation', count: 37, symbol: 'coreProjectPlanContinuation', host: hostPlanContinuation,
    project: hooks.projectPlanContinuationOrFallback },
  { kind: 'persona_cards', count: 4, symbol: 'coreProjectPersonaCards', host: hostPersonaCards,
    project: hooks.projectPersonaCardsOrFallback },
];
assert.deepEqual(Object.keys(manifest).sort(), suites.map(s => s.kind).sort());

for (const { kind, count, symbol, host, project } of suites) {
  const doc = read(`spec/fixtures/${kind.replaceAll('_', '-')}/cases.json`);
  const input = row => kind === 'plan_continuation'
    ? { conversation: doc.conversation, plans: row.plans, todos: row.todos } : row.input;
  const first = doc.cases[0];
  const raw = JSON.stringify(input(first));
  test(`${kind}: ${count} full host results and registered ${addon ? 'Node-API' : 'helper'} hook`, async t => {
    const core = startCore();
    t.after(() => core.kill());
    t.after(hooks.resetCoreProjections);
    if (kind !== 'plan_continuation') assert.equal(doc.version, 1);
    const names = doc.cases.map(row => row.name);
    assert.equal(names.length, count);
    assert.equal(new Set(names).size, count);
    assert.deepEqual(names, manifest[kind]);
    const call = addon ? addon[symbol] : host;
    assert.equal(typeof call, 'function');
    hooks.registerCoreProjections({ [symbol]: call });
    hooks.registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hooks.getCoreProjections()[symbol], call);
    for (const row of doc.cases) {
      assert.deepEqual(await core.projection(kind, input(row)), row.expected, row.name);
      assert.deepEqual(project(JSON.stringify(input(row)), JSON.parse, () => assert.fail(row.name)), row.expected, row.name);
    }
    for (const bad of [null, [], {}, first, { ...input(first), expected: {} }]) {
      await assert.rejects(core.projection(kind, bad), new RegExp(`${kind}:`));
    }
    const padded = raw.replace('{', '{' + ' '.repeat(512 * 1024 - Buffer.byteLength(raw)));
    for (const bad of ['{', '[]', '{}', 'null', raw + '{}', padded.replace('{', '{ ')]) {
      assert.throws(() => call(bad));
      assert.equal(project(bad, JSON.parse, () => 'local'), 'local');
    }
    assert.deepEqual(JSON.parse(call(padded)), first.expected);
    await core.end();
  });

  test(`${kind}: optional hooks isolate failures, preserve siblings and reset`, t => {
    t.after(hooks.resetCoreProjections);
    function fallback() {
      let calls = 0;
      assert.equal(project(raw, text => JSON.parse(text)?.valid, () => { ++calls; return 'local'; }), 'local');
      assert.equal(calls, 1);
    }
    fallback();
    const sibling = suites.find(s => s.kind !== kind);
    const partial = { [sibling.symbol]: () => 'false' };
    Object.defineProperty(partial, symbol, { get() { throw new Error('unavailable'); } });
    hooks.registerCoreProjections(partial);
    assert.equal(hooks.hasCoreProjection(symbol), false);
    fallback();
    for (const failure of [() => { throw new Error('refused'); }, () => '', () => '{', () => '{}']) {
      hooks.registerCoreProjections({ [symbol]: failure });
      fallback();
      assert.equal(sibling.project('{}', JSON.parse, () => assert.fail('lost sibling')), false);
    }
    hooks.resetCoreProjections();
    assert.equal(hooks.hasCoreProjection(symbol), false);
    assert.equal(hooks.hasCoreProjection(sibling.symbol), false);
    fallback();
  });
}
