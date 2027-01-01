// The Rust helper replaces the device module. Exercise the actual ArkTS hook registration too.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostChatSearch } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const { version, cases } = read('spec/fixtures/chat-search/cases.json');
const manifest = read('native/app-core/tests/chat_search_manifest.json');
assert.equal(version, 1);
assert.equal(cases.length, 20);
assert.equal(new Set(manifest).size, 20);
assert.deepEqual(cases.map(c => c.name), manifest, 'exact ordered chat search manifest');

const empty = { id: 'm', seq: 1, kind: 'image', role: 'user' };
const tool = { ...empty, kind: 'tool_use', role: 'assistant', tool_input: { z: 'first', a: [false, 'last'] } };
const ordered = { fields: [['tool_input', 'first\nlast']], index: null };

function compare({ name, fields, index }, actual) {
  assert.deepEqual(actual, { fields, index }, `${name}: ordered fields and nullable index`);
}

test('ArkTS host: chat search 20/20, wire-order tool values and malformed items', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const c of cases) {
    const actual = await host.projection('chat_search', c.item);
    compare(c, actual);
    assert.throws(() => compare({ ...c, index: 'wrong' }, actual), assert.AssertionError);
    assert.throws(() => compare({ ...c, fields: [] }, actual), assert.AssertionError);
  }
  assert.deepEqual(await host.projection('chat_search', tool), ordered);
  assert.deepEqual(await host.projection('chat_search', { ...empty, kind: 'text', text: 'raw', injected: { kind: 'notice' } }),
    { fields: [], index: null });
  assert.deepEqual(await host.projection('chat_search', { ...empty, kind: 'notice', task: { kind: 'shell', status: 'done' } }),
    { fields: [['event', 'done']], index: null });
  for (const bad of [{}, [], null, cases[0], { ...empty, id: '' }, { ...empty, seq: '1' },
    { ...empty, text: 7 }, { ...empty, injected: ['system', 'line', null] }, { ...empty, task: false }]) {
    await assert.rejects(host.projection('chat_search', bad), /chat_search:/);
  }
  await assert.rejects(host.projectionJSON('not JSON'), /not valid JSON/);
  await host.end();
});

test('NativeCore: optional chat search replays 20/20 and distinguishes refusal from no fields', t => {
  t.after(() => {
    delete native.coreProjectChatSearch;
    resetNativeCoreProjections();
  });
  assert.ok(!registerNativeCoreProjections().includes('coreProjectChatSearch'));
  assert.equal(hasCoreProjection('coreProjectChatSearch'), false);
  native.coreProjectChatSearch = hostChatSearch;
  assert.ok(registerNativeCoreProjections().includes('coreProjectChatSearch'));
  registerCoreProjections({ coreProjectSort: () => '' });
  const hook = getCoreProjections().coreProjectChatSearch;
  for (const c of cases) compare(c, JSON.parse(hook(JSON.stringify(c.item))));
  assert.deepEqual(JSON.parse(hook(JSON.stringify(tool))), ordered);
  assert.deepEqual(JSON.parse(hook(JSON.stringify(empty))), { fields: [], index: null });
  const prompt = { ...empty, kind: 'text', text: '<persona-answer-again />\nask again' };
  assert.deepEqual(JSON.parse(hook(JSON.stringify(prompt))), { fields: [], index: null });
  const notice = { ...empty, kind: 'text', text: '<persona-untrusted-inbox-event>\nnotice' };
  assert.deepEqual(JSON.parse(hook(JSON.stringify(notice))), { fields: [['text', notice.text]], index: null });
  assert.deepEqual(JSON.parse(hook(JSON.stringify({ ...notice, client_msg_id: 'app' }))),
    { fields: [['text', notice.text]], index: notice.text });
  assert.equal(hook('{}'), '');
  native.coreProjectChatSearch = () => { throw new Error('unavailable'); };
  assert.equal(hook(JSON.stringify(empty)), '');
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectChatSearch'), false);
});
