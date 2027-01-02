import assert from 'node:assert/strict';
import { test } from 'node:test';
import { tierCases, assertTierResult } from '../../../native/app-core/tests/screen_tiers_cases.mjs';
import { hostScreenTierLadder, hostScreenTierSignals, hostScreenTierPolicy } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectScreenTierLadderOrFallback, projectScreenTierSignalsOrFallback, projectScreenTierPolicyOrFallback } =
  await import('../../entry/src/main/ets/core/CoreProjections.ts');

const suites = [
  ['ladder', 13, 'coreProjectScreenTierLadder', hostScreenTierLadder, projectScreenTierLadderOrFallback],
  ['signals', 14, 'coreProjectScreenTierSignals', hostScreenTierSignals, projectScreenTierSignalsOrFallback],
  ['policy', 29, 'coreProjectScreenTierPolicy', hostScreenTierPolicy, projectScreenTierPolicyOrFallback],
];

for (const [kind, count, symbol, host, invoke] of suites) {
  const cases = tierCases(kind, count);
  const command = `screen_tier_${kind}`;
  test(`${command}: ${count} full host results and isolated failures`, async t => {
    const core = startCore();
    t.after(() => core.kill());
    const first = cases[0].input;
    for (const bad of [null, [], {}, { ...first, expected: cases[0].expected }, { ...first, steps: [{ future: {} }] }]) {
      await assert.rejects(core.projection(command, bad), new RegExp(`${command}:`));
    }
    for (const { name, input, expected } of cases) {
      assertTierResult(await core.projection(command, input), expected, name);
    }
    await core.end();
  });

  test(`${command}: ${count} optional hook replays, fallback only once`, t => {
    function reset() {
      delete native[symbol];
      delete native.coreProjectSort;
      resetNativeCoreProjections();
    }
    t.after(reset);
    const raw = JSON.stringify(cases[0].input);
    function decode(text) {
      const value = JSON.parse(text);
      if (kind === 'policy') return value?.start && Array.isArray(value.changes) ? value : undefined;
      return Array.isArray(value) ? value : undefined;
    }
    function fallbackOnce() {
      let calls = 0;
      const value = { source: 'fallback' };
      assert.equal(invoke(raw, decode, () => { ++calls; return value; }), value);
      assert.equal(calls, 1);
    }
    fallbackOnce();
    Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('missing export'); } });
    native.coreProjectSort = () => '[]';
    assert.deepEqual(registerNativeCoreProjections(), ['coreProjectSort']);
    fallbackOnce();
    reset();
    native[symbol] = host;
    assert.deepEqual(registerNativeCoreProjections(), [symbol]);
    registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hasCoreProjection(symbol), true);
    for (const { name, input, expected } of cases) {
      const got = invoke(JSON.stringify(input), decode, () => assert.fail(`${name}: unexpected fallback`));
      assertTierResult(got, expected, name);
    }
    // The raw adapter transports a string, so even bad syntax and trailing spaces reach Rust.
    const atLimit = raw + ' '.repeat(512 * 1024 - Buffer.byteLength(raw));
    for (const bad of ['{', 'null', '[]', '{}', raw + '{}', atLimit + ' ']) {
      assert.throws(() => host(bad), new RegExp(`${command}:`));
      assert.equal(getCoreProjections()[symbol](bad), '');
    }
    assertTierResult(invoke(atLimit, decode, () => assert.fail('rejected at limit')), cases[0].expected, command);
    for (const failure of [() => { throw new Error('native'); }, () => '', () => '{', () => '{}', () => 'null']) {
      native[symbol] = failure;
      fallbackOnce();
    }
    let calls = 0;
    assert.throws(() => invoke(raw, decode, () => { ++calls; throw new Error('fallback failed'); }), /fallback failed/);
    assert.equal(calls, 1);
    reset();
    assert.equal(hasCoreProjection(symbol), false);
    fallbackOnce();
  });
}
