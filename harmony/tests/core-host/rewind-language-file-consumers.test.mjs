import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { hostFileTypes, hostFileTypesExt, hostReplyLanguage, hostRewindEdit } from '../agent-view-core.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, registerCoreProjections, resetNativeCoreProjections } from './native-core-loader.mjs';

const { clearCoreProjectionCaches } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { evaluateRewindEligibility, projectBranchView } = await import('../../entry/src/main/ets/core/RewindEdit.ts');
const { evaluateRewindPoint } = await import('../../entry/src/main/ets/core/RewindPoints.ts');
const { offersReplyTranslation, translationLanguageFamily } = await import('../../entry/src/main/ets/core/ReplyTranslation.ts');
const { detectRichFileKind } = await import('../../entry/src/main/ets/core/RichFileTypes.ts');
const { decodeArchivePreviewText } = await import('../../entry/src/main/ets/core/FileArchive.ts');
const { bindRewindEditCore, projectedEdit, projectedRewindPoint } = await import('../../entry/src/main/ets/core/RewindEditProjection.ts');
const { projectedBranchView } = await import('../../entry/src/main/ets/core/BranchViewProjection.ts');
const { bindReplyLanguageCore, projectedReplyOffer } = await import('../../entry/src/main/ets/core/ReplyLanguageProjection.ts');
const { bindFileTypesCore, projectedBinaryHead, projectedScriptPreview } = await import('../../entry/src/main/ets/core/FileTypesProjection.ts');
const { harmonyRewindEdit } = await import('../support/rewind-edit.mjs');
const fixtures = path => JSON.parse(readFileSync(new URL(`../../../spec/fixtures/${path}.json`, import.meta.url))).cases;
const views = fixtures('rewind-edit/branch_view');
const history = views[7].input;
const replies = fixtures('reply-language/cases');
const english = replies.find(row => row.name === 'english').input.text;
const s = { sessionId: 's', assistant: false, agent: 'terminal', sourceKind: null, isSubagent: false, guest: false,
  archived: false, readOnly: false, state: 'idle', starting: false, pendingInteractions: 0, hasQueuedMessages: false,
  hasPendingInput: false, switching: false, localSending: false, capabilities: { send: true, rewind: true, rewindAnyPoint: true } };
const it = { id: 'u', role: 'user', kind: 'text', text: 'question', hasImages: false, imageOnly: false, queued: false,
  wake: false, from: '', injected: false, sourceKind: '', beforeCompact: false, retiredSegment: false, withdrawn: false };
const edit = () => evaluateRewindEligibility('full', s, it);
const point = () => evaluateRewindPoint('full', s, it, true);
const bytes = new TextEncoder().encode('const v = 1;');
const readers = [edit, point, () => projectBranchView(history), () => offersReplyTranslation('en-US', 'en', english),
  () => detectRichFileKind('notes.MTS', 'text/plain'), () => decodeArchivePreviewText(bytes)];
const readAll = () => readers.map(read => read());
const functions = { coreProjectRewindEdit: hostRewindEdit, coreProjectReplyLanguage: hostReplyLanguage,
  coreProjectFileTypesExt: hostFileTypesExt, coreProjectFileTypes: hostFileTypes };
const drain = () => new Promise(resolve => setImmediate(resolve));

function reset() {
  for (const name of Object.keys(functions)) delete native[name];
  resetNativeCoreProjections();
}

function bind(apply) {
  bindRewindEditCore(input => apply(hostRewindEdit, input));
  bindReplyLanguageCore(input => apply(hostReplyLanguage, input));
  bindFileTypesCore(input => apply(hostFileTypesExt, input), head => apply(hostFileTypes, head));
}

// The public readers must first return the local result. Prove that an exact repeat actually
// decodes the accepted result rather than simply re-running the same local implementation.
function hotReaders(skipped) {
  const fail = () => { throw Error('unexpected local evaluation'); };
  return [() => projectedEdit('full', s, it, fail), () => projectedRewindPoint('full', s, it, true, fail),
    () => projectedBranchView(history, fail), () => projectedReplyOffer('en-US', 'en', english, translationLanguageFamily, fail),
    () => projectedScriptPreview('notes.MTS', 'text/plain', false, fail, () => 'text', fail),
    () => projectedBinaryHead(bytes, (_, start, end) => { skipped.push([start, end]); return false; })];
}

function verifyHot(before) {
  const skipped = [];
  assert.deepEqual(hotReaders(skipped).map(read => read()), [...before.slice(0, 5), false]);
  assert.deepEqual(skipped, [[bytes.length, bytes.length]]);
  assert.deepEqual(readAll(), before);
}

test('real callers pass only strings or an owned byte view to the registered task pool and reuse every decision', async t => {
  reset();
  t.after(reset);
  const before = readAll();
  const tasks = [], calls = [];
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', task => { tasks.push(task); return execute(task); });
  for (const [name, project] of Object.entries(functions)) native[name] = input => { calls.push(name); return project(input); };
  assert.deepEqual(registerNativeCoreProjections().sort(), Object.keys(functions).sort());
  for (let i = 0; i < 20; i++) assert.deepEqual(readAll(), before);
  assert.deepEqual(calls, []);
  assert.deepEqual(tasks.map(task => task.fn.name), ['projectRewindEdit', 'projectRewindEdit', 'projectRewindEdit',
    'projectReplyLanguage', 'projectFileTypesExt', 'projectFileTypes']);
  assert.ok(tasks.every(task => task.args.length === 1));
  const [eligibility, any, view, language, suffix] = tasks.slice(0, 5).map(task => JSON.parse(task.args[0]));
  assert.equal(eligibility.operation, 'eligibility');
  assert.equal(eligibility.input.item.text, undefined);
  assert.equal(any.operation, 'rewind_points');
  assert.equal(any.input.session.can_fork, true);
  assert.equal(any.input.item.text, it.text);
  assert.equal(view.operation, 'branch_view');
  assert.doesNotMatch(JSON.stringify(view), /"(?:text|preview|title|body)"/);
  assert.deepEqual(language, { text: english });
  assert.deepEqual(suffix, { ext: '.mts' });
  assert.deepEqual(tasks[5].args[0], bytes);
  assert.notEqual(tasks[5].args[0].buffer, bytes.buffer);
  await drain();
  assert.equal(calls.length, 6);
  verifyHot(before);
  const [a, b, c] = readAll();
  a.canRewind = b.canRewind = false;
  c.visible_items.length = 0;
  c.visible_feed_ids[0] = 'edited';
  c.banner.total = 99;
  verifyHot(before);
  for (const clear of [clearCoreProjectionCaches, () => registerCoreProjections({ coreProjectSort: () => '' })]) {
    const length = tasks.length;
    clear();
    assert.deepEqual(readAll(), before);
    assert.equal(tasks.length, length + 6);
    await drain();
    verifyHot(before);
  }
  resetNativeCoreProjections();
  assert.deepEqual(readAll(), before);
  assert.equal(tasks.length, 18);
});

test('clearing, reset and rebinding discard late answers without releasing a newer flight in any slot', async t => {
  reset();
  t.after(reset);
  const before = readAll();
  for (const action of ['clear', 'reset', 'bind']) {
    const pending = [];
    const attach = () => bind((project, raw) => new Promise(resolve => pending.push(() => resolve(project(raw)))));
    attach();
    for (let i = 0; i < 20; i++) assert.deepEqual(readAll(), before);
    assert.equal(pending.length, 6);
    const stale = pending.splice(0);
    if (action === 'clear') clearCoreProjectionCaches();
    if (action === 'reset') {
      resetNativeCoreProjections();
      assert.deepEqual(readAll(), before);
      assert.equal(pending.length, 0);
    }
    if (action !== 'clear') attach();
    assert.deepEqual(readAll(), before);
    for (const finish of stale) finish();
    await drain();
    const scans = [];
    const probes = hotReaders(scans);
    for (const probe of probes.slice(0, 5)) assert.throws(probe, /unexpected local/);
    assert.equal(probes[5](), false);
    assert.deepEqual(scans, [[0, bytes.length], [bytes.length, bytes.length]]);
    assert.deepEqual(readAll(), before);
    evaluateRewindEligibility('full', { ...s, archived: true }, it);
    evaluateRewindPoint('full', s, it, false);
    projectBranchView(views[0].input);
    offersReplyTranslation('en', 'zh', english);
    detectRichFileKind('other.cts');
    decodeArchivePreviewText(Uint8Array.of(1));
    assert.equal(pending.length, 6);
    for (const finish of pending.splice(0)) finish();
    await drain();
    verifyHot(before);
    assert.equal(pending.length, 0);
  }
});

test('unavailable symbols, throws, rejections and malformed or disagreeing results remain pure TS', async t => {
  reset();
  t.after(reset);
  const before = readAll();
  for (const name of Object.keys(functions)) for (const mode of ['absent', 'lookup', 'call']) {
    reset();
    Object.assign(native, functions);
    if (mode === 'absent') delete native[name];
    if (mode === 'lookup') Object.defineProperty(native, name, { configurable: true, get() { throw Error('lookup'); } });
    if (mode === 'call') native[name] = () => { throw Error('call'); };
    const names = registerNativeCoreProjections();
    assert.deepEqual(names.sort(), Object.keys(functions).filter(n => n !== name || mode === 'call').sort());
    assert.deepEqual(readAll(), before);
    await drain();
    assert.deepEqual(readAll(), before);
    await drain();
  }
  reset();
  const wrongEdit = { ...fixtures('rewind-edit/eligibility')[0].expected, can_rewind: false };
  const wrongView = { ...views[7].expected, composer_read_only: false };
  for (const bad of [undefined, null, false, 1, '', '{', '{}', 'null', 'x'.repeat(65537), 'throw', 'reject', 'false', '""',
    '"video/mp2t"', '{"lang":"en","offer":{"en":false,"ja":true,"zh-Hans":false}}',
    '{"lang":"ja","lang":"en","offer":{"en":false,"ja":true,"zh-Hans":true}}',
    JSON.stringify(wrongEdit), JSON.stringify(wrongView), JSON.stringify({ ...views[7].expected, visible_feed_ids: [] }),
    '{"can_rewind":true,"needs_stop":true,"block_reason":null,"alternative":null,"restores_text":true}']) {
    let calls = 0;
    bind(() => {
      calls++;
      if (bad === 'throw') throw Error('native');
      return bad === 'reject' ? Promise.reject(Error('task')) : Promise.resolve(bad);
    });
    assert.deepEqual(readAll(), before);
    await drain();
    assert.deepEqual(readAll(), before);
    assert.equal(calls, 12);
    await drain();
  }
  Object.assign(native, functions);
  registerNativeCoreProjections();
  t.mock.method(taskpool, 'execute', () => { throw Error('refused'); });
  assert.deepEqual(readAll(), before);
  await drain();
  assert.deepEqual(readAll(), before);
});

test('branch hits use current rows, feed and partial marker; IDs, anchors and current versions are inputs', async t => {
  reset();
  t.after(reset);
  const expected = projectBranchView(history);
  let calls = 0;
  bindRewindEditCore(async input => { calls++; return hostRewindEdit(input); });
  assert.deepEqual(projectBranchView(history), expected);
  await drain();
  const other = structuredClone(history);
  const payload = other.branch_payloads[other.selected_branch.branch_id];
  payload.partial = true;
  payload.items[0].text = 'new';
  other.active_feed[0].title = 'new';
  const result = projectBranchView(other);
  assert.equal(calls, 1);
  assert.equal(result.visible_feed[0], other.active_feed[0]);
  assert.equal(result.visible_feed[1], payload.feed[0]);
  assert.equal(result.visible_items[0], other.active_items[0]);
  assert.equal(result.visible_items[2], payload.items[0]);
  assert.equal(result.partial, true);
  other.active_items[2].branch_group.versions[0].current = true;
  assert.equal(projectBranchView(other).banner.return_version_index, 1);
  await drain();
  assert.equal(projectBranchView(other).banner.return_version_index, 1);
  assert.equal(calls, 3, 'native uses current_index rather than an inconsistent current marker');
  await drain();
  other.active_feed[0].after_item_id = 'missing';
  assert.deepEqual(projectBranchView(other).visible_feed_ids, ['feed_old']);
  assert.equal(calls, 4);
  await drain();
  const ambiguous = structuredClone(history);
  ambiguous.active_feed.push({ ...ambiguous.active_feed[0] });
  assert.equal(projectBranchView(ambiguous).visible_feed[0], ambiguous.active_feed[0]);
  const many = { ...history, active_items: Array.from({ length: 129 }, (_, i) => ({ id: String(i) })) };
  assert.equal(projectBranchView(many).viewing_history, true);
  assert.equal(calls, 4);
});

test('binary probes own the selected 576 bytes; late NULs and unknown MIME still use the archive policy', async t => {
  reset();
  t.after(reset);
  const pending = [];
  bindFileTypesCore(undefined, head => new Promise(resolve => pending.push({ head, resolve })));
  const source = new Uint8Array(1024).fill(65);
  const view = source.subarray(11, 900);
  assert.equal(decodeArchivePreviewText(view).ok, true);
  const first = pending.shift();
  assert.equal(first.head.byteOffset, 0);
  assert.equal(first.head.buffer.byteLength, 576);
  view[0] = 0;
  assert.equal(first.head[0], 65);
  first.resolve(hostFileTypes(first.head));
  await drain();
  view[0] = 65;
  view[700] = 0;
  assert.equal(decodeArchivePreviewText(view).binary, true);
  assert.equal(pending.length, 0);
  const ts = new Uint8Array(576);
  for (const n of [4, 196, 388]) ts[n] = 0x47;
  assert.equal(decodeArchivePreviewText(ts.buffer).binary, true);
  const second = pending.shift();
  second.resolve(hostFileTypes(second.head));
  await drain();
  assert.equal(projectedBinaryHead(ts, () => { throw Error('scanned on hit'); }), true);
  for (const raw of [Uint8Array.of(0), Uint8Array.of(255)]) {
    clearCoreProjectionCaches();
    const local = decodeArchivePreviewText(raw);
    pending.shift().resolve(hostFileTypes(raw));
    await drain();
    assert.deepEqual(decodeArchivePreviewText(raw), local);
    assert.equal(pending.length, 1);
    pending.shift().resolve('');
    await drain();
  }
  assert.equal(decodeArchivePreviewText(new ArrayBuffer(0)).ok, true);
  assert.equal(decodeArchivePreviewText(new Uint8Array((4 << 20) + 1)).tooLarge, true);
  assert.equal(pending.length, 0);
});

test('the bounded working sets evict the oldest key without collapsing distinct hints, flags or file names', async t => {
  reset();
  t.after(reset);
  const operations = [
    [8, n => evaluateRewindEligibility('full', s, { ...it, id: `edit${n}` })],
    [8, n => evaluateRewindPoint('full', s, { ...it, id: `point${n}` }, true)],
    [1, n => projectBranchView(views[n].input)],
    [4, n => offersReplyTranslation(`en-${n}`, 'en', english)],
    [8, n => detectRichFileKind(`file${n}.ts`, 'text/typescript', false)],
    [1, n => decodeArchivePreviewText(Uint8Array.of(65 + n))]
  ];
  let count = 0;
  bind(async (project, input) => { count++; return project(input); });
  for (const [capacity, read] of operations) {
    count = 0;
    clearCoreProjectionCaches();
    for (let i = 0; i <= capacity; i++) { read(i); await drain(); }
    assert.equal(count, capacity + 1);
    read(1);
    assert.equal(count, capacity + 1);
    read(0);
    assert.equal(count, capacity + 2);
    await drain();
  }
  assert.equal(detectRichFileKind('file0.ts', 'image/png', true), 'image');
  assert.equal(detectRichFileKind('file0.ts', '', false), 'binary');
  assert.equal(detectRichFileKind('file0.ts', '', true), 'text');
  await drain();
});

test('real native fixtures and divergent inputs keep the original cold and hot results', async t => {
  reset();
  t.after(reset);
  const cases = [];
  for (const operation of ['eligibility', 'rewind_points', 'branch_view']) {
    for (const { input, name } of fixtures(`rewind-edit/${operation}`)) {
      cases.push([name, () => harmonyRewindEdit({ operation, input })]);
    }
  }
  for (const { input, expected, name } of replies) {
    cases.push([name, () => offersReplyTranslation(expected.lang ?? '', 'en_US', input.text), input.full_size ? 'different' : 'hit']);
  }
  cases.push(['guest', () => evaluateRewindEligibility('full', { ...s, guest: true }, { ...it, role: 'assistant' }), 'different'],
    ['fork', () => evaluateRewindPoint('full', s, { ...it, beforeCompact: true }, true)],
    ['driver', () => evaluateRewindEligibility('full', { ...s, capabilities: null, driver: { behaviors: { rewind: true } } }, it), 'bypass'],
    ['missing hint', () => offersReplyTranslation('', 'en', english), 'different'],
    ['hint wins', () => offersReplyTranslation('ja', 'ja', english), 'different'],
    ['alias', () => offersReplyTranslation(' EN_us ', 'en-GB', english)],
    ['two tags', () => offersReplyTranslation('en', 'en'), 'bypass'],
    ['unsupported target', () => offersReplyTranslation('en', 'fr', english), 'bypass'],
    ['large reply', () => offersReplyTranslation('en', 'en', 'x'.repeat(16385)), 'bypass'],
    ['MIME', () => detectRichFileKind('index.ts', 'text/csv', true), 'bypass'],
    ['script', () => detectRichFileKind('index.TS', 'text/typescript')],
    ['stream', () => detectRichFileKind('index.cts', 'video/mp2t')],
    ['non-script', () => detectRichFileKind('index.txt', '', true), 'bypass']);
  const before = cases.map(([, read]) => read());
  const host = startCore();
  t.after(() => host.kill());
  let pending, calls;
  const run = (kind, input) => {
    calls++;
    pending = host.projection(kind, JSON.parse(input)).then(JSON.stringify);
    return pending;
  };
  bindRewindEditCore(input => run('rewind_edit', input));
  bindReplyLanguageCore(input => run('reply_language', input));
  bindFileTypesCore(input => run('file_types_ext', input), undefined);
  for (const [i, [name, read, mode = 'hit']] of cases.entries()) {
    clearCoreProjectionCaches();
    calls = 0;
    const cold = read();
    assert.deepEqual(cold, before[i], name);
    assert.equal(calls, mode === 'bypass' ? 0 : 1, `cold ${name}`);
    await pending;
    const warm = read();
    assert.deepEqual(warm, before[i], name);
    assert.equal(JSON.stringify(warm), JSON.stringify(cold), name);
    assert.equal(calls, mode === 'bypass' ? 0 : mode === 'hit' ? 1 : 2, `warm ${name}`);
    await pending;
  }
  await host.end();
});
