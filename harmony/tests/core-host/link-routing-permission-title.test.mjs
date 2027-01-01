import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostLinkRouting, hostPermissionTitle } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectLinkRoutingOrFallback, projectPermissionTitleOrFallback } =
  await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { permissionTitleSpec } = await import('../../entry/src/main/ets/core/PermissionTitle.ts');
const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/link_routing_permission_title_manifest.json');
const suites = [
  {
    domain: 'link-routing', kind: 'link_routing', file: 'url-classification', count: 50,
    symbol: 'coreProjectLinkRouting', bridge: hostLinkRouting, request: row => ({ url: row.url }),
    invalid: [null, {}, [''], { url: false }, { url: '', expected: 'public' }], duplicate: 'url',
  },
  {
    domain: 'permission-title', kind: 'permission_title', file: 'cases', count: 16,
    symbol: 'coreProjectPermissionTitle', bridge: hostPermissionTitle, request: row => row.input,
    invalid: [null, [], ['', 'cmd'], { tool_name: null }, { command: 1 }, { key: '' }], duplicate: 'command',
  },
];
assert.equal(Object.keys(manifest).length, suites.length);

async function replay({ domain, file, count, request }, project) {
  const { version, cases } = read(`spec/fixtures/${domain}/${file}.json`);
  const names = manifest[domain];
  assert.equal(version, 1);
  assert.equal(names.length, count);
  assert.equal(new Set(names).size, count);
  assert.ok(names.every(name => typeof name === 'string' && name.length));
  assert.deepEqual(cases.map(row => row.name), names);
  for (const row of cases) {
    const actual = await project(request(row));
    assert.deepEqual(actual, row.expected, row.name);
    assert.notDeepEqual(actual, typeof actual === 'string' ? 'wrong' : { ...row.expected, key: 'wrong' }, row.name);
  }
}

test('ArkTS host: link routing 50/50 and permission titles 16/16', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const suite of suites) {
    const { kind, invalid, duplicate } = suite;
    await replay(suite, input => host.projection(kind, input));
    const error = new RegExp(`${kind}: invalid input`);
    for (const input of invalid) await assert.rejects(host.projection(kind, input), error);
    // Malformed syntax must reach the Rust projector, not just throw in a Node JSON.parse.
    await assert.rejects(host.projection(`${kind}_raw`, 'not JSON'), error);
    assert.throws(() => suite.bridge('not JSON'), { message: `core rejected the input: "${kind}: invalid input"` });
    await assert.rejects(host.projectionJSON(`{"kind":"${kind}","input":{"${duplicate}":"a","${duplicate}":"b"}}`), error);
  }
  await host.end();
});

test('A missing native symbol can throw without hiding any other replay', t => {
  const siblings = ['coreProjectDeepLinks', 'coreProjectSideFold', 'coreProjectBackgroundFold', ...suites.map(s => s.symbol)];
  const reset = () => {
    for (const symbol of siblings) delete native[symbol];
    resetNativeCoreProjections();
  };
  t.after(reset);
  for (const symbol of ['coreProjectBackgroundFold', ...suites.map(s => s.symbol)]) {
    reset();
    for (const other of siblings) native[other] = () => other;
    Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('older module'); } });
    const names = registerNativeCoreProjections();
    assert.equal(hasCoreProjection(symbol), false);
    for (const other of siblings.filter(name => name !== symbol)) {
      assert.ok(names.includes(other), other);
      assert.equal(getCoreProjections()[other]('{}'), other);
    }
  }
});

test('NativeCore: both optional hooks replay 50 + 16 and distinguish unavailability from valid results', async t => {
  t.after(() => {
    for (const { symbol } of suites) delete native[symbol];
    resetNativeCoreProjections();
  });
  const missing = registerNativeCoreProjections();
  let fallbacks = 0;
  const title = input => projectPermissionTitleOrFallback(JSON.stringify(input), raw => {
    const output = JSON.parse(raw);
    return typeof output?.key === 'string' && output.key !== 'permission_run_fallback' ? output : undefined;
  }, () => {
    fallbacks++;
    return permissionTitleSpec(input.tool_name, input.command);
  });
  const example = { tool_name: 'todo_create' };
  const unavailable = () => {
    assert.equal(projectLinkRoutingOrFallback('{"url":"https://example.com"}'), 'invalid');
    const before = fallbacks;
    assert.deepEqual(title(example), { key: 'permission_todo_create' });
    assert.equal(fallbacks, before + 1);
  };
  unavailable();
  for (const { symbol, bridge } of suites) {
    assert.ok(!missing.includes(symbol));
    assert.equal(hasCoreProjection(symbol), false);
    native[symbol] = bridge;
  }
  const names = registerNativeCoreProjections();
  registerCoreProjections({ coreProjectSort: () => '' }); // Cloning a partial registration must retain both.
  for (const suite of suites) {
    const { symbol, invalid, duplicate } = suite;
    assert.ok(names.includes(symbol));
    assert.equal(hasCoreProjection(symbol), true);
    const hook = getCoreProjections()[symbol];
    await replay(suite, input => JSON.parse(hook(JSON.stringify(input))));
    if (suite.kind === 'link_routing') {
      assert.equal(projectLinkRoutingOrFallback('{"url":"https://example.com"}'), 'public');
      assert.equal(projectLinkRoutingOrFallback('{"url":"http://metadata"}'), 'metadata');
    } else {
      assert.deepEqual(title({}), { key: '' });
      assert.equal(fallbacks, 1, 'a valid empty title must come from the host');
      assert.deepEqual(title({ command: 'ol POST /tasks' }), { key: 'permission_todo_create' });
      assert.equal(fallbacks, 2, 'a local route can still use the platform reader');
    }
    for (const input of invalid) assert.equal(hook(JSON.stringify(input)), '');
    assert.equal(hook('not JSON'), '');
    assert.equal(hook(`{"${duplicate}":"a","${duplicate}":"b"}`), '');
  }
  // A real title fallback may have submitted a task. Finish it before replacing its binding.
  await new Promise(resolve => setImmediate(resolve));
  for (const result of ['', 'not JSON', '{}', '"unknown"']) {
    for (const { symbol } of suites) native[symbol] = () => result;
    unavailable();
    await new Promise(resolve => setImmediate(resolve));
  }
  for (const { symbol } of suites) {
    native[symbol] = () => { throw new Error('unavailable'); };
    assert.equal(getCoreProjections()[symbol]('{}'), '');
  }
  unavailable();
  // The real title fallback can submit a task. Drain it before removing this test's bindings.
  await new Promise(resolve => setImmediate(resolve));
  resetNativeCoreProjections();
  for (const { symbol } of suites) assert.equal(hasCoreProjection(symbol), false);
  unavailable();
});
