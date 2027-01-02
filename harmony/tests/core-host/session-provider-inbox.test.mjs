import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { hostSessionInfo, hostProviderImportLink, hostInboxSources } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';
import { harmonyInboxSources } from '../support/inbox-sources.mjs';

const hooks = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const path = file => fileURLToPath(new URL(`../../../native/app-core/tests/session_provider_inbox_${file}`, import.meta.url));
const names = JSON.parse(readFileSync(path('manifest.json'), 'utf8'));
const { cases } = JSON.parse(execFileSync('python3', ['-I', path('cases.py')], { encoding: 'utf8' }));
const domains = [
  { kind: 'session_info', symbol: 'coreProjectSessionInfo', binding: hostSessionInfo,
    project: hooks.projectSessionInfoOrFallback, counts: { detail: 21, errors: 18, server: 14 } },
  { kind: 'provider_import_link', symbol: 'coreProjectProviderImportLink', binding: hostProviderImportLink,
    project: hooks.projectProviderImportLinkOrFallback, counts: { encode: 7, links: 54 } },
  { kind: 'inbox_sources', symbol: 'coreProjectInboxSources', binding: hostInboxSources,
    project: hooks.projectInboxSourcesOrFallback, counts: { presence: 6, options: 1 }, reader: harmonyInboxSources },
];
const keys = domains.flatMap(d => Object.keys(d.counts)).sort();
assert.deepEqual(Object.keys(names).sort(), keys);
assert.deepEqual(Object.keys(cases).sort(), keys);

function reset() {
  for (const { symbol } of domains) delete native[symbol];
  resetNativeCoreProjections();
}

for (const { kind, symbol, binding, project, counts, reader } of domains) {
  test(`${kind}: complete results through the host and optional ArkTS hook`, async t => {
    const host = startCore();
    t.after(() => host.kill());
    t.after(reset);
    native[symbol] = binding;
    assert.deepEqual(registerNativeCoreProjections(), [symbol]);
    registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hasCoreProjection(symbol), true);
    for (const [op, count] of Object.entries(counts)) {
      assert.equal(cases[op].length, count);
      assert.equal(new Set(names[op]).size, count);
      assert.deepEqual(cases[op].map(c => c.name), names[op]);
      if (count > 1) assert.notDeepEqual(cases[op].map(c => c.name).reverse(), names[op]);
      for (const { name, input, expected } of cases[op]) {
        assert.equal(input.operation, op);
        const actual = await host.projection(kind, input);
        assert.deepEqual(actual, expected, name);
        if (reader) assert.deepEqual(actual, reader(input), name);
        const raw = project(JSON.stringify(input), JSON.parse, () => assert.fail(`unexpected fallback: ${name}`));
        assert.deepEqual(raw, expected, name);
        if (op === 'encode') assert.equal(JSON.stringify(raw.payload), JSON.stringify(expected.payload), name);
      }
    }
    const invalid = [null, [], {}, { operation: 'unknown', input: {} }, { operation: Object.keys(counts)[0], input: [] }];
    for (const value of invalid) await assert.rejects(host.projection(kind, value), new RegExp(`${kind}:`));
    const first = cases[Object.keys(counts)[0]][0].input;
    const duplicate = JSON.stringify(first).replace('{', '{"operation":"unknown",');
    const over = JSON.stringify(first).replace('{', '{' + ' '.repeat(512 * 1024));
    for (const bad of ['{', '[]{}', duplicate, over, ...invalid.map(v => JSON.stringify(v))]) {
      assert.equal(getCoreProjections()[symbol](bad), '');
    }
    await host.end();
  });

  test(`${kind}: missing, throwing, empty or unsupported results call pure TS once`, t => {
    t.after(reset);
    function fallback(request) {
      let calls = 0;
      // The owner supplies its own fallback; only Inbox has an equivalent local reader.
      const local = () => reader ? reader(request) : { local: request.operation };
      const actual = project(JSON.stringify(request), raw => {
        const value = JSON.parse(raw);
        return value?.supported ? value : undefined;
      }, () => { ++calls; return local(); });
      assert.equal(calls, 1);
      assert.deepEqual(actual, local());
    }
    for (const op of Object.keys(counts)) for (const row of cases[op]) fallback(row.input);
    Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('old library'); } });
    const sibling = domains.find(d => d.symbol !== symbol);
    native[sibling.symbol] = sibling.binding;
    assert.deepEqual(registerNativeCoreProjections(), [sibling.symbol]);
    assert.equal(hasCoreProjection(symbol), false);
    reset();
    for (const fail of [() => { throw new Error('call failed'); }, () => '', () => '{', () => '{}']) {
      native[symbol] = fail;
      assert.deepEqual(registerNativeCoreProjections(), [symbol]);
      for (const op of Object.keys(counts)) fallback(cases[op][0].input);
    }
    let calls = 0;
    assert.throws(() => project('{}', () => undefined, () => { ++calls; throw new Error('reader failed'); }), /reader failed/);
    assert.equal(calls, 1);
    reset();
    assert.equal(hasCoreProjection(symbol), false);
  });
}

test('stored presence matrix and ordered, deduplicated labels match the real ArkTS helpers', async t => {
  const host = startCore();
  t.after(() => host.kill());
  const flags = [0, 1, 2, 3].map(bits => ({ lark: Boolean(bits & 1), mail: Boolean(bits & 2) }));
  for (const offers of flags) for (const stored_sources of [...flags, null, undefined]) {
    const request = { operation: 'presence', input: { offers, stored_sources } };
    assert.deepEqual(await host.projection('inbox_sources', request), harmonyInboxSources(request));
  }
  const choices = [null, 0, {}, { source: ' ' }, { source: ' a ', name: ' A ' }, { source: 'a', name: 'Later' },
    { source: 'a', source_label: ' b ' }, { source: 'a', source_label: 'b', name: 'Other' }, { source: 'c' }];
  for (let i = 0; i < choices.length; ++i) {
    const request = { operation: 'options', input: { source_options: choices.slice(i).concat(choices.slice(0, i)) } };
    assert.deepEqual(await host.projection('inbox_sources', request), harmonyInboxSources(request));
  }
  await host.end();
});
