// Real Rust through the projection command and the ArkTS registry. The helper substitutes for the device NAPI module.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostEntries } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';

const root = new URL('../../../spec/fixtures/entries/', import.meta.url);
const nativeTests = new URL('../../../native/app-core/tests/', import.meta.url);
const read = (file, directory = root) => JSON.parse(readFileSync(new URL(file, directory), 'utf8'));
const manifest = read('entries_manifest.json', nativeTests);
assert.deepEqual(Object.keys(manifest).sort(), ['cases.json', 'entries_regressions.json', 'tray/cases.json']);
const cases = [];
for (const [file, count, directory] of [['cases.json', 52, root], ['tray/cases.json', 10, root], ['entries_regressions.json', 10, nativeTests]]) {
  const doc = read(file, directory);
  assert.equal(doc.version, 1);
  assert.equal(doc.cases.length, count);
  assert.deepEqual(doc.cases.map(c => c.name), manifest[file], `${file}: exact ordered manifest`);
  for (const c of doc.cases) cases.push({ ...c, file });
}
assert.equal(new Set(cases.map(c => c.name)).size, 72);

function compare(c, value) {
  const actual = c.file === 'tray/cases.json' ? { tray: value.tray } : value;
  assert.deepEqual(actual, c.expected, `${c.file}/${c.name}: complete expected object`);
}

test('ArkTS host: 52 Assistant entries snapshots, 10 complete grouped trays and 10 boundary regressions', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const c of cases) {
    const value = await host.projection('entries', c.input);
    compare(c, value);
    const wrong = structuredClone(c);
    wrong.expected.tray.running.n++;
    assert.throws(() => compare(wrong, value), assert.AssertionError);
  }
  const { input } = cases[0];
  for (const bad of [{}, [], { ...input, now: 'not a date' }, { ...input, conversation: '' },
    { ...input, todos: [{}] }, { ...input, sessions: {} }, { ...input, expected: {} }]) {
    await assert.rejects(host.projection('entries', bad), /entries:/);
  }
  await assert.rejects(host.projectionJSON('not JSON'), /not valid JSON/);
  await host.end();
});

const { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } = await import('./native-core-loader.mjs');

test('NativeCore registers entries only when available, retains them across merges and falls back on failure', t => {
  t.after(resetNativeCoreProjections);
  assert.ok(!registerNativeCoreProjections().includes('coreProjectEntries'));
  assert.equal(hasCoreProjection('coreProjectEntries'), false);
  native.coreProjectEntries = hostEntries;
  assert.ok(registerNativeCoreProjections().includes('coreProjectEntries'));
  registerCoreProjections({ coreProjectSort: () => '' });
  const hook = getCoreProjections().coreProjectEntries;
  for (const c of cases) compare(c, JSON.parse(hook(JSON.stringify(c.input))));
  assert.equal(hook('{}'), '', 'a rejected snapshot is not an empty tray');
  native.coreProjectEntries = () => { throw new Error('unavailable'); };
  assert.equal(hook('{}'), '');
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectEntries'), false);
});
