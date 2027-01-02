// Real Rust through the projection command and the ArkTS registry. The helper substitutes for the device NAPI module.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostEntries } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';

const root = new URL('../../../spec/fixtures/entries/', import.meta.url);
const read = file => JSON.parse(readFileSync(new URL(file, root), 'utf8'));
const manifest = JSON.parse(readFileSync(new URL('../../../native/app-core/tests/entries_manifest.json', import.meta.url), 'utf8'));
assert.deepEqual(Object.keys(manifest).sort(), ['cases.json', 'tray/cases.json']);
const cases = [];
for (const [file, count] of [['cases.json', 64], ['tray/cases.json', 13]]) {
  const doc = read(file);
  assert.equal(doc.version, 1);
  assert.equal(doc.cases.length, count);
  assert.deepEqual(doc.cases.map(c => c.name), manifest[file], `${file}: exact ordered manifest`);
  for (const c of doc.cases) cases.push({ ...c, file });
}
assert.equal(new Set(cases.map(c => c.name)).size, 77);

function compare(c, value) {
  const actual = c.file === 'cases.json' ? value : { tray: value.tray };
  assert.deepEqual(actual, c.expected, `${c.file}/${c.name}: complete expected object`);
}

test('ArkTS host: 64 Assistant entries snapshots and 13 complete grouped trays', async t => {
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
    { ...input, todos: [{}] }, { ...input, sessions: {} }, { ...input, expected: {} },
    { ...input, excluded_cross_chat_spaces: 'local' }]) {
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
