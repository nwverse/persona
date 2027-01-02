import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostInjected, hostStarPrompt } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectInjectedOrFallback, projectStarPromptOrFallback } =
  await import('../../entry/src/main/ets/core/CoreProjections.ts');
const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/injected_star_prompt_manifest.json');
function fixture(path) {
  const doc = read(`spec/fixtures/${path}.json`);
  assert.equal(doc.version, 1);
  return doc;
}
const base = fixture('injected/cases').cases;
const split = fixture('injected/split/lost_tasks');
assert.deepEqual(split.replaces, ['system_lost_tasks']);
assert.deepEqual(split.cases.map(row => row.name), split.replaces);
assert.equal(base.length, 18);
assert.equal(base[11].name, split.replaces[0]);
assert.notDeepEqual(base[11].expected, split.cases[0].expected);
const injected = [...base.filter(row => !split.replaces.includes(row.name)), ...split.cases];
const prompts = fixture('star-prompt/cases').cases;
const suites = [
  {
    domain: 'injected', kind: 'injected', count: 18, rows: injected, request: row => row.input,
    symbol: 'coreProjectInjected', bridge: hostInjected, replay: projectInjectedOrFallback,
    invalid: [{ text: null }, ['message'], { text: '', expected: null }], duplicate: '"text":"a"',
  },
  {
    domain: 'star-prompt', kind: 'star_prompt', count: 13, rows: prompts, request: ({ state, now, event }) => ({ state, now, event }),
    symbol: 'coreProjectStarPrompt', bridge: hostStarPrompt, replay: projectStarPromptOrFallback,
    invalid: [{ state: prompts[0].state, now: 1 }, { state: prompts[0].state, now: -1, event: null },
      { state: prompts[0].state, now: 0, event: { launch: null } }], duplicate: '"event":"launch"',
  },
];
assert.equal(Object.keys(manifest).length, suites.length);

async function replay({ domain, rows, request, count }, project) {
  const names = manifest[domain];
  assert.equal(names.length, count);
  assert.equal(new Set(names).size, count);
  assert.ok(names.every(name => typeof name === 'string' && name.length));
  assert.deepEqual(rows.map(row => row.name), names);
  for (const row of rows) {
    const actual = await project(request(row));
    assert.deepEqual(actual, row.expected, row.name);
    const wrong = domain === 'injected' ? { ...row.expected, line: 'wrong' } : { ...row.expected, toast: !row.expected.toast };
    assert.notDeepEqual(actual, wrong, row.name);
  }
}

function duplicateRequest({ duplicate, rows, request }) {
  const first = JSON.stringify(request(rows[0]));
  return `{${duplicate},${first.slice(1)}`;
}

function badRequests(suite) {
  return ['not JSON', 'null', '{}', '[]', duplicateRequest(suite), ...suite.invalid.map(input => JSON.stringify(input))];
}

test('ArkTS host: 18/18 current injected messages and 13/13 complete star prompt steps', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const suite of suites) {
    const { kind } = suite;
    await replay(suite, input => host.projection(kind, input));
    const error = new RegExp(`${kind}: invalid input`);
    const bad = badRequests(suite);
    for (const raw of bad) await assert.rejects(host.projection(`${kind}_raw`, raw), error);
    await assert.rejects(host.projectionJSON(`{"kind":"${kind}","input":${duplicateRequest(suite)}}`), error);
    assert.throws(() => suite.bridge('not JSON'), { message: `core rejected the input: "${kind}: invalid input"` });
  }
  await host.end();
});

function reset() {
  for (const { symbol } of suites) delete native[symbol];
  resetNativeCoreProjections();
}

test('Both optional probes are isolated, even when property lookup throws', t => {
  t.after(reset);
  for (const { symbol } of suites) {
    reset();
    const sibling = suites.find(s => s.symbol !== symbol).symbol;
    native[sibling] = () => 'available';
    Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('missing'); } });
    assert.ok(registerNativeCoreProjections().includes(sibling));
    assert.equal(hasCoreProjection(symbol), false);
    assert.equal(getCoreProjections()[sibling]('{}'), 'available');
  }
});

test('Registered hooks: 18 + 13 real replays; JSON null is success and fallback runs only on failure', async t => {
  t.after(reset);
  const missing = registerNativeCoreProjections();
  for (const { symbol, bridge, replay: run } of suites) {
    assert.ok(!missing.includes(symbol));
    assert.equal(run('{}', JSON.parse, () => 'local'), 'local');
    native[symbol] = bridge;
  }
  const names = registerNativeCoreProjections();
  registerCoreProjections({ coreProjectSort: () => '' });
  for (const suite of suites) {
    const { symbol, replay: run } = suite;
    assert.ok(names.includes(symbol) && hasCoreProjection(symbol));
    await replay(suite, input => run(JSON.stringify(input), JSON.parse, () => assert.fail('unexpected fallback')));
    const hook = getCoreProjections()[symbol];
    for (const raw of badRequests(suite)) assert.equal(hook(raw), '');
    for (const failed of [() => '', () => 'bad JSON', () => '{}', () => { throw new Error('unavailable'); }]) {
      native[symbol] = failed;
      const decode = raw => JSON.parse(raw).unsupported;
      let calls = 0;
      assert.equal(run('{}', decode, () => ++calls), 1);
      assert.equal(calls, 1);
    }
    assert.equal(hook('{}'), '');
  }
  reset();
  for (const { symbol, replay: run } of suites) {
    assert.equal(hasCoreProjection(symbol), false);
    assert.equal(run('{}', JSON.parse, () => 'local'), 'local');
  }
});
