import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostGraphLayout, hostMinutesWait, hostPromptCache } from '../agent-view-core.mjs';
import { harmonyLayout, harmonyWait } from '../support/layout-wait.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectGraphLayoutOrFallback, projectMinutesWaitOrFallback, projectPromptCacheOrFallback } =
  await import('../../entry/src/main/ets/core/CoreProjections.ts');
const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/graph_layout_minutes_wait_prompt_cache_manifest.json');

// No live reader for the retired notice. Exercise the caller-supplied TS fallback with the fixture rates.
function estimate({ prompt_cache: cache, now, price }) {
  const expired = Date.parse(now) >= Date.parse(cache.expires_at);
  if (!cache.rewrite_tokens || price?.cache_write == null || price.cache_read == null) return { expired, extra_usd: null };
  const write = cache.ttl === 'one_hour' ? price.cache_write_1h ?? price.cache_write : price.cache_write;
  return { expired, extra_usd: Math.max(0, (write - price.cache_read) * cache.rewrite_tokens / 1e6) };
}

const readers = {
  graph_layout: { count: 19, symbol: 'coreProjectGraphLayout', host: hostGraphLayout, invoke: projectGraphLayoutOrFallback,
    input: row => row.graph, fallback: harmonyLayout, field: 'at' },
  minutes_wait: { count: 17, symbol: 'coreProjectMinutesWait', host: hostMinutesWait, invoke: projectMinutesWaitOrFallback,
    input: ({ minutes_state, has_minutes, transcription }) => ({ minutes_state, has_minutes, transcription }),
    fallback: harmonyWait, field: 'line' },
  prompt_cache: { count: 6, symbol: 'coreProjectPromptCache', host: hostPromptCache, invoke: projectPromptCacheOrFallback,
    input: row => row.input, fallback: estimate, field: 'extra_usd' },
};

function corpus(kind) {
  const { version, cases } = read(`spec/fixtures/${kind.replaceAll('_', '-')}/cases.json`);
  assert.equal(version, 1);
  const names = cases.map(row => row.name);
  assert.equal(names.length, readers[kind].count);
  assert.equal(new Set(names).size, names.length);
  assert.deepEqual(names, manifest[kind]);
  assert.notDeepEqual(names.toReversed(), manifest[kind]);
  return cases;
}

const invalid = [null, [], {}, 'bad'];

test('graph_layout, minutes_wait and prompt_cache: complete host results and hub publication', async t => {
  assert.deepEqual(Object.keys(manifest).sort(), Object.keys(readers).sort());
  const host = startCore();
  t.after(() => host.kill());
  let publications = 0;
  for (const [kind, reader] of Object.entries(readers)) {
    for (const row of corpus(kind)) {
      const input = reader.input(row);
      const actual = await host.projection(kind, input);
      assert.deepEqual(actual, row.expected, row.name);
      assert.deepEqual(actual, reader.fallback(input), row.name);
      if (row.hub) {
        const view = await host.projection(kind, { hub: row.hub });
        const { gaps, ...expected } = row.transcription;
        assert.deepEqual(view, expected, row.name);
        assert.deepEqual(harmonyWait({ ...input, transcription: view }), row.expected, row.name);
        publications++;
      }
    }
    for (const input of invalid) await assert.rejects(host.projection(kind, input), new RegExp(`${kind}:`));
  }
  assert.equal(publications, 10);
  await host.end();
});

for (const [kind, { symbol, host, invoke, input, fallback, field }] of Object.entries(readers)) {
  test(`${kind}: the real optional hook survives partial registration and falls back exactly once`, t => {
    function reset() {
      delete native[symbol];
      delete native.coreProjectSort;
      resetNativeCoreProjections();
    }
    t.after(reset);
    const rows = corpus(kind);
    function replay(row, expectedCalls) {
      const value = input(row);
      let calls = 0;
      const result = invoke(JSON.stringify(value), text => {
        const parsed = JSON.parse(text);
        return Object.hasOwn(parsed, field) ? parsed : undefined;
      }, () => {
        calls++;
        return fallback(value);
      });
      assert.equal(calls, expectedCalls, row.name);
      assert.deepEqual(result, row.expected, row.name);
    }
    registerNativeCoreProjections();
    assert.equal(hasCoreProjection(symbol), false);
    for (const row of rows) replay(row, 1);
    Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('older library'); } });
    native.coreProjectSort = () => '[]';
    assert.deepEqual(registerNativeCoreProjections(), ['coreProjectSort']);
    reset();
    native[symbol] = host;
    assert.deepEqual(registerNativeCoreProjections(), [symbol]);
    registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hasCoreProjection(symbol), true);
    for (const row of rows) {
      replay(row, 0);
      if (row.hub) {
        const { gaps, ...expected } = row.transcription;
        assert.deepEqual(invoke(JSON.stringify({ hub: row.hub }), JSON.parse, () => assert.fail(row.name)), expected);
      }
    }
    if (kind === 'minutes_wait') {
      assert.equal(invoke('{"hub":{"mode":""}}', JSON.parse, () => assert.fail('valid JSON null')), null);
    }
    for (const bad of ['{', ...invalid.map(v => JSON.stringify(v))]) assert.equal(getCoreProjections()[symbol](bad), '');
    for (const failed of [() => { throw new Error('failed call'); }, () => '', () => '{', () => '{}']) {
      native[symbol] = failed;
      replay(rows[0], 1);
    }
    let calls = 0;
    assert.throws(() => invoke('{}', () => undefined, () => {
      calls++;
      throw new Error('reader failed');
    }), /reader failed/);
    assert.equal(calls, 1);
    reset();
    assert.equal(hasCoreProjection(symbol), false);
    replay(rows[0], 1);
  });
}
