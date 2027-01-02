import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import { test } from 'node:test';
import { lookupCases, backgroundCases, presetCases } from '../../../native/app-core/tests/lookup_background_presets_cases.mjs';
import * as hooks from '../../entry/src/main/ets/core/CoreProjections.ts';
import { classifyMainChatDetachEvidence } from '../../entry/src/main/ets/core/MainChatBackgroundDetach.ts';
import { hostPeopleLookupBounds, hostMainChatBackground, hostOnboardPresets } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';

const addon = process.env.PERSONA_SNAPSHOT_NAPI ? createRequire(import.meta.url)(process.env.PERSONA_SNAPSHOT_NAPI) : null;
const suites = [
  { kind: 'people_lookup_bounds', rows: lookupCases, host: hostPeopleLookupBounds,
    symbol: 'coreProjectPeopleLookupBounds', project: hooks.projectPeopleLookupBoundsOrFallback },
  { kind: 'main_chat_background', rows: backgroundCases, host: hostMainChatBackground,
    symbol: 'coreProjectMainChatBackground', project: hooks.projectMainChatBackgroundOrFallback },
  { kind: 'onboard_presets', rows: presetCases, host: hostOnboardPresets,
    symbol: 'coreProjectOnboardPresets', project: hooks.projectOnboardPresetsOrFallback },
];

for (const { kind, rows, host, symbol, project } of suites) {
  test(`${kind}: ${rows.length} complete results through host replay and ${addon ? 'Node-API' : 'helper'} hook`, async t => {
    const core = startCore();
    t.after(() => core.kill());
    t.after(hooks.resetCoreProjections);
    if (addon) {
      assert.equal(typeof addon[symbol], 'function', symbol);
      for (const bad of [null, 0, '{', '[]', '{}']) assert.throws(() => addon[symbol](bad));
    }
    hooks.registerCoreProjections({ [symbol]: addon ? addon[symbol] : host });
    hooks.registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hooks.hasCoreProjection(symbol), true);
    for (const { name, input, expected } of rows) {
      assert.deepEqual(await core.projection(kind, input), expected, name);
      // An invalid href returns JSON null; an inline reply is a JSON empty string. Neither means failure.
      assert.deepEqual(project(JSON.stringify(input), JSON.parse, () => assert.fail(name)), expected, name);
    }
    const raw = JSON.stringify(rows[0].input);
    for (const bad of [null, [], {}, rows[0], { ...rows[0].input, expected: null }]) {
      await assert.rejects(core.projection(kind, bad), new RegExp(`${kind}:`));
    }
    for (const bad of ['{', raw + '{}', raw.replace('{', '{' + ' '.repeat(512 * 1024))]) {
      assert.equal(project(bad, JSON.parse, () => 'local'), 'local');
    }
    await core.end();
  });

  test(`${kind}: throwing exports, decoder failures and reset leave a single fallback`, t => {
    t.after(hooks.resetCoreProjections);
    const raw = JSON.stringify(rows[0].input);
    function checkFallback() {
      let calls = 0;
      const result = project(raw, text => JSON.parse(text)?.supported, () => { ++calls; return 'local'; });
      assert.equal(result, 'local');
      assert.equal(calls, 1);
    }
    checkFallback();
    const other = suites.find(s => s.kind !== kind);
    const partial = { [other.symbol]: () => 'false' };
    Object.defineProperty(partial, symbol, { get() { throw new Error('missing export'); } });
    hooks.registerCoreProjections(partial);
    assert.equal(hooks.hasCoreProjection(symbol), false);
    checkFallback();
    for (const failed of [() => { throw new Error('offline'); }, () => '', () => '{', () => '{}']) {
      hooks.registerCoreProjections({ [symbol]: failed });
      checkFallback();
      assert.equal(other.project('{}', JSON.parse, () => assert.fail('lost sibling')), false);
    }
    let calls = 0;
    assert.throws(() => project(raw, () => undefined, () => { ++calls; throw new Error('local failure'); }), /local failure/);
    assert.equal(calls, 1);
    hooks.resetCoreProjections();
    assert.equal(hooks.hasCoreProjection(symbol), false);
    assert.equal(hooks.hasCoreProjection(other.symbol), false);
    checkFallback();
  });
}

test('reset restores the pure TypeScript main-chat reader for every shared round', () => {
  hooks.registerCoreProjections({ coreProjectMainChatBackground: () => '"bad"' });
  hooks.resetCoreProjections();
  for (const { name, input, expected } of backgroundCases) {
    assert.equal(hooks.projectMainChatBackgroundOrFallback(JSON.stringify(input), JSON.parse,
      () => classifyMainChatDetachEvidence(input)), expected, name);
  }
});
