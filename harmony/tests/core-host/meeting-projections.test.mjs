import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostSpeakersNames, hostMinutesOverview, hostMinutesDebates } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectSpeakersNamesOrFallback, projectMinutesOverviewOrFallback, projectMinutesDebatesOrFallback } =
  await import('../../entry/src/main/ets/core/CoreProjections.ts');
const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const order = read('native/app-core/tests/meeting_projections_manifest.json');
const readers = {
  speakers_names: { count: 20, symbol: 'coreProjectSpeakersNames', host: hostSpeakersNames,
    invoke: projectSpeakersNamesOrFallback, valid: v => Array.isArray(v?.displays) || Array.isArray(v?.undo) || typeof v?.error_code === 'string' },
  minutes_overview: { count: 15, symbol: 'coreProjectMinutesOverview', host: hostMinutesOverview,
    invoke: projectMinutesOverviewOrFallback, valid: v => v?.layout === 'legacy' || v?.layout === 'overview' },
  minutes_debates: { count: 15, symbol: 'coreProjectMinutesDebates', host: hostMinutesDebates,
    invoke: projectMinutesDebatesOrFallback, valid: v => Array.isArray(v?.debates) },
};

function corpus(suite) {
  const { version, cases } = read(`spec/fixtures/${suite.replaceAll('_', '-')}/cases.json`);
  assert.equal(version, 1);
  assert.equal(cases.length, readers[suite].count);
  const names = cases.map(row => row.name);
  assert.equal(new Set(names).size, cases.length);
  assert.deepEqual(names, order[suite]);
  return cases.map(({ name, kind, input, expected }) => ({ name, input: kind ? { kind, input } : input, expected }));
}

test('50 complete host frames with no answers, including resubmitted inverse operations', async t => {
  const host = startCore();
  t.after(() => host.kill());
  assert.deepEqual(Object.keys(order).sort(), Object.keys(readers).sort());
  for (const suite of Object.keys(readers)) {
    for (const { name, input, expected } of corpus(suite)) {
      const result = await host.projection(suite, input);
      assert.deepEqual(result, expected, name);
      if (result.verify_undo_roundtrip) {
        const { people, edits, undo } = result;
        const inverse = { kind: 'edit', input: { ...input.input, people, edits, ops: undo } };
        assert.deepEqual((await host.projection(suite, inverse)).people, input.input.people, name);
      }
      await assert.rejects(host.projection(suite, { ...input, expected }), new RegExp(`${suite}:`));
    }
    for (const bad of [null, [], {}, { minutes: [] }]) await assert.rejects(host.projection(suite, bad), new RegExp(`${suite}:`));
  }
  await host.end();
});

for (const [suite, { symbol, host, invoke, valid, count }] of Object.entries(readers)) {
  test(`${suite}: ${count} registered results; older or broken hooks use the caller's pure reader once`, t => {
    const reset = () => {
      delete native[symbol];
      delete native.coreProjectSort;
      resetNativeCoreProjections();
    };
    t.after(reset);
    const rows = corpus(suite);
    const decode = raw => {
      const value = JSON.parse(raw);
      return valid(value) ? value : undefined;
    };
    const fallback = input => {
      let calls = 0;
      const local = () => { calls++; return { source: 'pureTS', input }; };
      assert.deepEqual(invoke(JSON.stringify(input), decode, local), { source: 'pureTS', input });
      assert.equal(calls, 1);
    };
    // An unavailable symbol must not disable unrelated registered methods.
    Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('older library'); } });
    native.coreProjectSort = () => '[]';
    assert.deepEqual(registerNativeCoreProjections(), ['coreProjectSort']);
    fallback(rows[0].input);
    reset();
    native[symbol] = host;
    assert.deepEqual(registerNativeCoreProjections(), [symbol]);
    registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hasCoreProjection(symbol), true);
    for (const { name, input, expected } of rows) {
      assert.deepEqual(invoke(JSON.stringify(input), decode, () => assert.fail(`unexpected fallback: ${name}`)), expected, name);
    }
    for (const raw of ['{', 'null', '[]', '{}']) assert.equal(getCoreProjections()[symbol](raw), '');
    for (const bad of [() => { throw new Error('native'); }, () => '', () => '{', () => '{}', () => 'null']) {
      native[symbol] = bad;
      fallback(rows[0].input);
    }
    let calls = 0;
    assert.throws(() => invoke('{}', decode, () => { calls++; throw new Error('reader'); }), /reader/);
    assert.equal(calls, 1);
    reset();
    assert.equal(hasCoreProjection(symbol), false);
    for (const { input } of rows) fallback(input);
  });
}
