import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { hostForward, hostTimeRule, hostInputClip } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectForwardOrFallback, projectTimeRuleOrFallback, projectInputClipOrFallback } =
  await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { whenForm, calendarDayInZone } = await import('../../entry/src/main/ets/core/TimeRule.ts');
const { forwardLimit, forwardURL, forwardPrefix, forwardGroups } = await import('../../entry/src/main/ets/core/ChatForwardWire.ts');
const root = relative => fileURLToPath(new URL(`../../../${relative}`, import.meta.url));
const read = relative => JSON.parse(readFileSync(root(relative), 'utf8'));
const manifest = read('native/app-core/tests/message_projection_manifest.json');
const times = read('spec/fixtures/time-rule/cases.json').cases;
const cases = JSON.parse(execFileSync('python3', ['-I', root('native/app-core/tests/message_projection_cases.py')],
  { encoding: 'utf8', maxBuffer: 16 * 1024 * 1024 }));
assert.deepEqual(Object.keys(manifest).sort(), ['forward', 'input_clip', 'time_rule']);
assert.deepEqual(Object.keys(cases).sort(), ['forward', 'go', 'sdk', 'time_rule']);
const suites = [
  { kind: 'forward', symbol: 'coreProjectForward', binding: hostForward, project: projectForwardOrFallback },
  { kind: 'time_rule', symbol: 'coreProjectTimeRule', binding: hostTimeRule, project: projectTimeRuleOrFallback },
  { kind: 'input_clip', symbol: 'coreProjectInputClip', binding: hostInputClip, project: projectInputClipOrFallback },
];

function* rows(kind) {
  const clip = kind === 'input_clip';
  for (const key of clip ? ['go', 'sdk'] : [kind]) {
    const names = cases[key].map(r => r.name);
    assert.equal(names.length, clip ? 21 : 12);
    assert.equal(new Set(names).size, names.length);
    assert.deepEqual(names, manifest[kind]);
    assert.notDeepEqual(names.toReversed(), manifest[kind]);
    for (const row of cases[key]) {
      if (clip) assert.equal(row.input.encoding, key);
      yield row;
    }
  }
}

const bad = [null, [], {}, { expected: {} }];
test('ArkTS host frame replay: 12 forward, 12 time forms, 21 Go and 21 SDK documents', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const { kind } of suites) {
    for (const { name, input, expected } of rows(kind)) {
      const actual = await host.projection(kind, input);
      assert.deepEqual(actual, kind === 'input_clip' ? JSON.parse(expected) : expected, name);
      if (kind === 'time_rule') {
        const source = times.find(r => r.name === name).input;
        const local = whenForm(source.at, source.now, source.time_zone);
        if (local.form === 'date') {
          assert.deepEqual(actual, { form: 'date', date: local.date, shows_year: local.showsYear });
        } else assert.deepEqual(actual, local);
        const day = iso => {
          const { year, month, day } = calendarDayInZone(iso, source.time_zone);
          return [year, month, day];
        };
        const calendar = { source: 'local', at: day(input.at), now: day(input.now) };
        assert.deepEqual(await host.projection(kind, { ...input, calendar }), expected, name);
      }
      if (kind === 'forward' && input.operation === 'read') {
        const { entries, rest } = forwardPrefix(input.message);
        assert.equal(rest, actual.rest);
        assert.deepEqual(entries.map(e => e.msg), actual.blocks.map(b => b.msg));
        assert.deepEqual(forwardGroups(entries).map(g => g.map(e => entries.indexOf(e))), actual.groups);
      }
      if (input.operation === 'url') assert.equal(actual, forwardURL(input.machine, input.session, input.item));
      if (input.operation === 'budget') assert.equal(actual, forwardLimit(input.count));
    }
    for (const input of bad) await assert.rejects(host.projection(kind, input), new RegExp(`${kind}:`));
  }
  await assert.rejects(host.projection('input_clip', { encoding: 'go', json: '{' }), /input_clip:/);
  await assert.rejects(host.projectionJSON('{"kind":"forward","input":{"operation":"budget","count":1,"count":3}}'), /forward:/);
  await host.end();
});

test('NativeCore registers independent optional message replays and runs the caller fallback exactly once', t => {
  function clear() {
    for (const { symbol } of suites) delete native[symbol];
    resetNativeCoreProjections();
  }
  t.after(clear);
  const input = JSON.stringify(cases.time_rule[0].input);
  const pure = [() => forwardLimit(7), () => whenForm(times[0].input.at, times[0].input.now, times[0].input.time_zone),
    () => JSON.parse('{"key":"retained"}')];
  function checkFallback() {
    for (const [i, { project }] of suites.entries()) {
      let calls = 0;
      const fallback = () => { calls++; return pure[i](); };
      assert.deepEqual(project(input, json => JSON.parse(json)?.unsupported, fallback), pure[i]());
      assert.equal(calls, 1);
    }
  }
  registerNativeCoreProjections();
  checkFallback();
  for (const missing of suites) {
    clear();
    for (const { symbol, binding } of suites) native[symbol] = binding;
    Object.defineProperty(native, missing.symbol, { configurable: true, get() { throw new Error('older library'); } });
    const names = registerNativeCoreProjections();
    for (const { symbol } of suites) {
      assert.equal(names.includes(symbol), symbol !== missing.symbol);
      assert.equal(hasCoreProjection(symbol), symbol !== missing.symbol);
    }
  }
  clear();
  for (const { symbol, binding } of suites) native[symbol] = binding;
  registerNativeCoreProjections();
  registerCoreProjections({ coreProjectSort: () => '' }); // partial updates must keep all three hooks
  let fallbacks = 0;
  for (const { kind, project, symbol } of suites) {
    for (const { name, input, expected } of rows(kind)) {
      const decode = kind === 'input_clip' ? json => json : JSON.parse;
      const result = project(JSON.stringify(input), decode, () => { fallbacks++; });
      assert.deepEqual(result, expected, name);
    }
    for (const invalid of [...bad.map(b => JSON.stringify(b)), '{']) assert.equal(getCoreProjections()[symbol](invalid), '');
  }
  assert.equal(fallbacks, 0);
  for (const fail of [() => { throw new Error('native'); }, () => '', () => '{', () => '{}']) {
    for (const { symbol } of suites) native[symbol] = fail;
    checkFallback();
  }
  for (const { project } of suites) {
    let calls = 0;
    assert.throws(() => project(input, () => undefined, () => { calls++; throw new Error('reader'); }), /reader/);
    assert.equal(calls, 1);
  }
  clear();
  for (const { symbol } of suites) assert.equal(hasCoreProjection(symbol), false);
  checkFallback();
});
