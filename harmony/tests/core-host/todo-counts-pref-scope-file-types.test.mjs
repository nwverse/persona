import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostTodoCounts, hostPrefScope, hostFileTypesExt, hostFileTypes } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { TodoHubCounts, TodoHubRow } = await import('../../entry/src/main/ets/models/TodoHubView.ets');
const { projectTodoCountsOrFallback, projectPrefScopeOrFallback, projectFileTypesExtOrFallback,
  projectFileTypesOrFallback } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const bytes = path => readFileSync(new URL(`../../../${path}`, import.meta.url));
const manifest = JSON.parse(bytes('native/app-core/tests/todo_counts_pref_scope_file_types_manifest.json'));
assert.deepEqual(Object.keys(manifest).sort(), ['file-types', 'pref-scope', 'todo-counts']);
function cases(domain, file, count) {
  const doc = JSON.parse(bytes(`spec/fixtures/${domain}/${file}`));
  assert.equal(doc.version, 1);
  assert.equal(doc.cases.length, count);
  assert.deepEqual(doc.cases.map(row => row.name), manifest[domain]);
  assert.equal(new Set(manifest[domain]).size, count);
  assert.ok(manifest[domain].every(n => typeof n === 'string' && n.length > 0));
  return doc.cases;
}
const todos = cases('todo-counts', 'todo_counts.json', 11);
const preferences = cases('pref-scope', 'cases.json', 9);
assert.deepEqual(manifest['file-types'], ['typescript.ts', 'segment.ts']);

// Use only the placement of each ID, as in TodoCountsFallbackTests.filed. Do not pass ranks or totals to Rust.
function filed({ input, expected }) {
  const sections = new Map();
  for (const [section, ids] of Object.entries(expected.order ?? {})) {
    for (const [rank, id] of ids.entries()) {
      assert.ok(!sections.has(id));
      const view = TodoHubRow.read({ view: { section, rank, phase: section === 'just_finished' ? 'ready' : section } });
      assert.equal(view.section, section);
      sections.set(id, view.section);
    }
  }
  const rows = input.todos.map(({ id, part_of, quiet, project, done_at, ask, supervision, delivery }) => {
    const section = sections.get(id);
    assert.ok(sections.delete(id));
    const held = ask?.outcome === 'decide' && ask.for_briefing === true;
    return { id, part_of, quiet, project, section, closed: done_at != null && ['just_finished', 'done'].includes(section),
      reason: held ? 'can_wait' : ask ? 'owner_decides' : 'rest', for_briefing: ask?.for_briefing,
      ask_present: done_at == null && !!ask?.asked_at, supervision_needs_user: supervision?.state === 'needs_user',
      delivery_owner: delivery?.unblock === 'user' && ['pr', 'merged', 'off'].includes(delivery.state), independent_ask: false };
  });
  assert.equal(sections.size, 0);
  return { rows, projects: input.projects };
}

async function replay(count, scope, ext, probe) {
  for (const example of todos) {
    const { expected, name } = example;
    const actual = await count(filed(example));
    assert.deepEqual(actual, expected.places, name);
    assert.deepEqual(actual.counts, expected.counts, name);
    const read = TodoHubCounts.read(actual);
    assert.deepEqual(Object.fromEntries(read.sections), expected.counts.sections, name);
    assert.equal(read.choiceCount('needs_you'), expected.counts.needs_you, name);
    assert.equal(read.choiceCount('in_progress'), expected.counts.in_progress, name);
  }
  const step = { id: 's', part_of: 'p', project: 'same', section: 'needs_you', closed: false, quiet: false };
  const held = { ...step, id: 'p', part_of: undefined, reason: 'can_wait', ask_present: true, for_briefing: true };
  const rows = [{ ...step, project: 'child' }, held];
  const carrier = await count({ rows });
  assert.equal(carrier.counts.needs_you, 1);
  assert.equal(carrier.counts.sections.needs_you, 1);
  assert.deepEqual(carrier.places.map(p => [p.id, p.needs_you]),
    [['all', 1], ['today', 0], ['upcoming', 0], ['project:same', 1]]);
  assert.equal((await count({ rows, reader: 'apple_fallback' })).counts.needs_you, 0);
  const merged = await count({ managers: [
    { manager: 'z', rows: [{ ...step, id: 'p', quiet: true }, step, { ...step, id: 'todo_od_a' }] },
    { manager: 'a', rows: [step] },
  ] });
  assert.deepEqual(merged.places.map(p => [p.id, p.manager, p.needs_you]), [
    ['all', undefined, 2], ['today', undefined, 0], ['upcoming', undefined, 0], ['project:same', 'z', 1], ['project:same', 'a', 1],
  ]);
  assert.equal(TodoHubCounts.read(merged).sections.get('needs_you'), 3);
  for (const { name, input, expected, expected_drift } of preferences) {
    assert.deepEqual(await scope(input), expected, name);
    const list = { enabled: input.enabled, preferences: [input.preference] };
    assert.deepEqual(await scope({ ...list, operation: 'resolve_all' }), { items: [expected] }, name);
    const { account_value, device_value } = input.preference;
    assert.deepEqual(await scope({ ...list, operation: 'drift' }),
      { items: expected_drift ? [{ ...expected, account_value, device_value }] : [] }, name);
  }
  for (const [i, file] of manifest['file-types'].entries()) {
    const input = bytes(`spec/fixtures/file-types/${file}`);
    assert.ok(input.length >= 576);
    const view = new Uint8Array(input.length + 2);
    view.set(input, 1);
    for (const n of [512, 576, input.length]) {
      assert.equal(await probe(view.subarray(1, n + 1)), i === 0 ? 'text/typescript' : 'video/mp2t', file);
    }
  }
  for (const [i, extension] of ['.ts', '.mts', '.cts', '.m2ts', '.tsx', '.TS', 'x.ts', 'ts'].entries()) {
    assert.equal(await ext({ ext: extension }), i < 3);
  }
  assert.equal(await probe(new Uint8Array()), 'text/typescript');
  assert.equal(await probe(Uint8Array.of(0xf4, 0x8f)), 'text/typescript');
  assert.equal(await probe(Uint8Array.of(0xf4, 0x90)), '');
  const m2ts = new Uint8Array(197);
  m2ts[4] = m2ts[196] = 0x47;
  assert.equal(await probe(m2ts), 'video/mp2t');
  assert.equal(await probe(m2ts.subarray(0, 196)), '');
}

const bad = [
  ['todo_counts', '{"rows":[],"rows":[]}'], ['todo_counts', '{"rows":[],"expected":{}}'],
  ['todo_counts', '{"rows":[{"id":"x","section":"future","closed":false,"quiet":false}]}'],
  ['pref_scope', '{"preference":{"key":"unknown"}}'], ['pref_scope', '{"operation":"drift","preferences":[[]]}'],
  ['pref_scope', '{"operation":"resolve_all","preferences":[{"key":"device.theme"},{"key":"device.theme"}]}'],
  ['file_types_ext', '{"ext":false}'], ['file_types_ext', '{"ext":".ts","ext":".cts"}'],
];

test('ArkTS host: all 11 filed lists, 9 preference cases and 2 byte fixtures, including refusal frames', async t => {
  const host = startCore();
  t.after(() => host.kill());
  const project = kind => input => host.projection(kind, input);
  await replay(project('todo_counts'), project('pref_scope'), project('file_types_ext'), head => host.fileTypes(head));
  for (const [kind, raw] of bad) {
    await assert.rejects(host.projectionJSON(`{"kind":"${kind}","input":${raw}}`), new RegExp(`^.*${kind.replace('_ext', '')}:`));
  }
  await assert.rejects(host.fileTypes(new Uint8Array(65537)), /file_types:/);
  assert.equal(await host.fileTypes(Uint8Array.of(0)), '');
  await host.end();
});

test('NativeCore: independently optional replays, preserved across partial updates, with one pure-TS fallback', async t => {
  const bindings = { coreProjectTodoCounts: hostTodoCounts, coreProjectPrefScope: hostPrefScope,
    coreProjectFileTypesExt: hostFileTypesExt, coreProjectFileTypes: hostFileTypes };
  const names = Object.keys(bindings);
  t.after(() => {
    for (const name of names) delete native[name];
    resetNativeCoreProjections();
  });
  let fallbacks = 0;
  const counts = () => { fallbacks++; return TodoHubCounts.read(todos[1].expected).needsYou; };
  const device = () => { fallbacks++; return preferences[7].input.preference.device_value; };
  const noMatch = () => { fallbacks++; return false; };
  const sniff = () => { fallbacks++; return 'other'; };
  function expectFallback() {
    const before = fallbacks;
    assert.equal(projectTodoCountsOrFallback('{}', s => JSON.parse(s)?.counts?.needs_you, counts), 1);
    assert.equal(projectPrefScopeOrFallback('{}', s => JSON.parse(s)?.effective_value, device), 'dark');
    assert.equal(projectFileTypesExtOrFallback('{}', noMatch), false);
    assert.equal(projectFileTypesOrFallback(new Uint8Array(), sniff), 'other');
    assert.equal(fallbacks, before + 4);
  }
  registerNativeCoreProjections();
  expectFallback();
  for (const missing of names) {
    resetNativeCoreProjections();
    Object.assign(native, bindings);
    Object.defineProperty(native, missing, { configurable: true, get() { throw new Error('old library'); } });
    const registered = registerNativeCoreProjections();
    for (const name of names) {
      assert.equal(registered.includes(name), name !== missing);
      assert.equal(hasCoreProjection(name), name !== missing);
    }
    delete native[missing];
  }
  Object.assign(native, bindings);
  registerNativeCoreProjections();
  registerCoreProjections({ coreProjectSort: () => '' });
  await replay(input => projectTodoCountsOrFallback(JSON.stringify(input), JSON.parse, counts),
    input => projectPrefScopeOrFallback(JSON.stringify(input), JSON.parse, device),
    input => projectFileTypesExtOrFallback(JSON.stringify(input), noMatch), head => projectFileTypesOrFallback(head, sniff));
  assert.equal(fallbacks, 4, 'false, empty MIME, empty lists and no value must not call fallbacks');
  const hooks = getCoreProjections();
  const byKind = { todo_counts: hooks.coreProjectTodoCounts, pref_scope: hooks.coreProjectPrefScope, file_types_ext: hooks.coreProjectFileTypesExt };
  for (const [kind, raw] of bad) assert.equal(byKind[kind](raw), '');
  assert.equal(hooks.coreProjectFileTypes(new Uint8Array(65537)), '');
  for (const fail of [() => { throw new Error('call failed'); }, () => '', () => '{', () => '{}', () => '"unrecognized"']) {
    for (const name of names) native[name] = fail;
    expectFallback();
  }
  let calls = 0;
  assert.throws(() => projectFileTypesOrFallback(new Uint8Array(), () => { calls++; throw new Error('reader'); }), /reader/);
  assert.equal(calls, 1);
  resetNativeCoreProjections();
  assert.ok(names.every(name => !hasCoreProjection(name)));
  expectFallback();
});
