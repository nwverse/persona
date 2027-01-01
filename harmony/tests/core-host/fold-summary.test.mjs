// The helper replaces the device library. The optional binding and registry are the real ArkTS code.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostFoldChanges, hostFoldSources } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/fold_summary_manifest.json');
assert.deepEqual(Object.keys(manifest).sort(), ['fold-changes', 'fold-sources']);

for (const [key, count, symbol, binding] of [
  ['changes', 13, 'coreProjectFoldChanges', hostFoldChanges],
  ['sources', 11, 'coreProjectFoldSources', hostFoldSources],
]) {
  const domain = `fold-${key}`;
  const kind = `fold_${key}`;
  const { version, cases } = read(`spec/fixtures/${domain}/cases.json`);
  assert.equal(version, 1);
  assert.equal(cases.length, count);
  assert.equal(new Set(manifest[domain]).size, count);
  assert.deepEqual(cases.map(c => c.name), manifest[domain], `exact ordered ${domain} manifest`);

  test(`ArkTS host: ${count}/${count} ${domain} summaries and refusals`, async t => {
    const host = startCore();
    t.after(() => host.kill());
    for (const { name, input, expected } of cases) {
      const actual = await host.projection(kind, input);
      assert.deepEqual(actual, expected, name);
      assert.notDeepEqual(actual, { [key]: [...expected[key], {}] }, name);
    }
    for (const bad of [{}, [[]], { items: [null] }, { items: [], expected: {} },
      { items: [{ kind: 'tool_result', tool_use_id: 'a', full_size: -1 }] }]) {
      await assert.rejects(host.projection(kind, bad), new RegExp(`${kind}: invalid run`));
    }
    assert.deepEqual(await host.projection(kind, { items: [] }), { [key]: [] });
    await host.end();
  });

  test(`NativeCore: ${symbol} is optional, survives unrelated registrations and fails explicitly`, t => {
    t.after(() => {
      delete native[symbol];
      resetNativeCoreProjections();
    });
    assert.ok(!registerNativeCoreProjections().includes(symbol));
    assert.equal(hasCoreProjection(symbol), false);
    native[symbol] = binding;
    assert.ok(registerNativeCoreProjections().includes(symbol));
    registerCoreProjections({ coreProjectSort: () => '' });
    const hook = getCoreProjections()[symbol];
    for (const { name, input, expected } of cases) {
      assert.deepEqual(JSON.parse(hook(JSON.stringify(input))), expected, name);
    }
    assert.equal(hook('{}'), '');
    native[symbol] = () => { throw new Error('binding unavailable'); };
    assert.equal(hook(JSON.stringify(cases[0].input)), '');
    resetNativeCoreProjections();
    assert.equal(hasCoreProjection(symbol), false);
  });
}
