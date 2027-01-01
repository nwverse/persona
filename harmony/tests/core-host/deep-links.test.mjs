import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostDeepLinks } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const doc = read('spec/fixtures/deep-links/cases.json');
const manifest = read('native/app-core/tests/deep_links_manifest.json');
const counts = { build: 28, links: 4, parse: 78 };
assert.equal(doc.version, 1);
assert.deepEqual(Object.keys(manifest).sort(), Object.keys(counts).sort());
const cases = [];
for (const [operation, count] of Object.entries(counts)) {
  const rows = doc[operation];
  assert.equal(rows.length, count);
  assert.equal(new Set(manifest[operation]).size, count);
  assert.deepEqual(rows.map(c => c.name), manifest[operation]);
  for (const { name, page, path, base, web, app, url, hubs, reason, route } of rows) {
    let request, expected;
    if (operation === 'parse') {
      request = { operation, url, hubs: hubs.map(id => doc.hubs[id]) };
      expected = reason === undefined ? { page } : { page, reason };
    } else if (operation === 'links') {
      request = { operation, page, base };
      expected = { web, app };
    } else {
      request = { operation, page };
      expected = { path };
    }
    cases.push({ name: `${operation}/${name}`, request, expected, route });
  }
}
assert.equal(cases.length, 110);
const owners = read('spec/fixtures/deep-links/owner-paths.json');
assert.equal(owners.version, 1);
assert.equal(owners.parse.length, 12);

async function replay(project) {
  let routes = 0;
  for (const { name, request, expected, route } of cases) {
    const actual = await project(request);
    assert.deepEqual(actual, expected, name);
    const wrong = { ...expected };
    delete wrong[Object.keys(wrong)[0]];
    assert.notDeepEqual(actual, wrong, name);
    if (route !== undefined || expected.reason) {
      const result = await project({ ...request, desktop: true });
      assert.deepEqual(result, route === undefined ? expected : { ...expected, route }, name);
      if (route !== undefined) routes++;
    }
  }
  assert.equal(routes, 14);
  for (const { name, url, ...expected } of owners.parse) {
    assert.deepEqual(await project({ operation: 'parse', url, hubs: [] }), expected, name);
  }
}

const refused = { operation: 'parse', url: 'persona://open/%252e%252e/todos', hubs: [], desktop: true };
const malformed = [{}, [], ['build', { page: 'persona' }], { operation: 'build', page: { page: 'todo', id: '' } },
  { operation: 'build', page: { page: 'knowledge', kind: 'future' } },
  { operation: 'links', page: { page: 'agents' } }, { ...refused, hubs: [['h', []]] }, { ...refused, page: null }];

test('ArkTS host: deep links 110/110, including page refusals and filtered Desktop routes', async t => {
  const host = startCore();
  t.after(() => host.kill());
  await replay(request => host.projection('deep_links', request));
  for (const bad of malformed) await assert.rejects(host.projection('deep_links', bad), /deep_links:/);
  assert.deepEqual(await host.projection('deep_links', refused), { page: null, reason: 'unsafe' });
  await host.end();
});

test('NativeCore: optional deep links hook replays 110/110 and distinguishes failure from refusal', async t => {
  t.after(() => {
    delete native.coreProjectDeepLinks;
    resetNativeCoreProjections();
  });
  assert.ok(!registerNativeCoreProjections().includes('coreProjectDeepLinks'));
  assert.equal(hasCoreProjection('coreProjectDeepLinks'), false);
  native.coreProjectDeepLinks = hostDeepLinks;
  assert.ok(registerNativeCoreProjections().includes('coreProjectDeepLinks'));
  registerCoreProjections({ coreProjectSort: () => '' });
  const hook = getCoreProjections().coreProjectDeepLinks;
  await replay(request => JSON.parse(hook(JSON.stringify(request))));
  for (const bad of malformed) assert.equal(hook(JSON.stringify(bad)), '');
  assert.equal(hook('not JSON'), '');
  assert.deepEqual(JSON.parse(hook(JSON.stringify(refused))), { page: null, reason: 'unsafe' });
  native.coreProjectDeepLinks = () => { throw new Error('unavailable'); };
  assert.equal(hook(JSON.stringify(refused)), '');
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectDeepLinks'), false);
});
