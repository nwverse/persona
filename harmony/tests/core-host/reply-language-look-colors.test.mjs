import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { hostLookColors, hostReplyLanguage } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { offersReplyTranslation } = await import('../../entry/src/main/ets/core/ReplyTranslation.ts');
const { projectReplyLanguageOrFallback, projectLookColorsOrFallback } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const path = relative => fileURLToPath(new URL(`../../../${relative}`, import.meta.url));
const read = file => JSON.parse(readFileSync(path(file), 'utf8'));
const manifest = read('native/app-core/tests/reply_language_look_colors_manifest.json');
function cases(domain, count) {
  const doc = read(`spec/fixtures/${domain}/cases.json`);
  assert.equal(doc.version, 1);
  assert.equal(doc.cases.length, count);
  assert.deepEqual(doc.cases.map(row => row.name), manifest[domain]);
  assert.equal(new Set(manifest[domain]).size, count);
  assert.ok(manifest[domain].every(name => typeof name === 'string' && name.length));
  return doc.cases;
}
assert.deepEqual(Object.keys(manifest).sort(), ['look-colors', 'reply-language']);
const replies = cases('reply-language', 22);
const colors = cases('look-colors', 5).map(row => {
  const png = path(`spec/fixtures/look-colors/${row.file}`);
  const pixels = execFileSync('python3', ['-I', path('native/app-core/tests/look_colors_rgba.py'), png]);
  assert.equal(pixels.length, 16 * 16 * 4);
  // Exercise a nonzero view offset, not the underlying ArrayBuffer or a JSON array of channel values.
  const buffer = new Uint8Array(pixels.length + 2);
  buffer.set(pixels, 1);
  return { ...row, rgba: buffer.subarray(1, -1) };
});

async function replay(language, color) {
  for (const { name, input, expected } of replies) {
    const actual = await language(input);
    assert.deepEqual(actual, expected, name);
    assert.notDeepEqual(actual, { ...expected, lang: 'wrong' }, name);
    for (const [tag, offer] of Object.entries(actual.offer)) {
      assert.equal(offersReplyTranslation(actual.lang, tag), offer, `${name} ${tag}`);
    }
  }
  for (const { name, rgba, expected_seed } of colors) {
    const actual = await color(rgba);
    assert.equal(actual, expected_seed, name);
    assert.notEqual(actual, '#000000', name);
  }
}

const rejected = [null, [], ['x'], {}, { text: false }, { text: '', full_size: -1 }, { text: '', expected: {} }];
test('ArkTS host: 22/22 replies, 5/5 straight RGBA seeds and malformed frames', async t => {
  const host = startCore();
  t.after(() => host.kill());
  await replay(input => host.projection('reply_language', input), rgba => host.lookColors(rgba));
  for (const input of rejected) await assert.rejects(host.projection('reply_language', input), /reply_language:/);
  await assert.rejects(host.projectionJSON('{"kind":"reply_language","input":{"text":"","text":"x"}}'), /reply_language:/);
  for (const length of [0, 1, 2, 3, 5, 4 * 1024 * 1024 + 4]) {
    await assert.rejects(host.lookColors(new Uint8Array(length)), /look_colors:/);
  }
  assert.equal(await host.lookColors(new Uint8Array(4)), '#787878');
  await host.end();
});

test('NativeCore: optional language and RGBA hooks replay every row and fall back exactly once', async t => {
  t.after(() => {
    delete native.coreProjectReplyLanguage;
    delete native.coreProjectLookColors;
    resetNativeCoreProjections();
  });
  const input = JSON.stringify(replies[0].input);
  const pixels = colors[0].rgba;
  let fallbacks = 0;
  const pureLanguage = () => { fallbacks++; return offersReplyTranslation('zh', 'zh-Hans'); };
  const pureColor = () => { fallbacks++; return '#123456'; };
  function expectBothFallbacks() {
    const before = fallbacks;
    assert.equal(projectReplyLanguageOrFallback(input, json => JSON.parse(json)?.offer?.['zh-Hans'], pureLanguage), false);
    assert.equal(projectLookColorsOrFallback(pixels, pureColor), '#123456');
    assert.equal(fallbacks, before + 2);
  }
  registerNativeCoreProjections();
  expectBothFallbacks();
  for (const [missing, present, binding] of [
    ['coreProjectLookColors', 'coreProjectReplyLanguage', hostReplyLanguage],
    ['coreProjectReplyLanguage', 'coreProjectLookColors', hostLookColors],
  ]) {
    resetNativeCoreProjections();
    Object.defineProperty(native, missing, { configurable: true, get() { throw new Error('older library'); } });
    native[present] = binding;
    const names = registerNativeCoreProjections();
    assert.ok(names.includes(present) && !names.includes(missing));
    assert.ok(hasCoreProjection(present) && !hasCoreProjection(missing));
    delete native[missing];
  }
  native.coreProjectReplyLanguage = hostReplyLanguage;
  native.coreProjectLookColors = hostLookColors;
  registerNativeCoreProjections();
  registerCoreProjections({ coreProjectSort: () => '' }); // retain both on partial updates
  const hooks = getCoreProjections();
  await replay(request => projectReplyLanguageOrFallback(JSON.stringify(request), JSON.parse, pureLanguage),
    rgba => projectLookColorsOrFallback(rgba, pureColor));
  assert.equal(fallbacks, 2, 'a null language and a gray seed must survive without fallback');
  for (const bad of rejected) assert.equal(hooks.coreProjectReplyLanguage(JSON.stringify(bad)), '');
  assert.equal(hooks.coreProjectReplyLanguage('{"text":"a","text":"b"}'), '');
  assert.equal(hooks.coreProjectLookColors(new Uint8Array(3)), '');
  for (const fail of [() => { throw new Error('unavailable'); }, () => '', () => '{', () => '{}', () => '"#abcdef"']) {
    native.coreProjectReplyLanguage = fail;
    native.coreProjectLookColors = fail;
    expectBothFallbacks();
  }
  let calls = 0;
  assert.throws(() => projectLookColorsOrFallback(pixels, () => { calls++; throw new Error('reader'); }), /reader/);
  assert.equal(calls, 1);
  resetNativeCoreProjections();
  assert.ok(!hasCoreProjection('coreProjectLookColors') && !hasCoreProjection('coreProjectReplyLanguage'));
  expectBothFallbacks();
});
