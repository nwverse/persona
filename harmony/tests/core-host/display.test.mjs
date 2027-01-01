// Host helper in place of the NAPI module, both directly and through the real optional registry.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostModelNames, hostFileKinds } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectModelNamesOrFallback, projectFileKindsOrFallback } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { modelCompactDisplayName, modelDisplayName, modelContextSize, sameModelId } = await import('../../entry/src/main/ets/core/ModelDisplay.ts');
const read = path => JSON.parse(readFileSync(new URL(`../../../spec/fixtures/${path}`, import.meta.url), 'utf8'));
const models = read('model-names/names.json');
const files = read('file-kinds/kinds.json');
assert.deepEqual([models.version, models.display.length, models.same.length, models.compact.length], [1, 56, 31, 77]);
assert.deepEqual([files.version, files.kinds.length, files.other.length], [1, 14, 10]);
const modelCases = [
  ...models.display.map(([id, name, context]) => [{ operation: 'display', id }, { name, context }]),
  ...models.same.map(([picked, answered, same]) => [{ operation: 'same', picked, answered }, same]),
  ...models.compact.map(([input, short]) => [{ operation: 'compact', input }, short]),
];
const fileCases = [
  ...files.kinds.flatMap(({ kind, color, extensions }) => extensions.flatMap(ext => [
    [{ name: `a.${ext}` }, { kind, color }], [{ name: `/work/Notes 2.${ext.toUpperCase()}` }, { kind, color }],
  ])),
  ...files.other.map(name => [{ name }, { kind: 'other', color: null }]),
];
const suites = [
  { domain: 'model_names', key: 'coreProjectModelNames', project: projectModelNamesOrFallback, binding: hostModelNames,
    cases: modelCases, count: 164, invalid: [['display', 'x'], { operation: 'future' }, { operation: 'display', id: 1 },
      { operation: 'same', picked: '' }, { operation: 'compact', input: '', expected: '' }] },
  { domain: 'file_kinds', key: 'coreProjectFileKinds', project: projectFileKindsOrFallback, binding: hostFileKinds,
    cases: fileCases, count: 426, invalid: [['a.rs'], { name: null }, { name: 'server.key', kind: 'code' }] },
];

for (const { domain, key, project, binding, cases, count, invalid } of suites) {
  test(`ArkTS: ${count} complete ${domain} results through the helper and the registered hook`, async t => {
    const host = startCore();
    t.after(() => {
      host.kill();
      delete native[key];
      resetNativeCoreProjections();
    });
    assert.equal(cases.length, count);
    assert.equal(new Set(cases.map(([input]) => JSON.stringify(input))).size, count);
    assert.ok(!registerNativeCoreProjections().includes(key));
    native[key] = binding;
    assert.ok(registerNativeCoreProjections().includes(key));
    registerCoreProjections({ coreProjectSort: () => '' });
    assert.equal(hasCoreProjection(key), true);
    for (const [input, expected] of cases) {
      const raw = JSON.stringify(input);
      assert.deepEqual(await host.projection(domain, input), expected, raw);
      assert.deepEqual(project(raw, JSON.parse, () => assert.fail(`unexpected fallback: ${raw}`)), expected, raw);
    }
    for (const bad of [null, {}, [], ...invalid]) {
      await assert.rejects(host.projection(domain, bad), new RegExp(domain + ':'));
      assert.equal(getCoreProjections()[key](JSON.stringify(bad)), '');
    }
    const duplicate = domain === 'file_kinds' ? '"name":"a","name":"b"' : '"operation":"display","id":"a","id":"b"';
    await assert.rejects(host.projectionJSON(`{"kind":"${domain}","input":{${duplicate}}}`), new RegExp(domain + ':'));
    assert.equal(getCoreProjections()[key](`{${duplicate}}`), '', 'the registered hook must preserve duplicate fields');
    const raw = JSON.stringify(cases[0][0]);
    await assert.rejects(host.projectionJSON(`{"kind":"unknown","kind":"${domain}","input":${raw}}`), new RegExp(domain + ':'));
    await assert.rejects(host.projectionJSON(`{"kind":"${domain}","input":{},"input":${raw}}`), new RegExp(domain + ':'));
    await host.end();
  });

  test(`probing a missing ${domain} symbol cannot suppress other native hooks`, t => {
    const other = suites.find(suite => suite.key !== key);
    t.after(() => {
      delete native[key];
      delete native[other.key];
      delete native.coreProjectInbox;
      resetNativeCoreProjections();
    });
    Object.defineProperty(native, key, { configurable: true, get() { throw new Error('older module'); } });
    native[other.key] = other.binding;
    native.coreProjectInbox = () => 'available';
    const bound = registerNativeCoreProjections();
    assert.ok(!bound.includes(key));
    assert.ok(bound.includes(other.key));
    assert.equal(getCoreProjections().coreProjectInbox(''), 'available');
    const [input, expected] = other.cases[0];
    assert.deepEqual(other.project(JSON.stringify(input), JSON.parse, () => assert.fail('lost hook')), expected);
  });

  test(`${domain} retains the caller's pure TypeScript reader on absence, rejection, exception and reset`, t => {
    t.after(() => {
      delete native[key];
      resetNativeCoreProjections();
    });
    const [input, expected] = domain === 'model_names' ? modelCases[0] : fileCases.find(([v]) => v.name === 'server.key');
    const raw = JSON.stringify(input);
    let calls = 0;
    const fallback = () => {
      calls++;
      return domain === 'model_names' ? { name: modelDisplayName(input.id), context: modelContextSize(input.id) }
        : { kind: 'other', color: null };
    };
    const read = () => project(raw, text => {
      const result = JSON.parse(text);
      return (domain === 'model_names' ? result.name : result.kind) ? result : undefined;
    }, fallback);
    assert.deepEqual(read(), expected);
    native[key] = () => { throw new Error('missing library'); };
    registerNativeCoreProjections();
    assert.equal(getCoreProjections()[key](raw), '');
    assert.deepEqual(read(), expected);
    for (const invalid of ['', 'bad JSON', '{}']) {
      native[key] = () => invalid;
      assert.deepEqual(read(), expected);
    }
    resetNativeCoreProjections();
    assert.equal(hasCoreProjection(key), false);
    assert.deepEqual(read(), expected);
    assert.equal(calls, 6);
  });
}

test('without the native model reader all 164 cases use the existing pure TypeScript formatter', () => {
  assert.equal(hasCoreProjection('coreProjectModelNames'), false);
  for (const [input, expected] of modelCases) {
    const result = projectModelNamesOrFallback(JSON.stringify(input), JSON.parse, () => {
      switch (input.operation) {
        case 'display': return { name: modelDisplayName(input.id), context: modelContextSize(input.id) };
        case 'same': return sameModelId(input.picked, input.answered);
        case 'compact': return modelCompactDisplayName(input.input);
      }
    });
    assert.deepEqual(result, expected);
  }
});
