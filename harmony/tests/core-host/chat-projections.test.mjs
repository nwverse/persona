import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostBotSessions, hostPassedUpCards, hostChatExport } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectBotSessionsOrFallback, projectPassedUpCardsOrFallback, projectChatExportOrFallback } =
  await import('../../entry/src/main/ets/core/CoreProjections.ts');
const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/chat_projections_manifest.json');
const readers = {
  bot_sessions: { count: 30, symbol: 'coreProjectBotSessions', host: hostBotSessions, invoke: projectBotSessionsOrFallback,
    accept: value => typeof value?.state === 'string' && typeof value.awaits_reply === 'boolean' },
  passed_up_cards: { count: 13, symbol: 'coreProjectPassedUpCards', host: hostPassedUpCards, invoke: projectPassedUpCardsOrFallback,
    accept: value => Array.isArray(value?.main) && Array.isArray(value?.lead) },
  chat_export: { count: 5, symbol: 'coreProjectChatExport', host: hostChatExport, invoke: projectChatExportOrFallback,
    accept: value => typeof value === 'string' && value.endsWith('\n') },
};

function corpus(kind) {
  const { version, cases, meta, words } = read(`spec/fixtures/${kind.replaceAll('_', '-')}/cases.json`);
  if (kind !== 'chat_export') assert.equal(version, 1);
  const names = cases.map(row => row.name);
  assert.equal(names.length, readers[kind].count);
  assert.equal(new Set(names).size, names.length);
  assert.deepEqual(names, manifest[kind]);
  assert.notDeepEqual(names.toReversed(), manifest[kind]);
  return cases.map(({ name, input, expected, items, work, partial, markdown }) => kind === 'chat_export'
    ? { name, input: { meta, words, time: 'utc', items, work, partial }, expected: markdown }
    : { name, input, expected });
}

test('all 48 projections through the host frame, with no fixture metadata or answers', async t => {
  const host = startCore();
  t.after(() => host.kill());
  assert.deepEqual(Object.keys(manifest).sort(), Object.keys(readers).sort());
  for (const kind of Object.keys(readers)) {
    for (const { name, input, expected } of corpus(kind)) {
      assert.deepEqual(await host.projection(kind, input), expected, name);
      await assert.rejects(host.projection(kind, { ...input, expected }), new RegExp(`${kind}:`));
    }
    for (const bad of [null, [], {}, 'bad']) await assert.rejects(host.projection(kind, bad), new RegExp(`${kind}:`));
  }
  await host.end();
});

for (const [kind, { symbol, host, invoke, accept, count }] of Object.entries(readers)) {
  test(`${kind}: ${count} real registered replays; a missing, throwing or rejected hook falls back exactly once`, t => {
    function reset() {
      delete native[symbol];
      delete native.coreProjectSort;
      resetNativeCoreProjections();
    }
    t.after(reset);
    const rows = corpus(kind);
    const decode = raw => {
      const value = JSON.parse(raw);
      return accept(value) ? value : undefined;
    };
    // The fallback returns a distinct sentinel, never the fixture answer. It cannot mask a failed native replay.
    const fallback = input => ({ via: 'pureTS', input });
    function checkFallback(input) {
      let calls = 0;
      const result = invoke(JSON.stringify(input), decode, () => { calls++; return fallback(input); });
      assert.equal(calls, 1);
      assert.deepEqual(result, fallback(input));
    }
    Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('older library'); } });
    native.coreProjectSort = () => '[]';
    assert.deepEqual(registerNativeCoreProjections(), ['coreProjectSort']);
    checkFallback(rows[0].input);
    reset();
    native[symbol] = host;
    assert.deepEqual(registerNativeCoreProjections(), [symbol]);
    registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hasCoreProjection(symbol), true);
    for (const { input, name, expected } of rows) {
      assert.deepEqual(invoke(JSON.stringify(input), decode, () => assert.fail(`unexpected fallback: ${name}`)), expected, name);
    }
    for (const bad of ['{', 'null', '[]', '{}']) assert.equal(getCoreProjections()[symbol](bad), '');
    for (const failure of [() => { throw new Error('native'); }, () => '', () => '{', () => '{}', () => 'null']) {
      native[symbol] = failure;
      checkFallback(rows[0].input);
    }
    let calls = 0;
    assert.throws(() => invoke('{}', decode, () => { calls++; throw new Error('reader'); }), /reader/);
    assert.equal(calls, 1);
    reset();
    assert.equal(hasCoreProjection(symbol), false);
    for (const row of rows) checkFallback(row.input);
  });
}
