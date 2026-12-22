import test, { after } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { DatabaseSync } from 'node:sqlite';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import * as reading from '../entry/src/main/ets/core/ConversationReading.ts';
import * as continuation from '../entry/src/main/ets/core/ContinuationState.ts';
import * as flow from '../entry/src/main/ets/core/ShareExtensionFlow.ts';
import * as share from '../entry/src/main/ets/core/HarmonySharePayload.ts';

const scope = { profileScope: 'hub-a', managerId: 'mgr-1', demoMode: false };
const target = { ...scope, routeKind: 'conversation', machineId: 'computer', sessionId: 'room' };
const scroll = { id: 'message:42', offset: -17.5, atEnd: false, clearFloorSeq: 12 };
const snapshot = { ...target, section: 1, workbenchTab: 2, inspectorOpen: true, draftPreview: 'Review\nthis', scroll };
const { encodeContinuationState: encode, decodeContinuationState: decode } = continuation;

// Run the real store queue and WAL transaction against SQLite, stubbing only the SDK.
const db = new DatabaseSync(':memory:');
const ctx = { filesDir: '/data/storage/el2/base/files', cacheDir: '/data/storage/el2/base/cache', applicationInfo: { name: 'org.example.app' } };
const local = 'file://org.example.app' + ctx.filesDir + '/review/page.png';
const events = [];
const runtime = {
  failKey: '', link: '', size: 123, closed: 0,
  db: {
    beginTransaction: () => db.exec('BEGIN IMMEDIATE'), commit: () => db.exec('COMMIT'), rollBack: () => db.exec('ROLLBACK'),
    async executeSql(sql, args = []) {
      if (args[0] === runtime.failKey) throw new Error('write failure');
      db.prepare(sql).run(...args);
    },
    async querySql(sql, args) {
      const row = db.prepare(sql).get(...args);
      return { goToFirstRow: () => !!row, getString: () => row.v, close() {} };
    }
  },
  files: {
    OpenMode: { READ_ONLY: 0, NOFOLLOW: 1 },
    lstatSync(path) { return { isSymbolicLink: () => path === runtime.link, isDirectory: () => !path.endsWith('.png'),
      isFile: () => path.endsWith('.png'), size: runtime.size }; },
    async open(uri, mode) { assert.equal(mode, 1); return { fd: uri }; },
    async stat() { return { isFile: () => true, size: runtime.size }; },
    async close() { runtime.closed++; }
  },
  harmony: { SharableErrorCode: { NO_CONTENT_ERROR: 1 }, on(event, opts, cb) { events.push({ event, cb }); }, off() {} },
  system: { SharedData: class { constructor(record) { this.records = [record]; } addRecord(r) { this.records.push(r); } },
    getSharedData: () => { throw new Error('service unavailable'); } }
};
const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {}; export class Want {}'],
  ['@kit.ArkUI', 'export class UIContext {} export const window = { findWindow: () => ({ getWindowProperties: () => ({ id: 7 }) }) };'],
  ['@kit.ArkData', 'export const preferences = {}; export const relationalStore = { SecurityLevel: { S2: 2 }, getRdbStore: async () => globalThis.__wave106.db };'],
  ['@kit.CoreFileKit', 'export const fileIo = globalThis.__wave106.files;'],
  ['@kit.ShareKit', 'export const harmonyShare = globalThis.__wave106.harmony; export const systemShare = globalThis.__wave106.system;'],
  ['../models/Wire', 'export const Wire = { record: value => value || {} };'],
  ['../core/Domain', 'export const scopeKey = () => "";'],
  ['../core/SessionSnapshot', 'export const decodeSessionSnapshot = () => undefined;'],
  ['./LocalStore', 'export class LocalStore {}'],
  ['../core/WidgetCards', 'export const WIDGET_STORE_NAME = "test";']
]);
globalThis.__wave106 = runtime;
globalThis.canIUse = () => true;
const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: 'w106:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('w106:')) return { format: 'module', source: stubs.get(url.slice(5)), shortCircuit: true };
    if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' }) };
    return next(url, context);
  }
});
const store = await import('../entry/src/main/ets/platform/ShareHandoffStore.ets');
const native = await import('../entry/src/main/ets/platform/NativeHarmonyShare.ets');
const { ShareReceiver } = await import('../entry/src/main/ets/xiaoyi/ShareReceiver.ets');
const access = await import('../entry/src/main/ets/platform/ShareFileAccess.ets');
hooks.deregister();
after(() => { db.close(); Reflect.deleteProperty(globalThis, '__wave106'); Reflect.deleteProperty(globalThis, 'canIUse'); });
const envelope = (key) => flow.buildShareHandoffEnvelope(flow.createInitialShareExtensionState(flow.normalizeShareExtensionPayload(mixed)), key);
const wal = () => db.prepare('SELECT v FROM widget_kv WHERE k = ?').get(flow.SHARE_HANDOFF_WAL_KEY)?.v;


test('v2 round trip keeps only the scoped navigation, reading anchor and preview', () => {
  const raw = encode({ ...snapshot, token: 'ignored', password: 'ignored', scroll: { ...scroll, path: 'ignored' } });
  assert.ok(!raw.includes('ignored'));
  const state = decode(raw, scope);
  assert.deepEqual(state, { ...snapshot, version: 2, createdAtMs: state.createdAtMs, expiresAtMs: state.createdAtMs + continuation.CONTINUATION_TTL_MS });
  assert.deepEqual(decode(JSON.stringify(state), scope), state);
  for (const mismatch of [{ profileScope: 'hub-b' }, { managerId: '' }, { managerId: 'mgr-2' }, { demoMode: true }]) {
    assert.equal(decode(raw, { ...scope, ...mismatch }), undefined);
  }
  for (const change of [{ version: 1 }, { version: 3 }, { version: undefined }, { version: 2.5 },
    { managerId: undefined }, { createdAtMs: undefined }, { expiresAtMs: Date.now() }, { expiresAtMs: state.expiresAtMs + 1 }, { createdAtMs: Date.now() + 60000 },
    { createdAtMs: Date.now() - continuation.CONTINUATION_TTL_MS }, { routeKind: 'untrusted' }]) {
    assert.equal(decode({ ...state, ...change }, scope), undefined);
  }
  const cycle = {}; cycle.self = cycle;
  for (const malformed of [null, [], cycle, '{', 'false', 42]) assert.equal(decode(malformed), undefined);
});

test('Want budget counts UTF-8, JSON escaping and padding, and never splits a scalar', () => {
  const budget = continuation.CONTINUATION_MAX_BYTES;
  for (const draftPreview of ['📝'.repeat(1400), '界'.repeat(4000), '\\"\n'.repeat(2000), 'a'.repeat(1999) + '📝']) {
    const raw = encode({ ...snapshot, draftPreview });
    assert.ok(Buffer.byteLength(raw) <= budget);
    const state = decode(raw, scope);
    assert.deepEqual(state.scroll, scroll);
    assert.ok(state.draftPreview.length > 0 && draftPreview.startsWith(state.draftPreview));
    assert.ok(state.draftPreview.isWellFormed());
    assert.equal(decode(' '.repeat(budget) + raw), undefined);
    assert.equal(decode({ ...state, extra: '界'.repeat(budget / 2) }), undefined);
  }
});

test('private paths, inline credentials and encoded secrets cannot ride in drafts, IDs or anchors', () => {
  for (const value of ['file:///data/storage/el2/base/files/note', '/data/storage/el2/base/cache/copy',
    encodeURIComponent(encodeURIComponent('/data/app/el2/private')), 'credential: dummy', 'token%253Dexample',
    'Authorization: Bearer synthetic', 'https://user:pass@example.org/', 'secret=example', 'eyJabc.def.ghi']) {
    const state = decode(encode({ ...snapshot, draftPreview: value, scroll: { ...scroll, id: value } }), scope);
    assert.equal(state.draftPreview, '');
    assert.equal(state.scroll, undefined);
    assert.equal(encode({ ...target, sessionId: value }), '');
  }
});

test('only the matched reader can contribute or consume a pending position, once', () => {
  const restored = [];
  const bind = (owner) => continuation.bindContinuationReader({ target: owner, read: () => scroll,
    restore: (value) => { restored.push(value); return true; } });
  const unbind = bind(target);
  const state = decode(encode(target), scope);
  assert.deepEqual(state.scroll, scroll);
  assert.equal(decode(encode({ ...target, managerId: 'other' })).scroll, undefined);
  unbind();
  continuation.restoreContinuationScroll(state);
  bind({ ...target, sessionId: 'another' });
  assert.deepEqual(restored, []);
  bind(target);
  bind(target);
  assert.deepEqual(restored, [scroll]);
  continuation.resetContinuationReader();
  assert.equal(decode(encode(target)).scroll, undefined);
});

test('live reader restores the message offset, retires pagination and ignores a late local lease', async () => {
  const source = readFileSync(new URL('../entry/src/main/ets/models/ConversationTranscriptReading.ets', import.meta.url), 'utf8');
  const deps = { FrameCallback: class {}, Scroller: class {}, Tokens: { page: 12 }, ScrollAlign: { START: 1 },
    LengthMetrics: { vp: x => x }, ...reading, bindContinuationReader: continuation.bindContinuationReader };
  const Reader = new Function(...Object.keys(deps), stripTypeScriptTypes(source.replace(/^import .*$/gm, '')
    .replace(/^export /gm, '').replace(/@ObservedV2|@Trace /g, '')) + '\nreturn ConversationTranscriptReading;')(...Object.values(deps));
  const lease = Promise.withResolvers();
  const model = { profile: { id: scope.profileScope, manager: scope.managerId }, demo: false, target: () => target.sessionId,
    selected: { machine: target.machineId, session: target.sessionId, kind: target.routeKind, data: () => ({ clear_floor_seq: 12 }) },
    captureView: () => ({ valid: () => true, read: () => lease.promise, write: async () => {} }),
    scope: () => 'hub-a::mgr-1', transcriptHistory: () => 'current' };
  const frames = [], calls = [];
  const reader = new Reader({ model: () => model, active: () => true, mounted: () => true, lines: () => [{ readingId: scroll.id }],
    takeReturnAnchor() {}, resetReadingUI() {}, decisionTool() {}, searchHitId: () => '', feedKey: () => '', showWelcome: () => false,
    getUIContext: () => ({ postFrameCallback: frame => frames.push(frame) }) });
  reader.scroller.scrollToIndex = (...args) => calls.push(args);
  reader.scroller.getItemRect = () => ({ y: scroll.offset, height: 50 });
  reader.syncReading();
  reader.readingLoading = true;
  continuation.restoreContinuationScroll(decode(encode(snapshot), scope));
  lease.resolve(JSON.stringify({ id: 'local', atEnd: false, offset: 0 }));
  await lease.promise;
  for (const frame of frames) frame.onFrame(0);
  assert.equal(reader.readingLoading, false);
  assert.deepEqual(calls, [[3, false, 1, { extraOffset: 17.5 }]]);
  assert.deepEqual(decode(encode(target)).scroll, scroll);
  reader.saveReading();
  assert.equal(decode(encode(target)).scroll, undefined);
});

const photo = 'file://media/Photo/1/page.png';
const pdf = 'file://docs/storage/Documents/notes.pdf';
const mixed = [
  { utd: ' TEXT/PLAIN ', content: 'Read this' }, { utd: 'general.hyperlink', content: 'https://example.org/read' },
  { utd: 'IMAGE/PNG', uri: photo }, { utd: 'application/pdf', uri: pdf }
];

test('typed mixed batch normalizes MIME aliases and collapses duplicate URI spellings', () => {
  const incoming = flow.normalizeIncomingShare([...mixed, { uri: photo.replace('page', '%70age') + '?preview=1' }]);
  const unsupported = flow.normalizeIncomingShare([...mixed, { uri: 'file://other/data/storage/el2/base/files/private' }]);
  assert.equal(unsupported.text, 'Read this');
  assert.deepEqual(unsupported.mediaUris, [photo, pdf]);
  assert.equal(unsupported.rejectedUris.length, 1);
  assert.equal(incoming.text, 'Read this');
  assert.equal(incoming.url, 'https://example.org/read');
  assert.deepEqual(incoming.mediaItems.map(item => [item.utd, item.isImage]), [['general.png', true], ['com.adobe.pdf', false]]);
  assert.deepEqual(flow.hydrateSharePayloadFromSerializedJson(JSON.stringify(incoming)).mediaUris, [photo, pdf]);
  const bundle = share.buildMultiRecordShareBundle(false, 'Review', incoming.text, incoming.url, mixed.slice(2));
  assert.deepEqual(bundle.records.map(item => item.utd), ['general.plain-text', 'general.hyperlink', 'general.png', 'com.adobe.pdf']);
  assert.equal(flow.normalizeIncomingShare([{ uri: photo, utd: 'unknown.image-data' }]).hasContent, false);
  assert.equal(flow.normalizeIncomingShare([{ utd: 'general.hyperlink', content: 'javascript:bad' }]).hasContent, false);
});

test('untrusted Want and outgoing bundle reject traversal, authority substitution, raw fds and partial batches', () => {
  for (const uri of ['file://media/Photo/../x', 'file://docs/%252e%252e/x', 'file://docs/ok%252Fother',
    'file://media%2FPhoto/x', 'file://user@media/x', 'content://other/x', 'fd://12', 'file:///etc/hosts',
    'file://docs/unsafe%00.pdf', 'file://other/data/storage/el2/base/files/note', 'javascript:bad']) {
    assert.deepEqual(flow.normalizeIncomingShare([{ uri }]).mediaUris, [], uri);
    assert.equal(share.isSafeHarmonyShareFileUri(uri, 'org.example.app'), false, uri);
  }
  assert.equal(flow.normalizeIncomingShare([], 'file:///data/storage/el2/base/files/private').hasContent, false);
  const files = Array.from({ length: 9 }, (_, i) => ({ uri: photo.replace('/1/', `/${i}/`), utd: 'general.png' }));
  assert.equal(flow.normalizeIncomingShare(files).hasContent, false);
  assert.equal(flow.normalizeIncomingShare([], '', { 'ability.params.stream': files.map(f => f.uri) }).hasContent, false);
  for (const batch of [files, [files[0], files[0]], [files[0], { ...files[1], utd: 'unknown.data' }]]) {
    assert.deepEqual(share.buildMultiRecordShareBundle(false, 'Review', '', '', batch).records, []);
  }
});

test('SQLite serializes competing writers and consumers; failed commit leaves the review available', async () => {
  const first = { ...envelope('first'), mode: 'send', autoSend: true };
  assert.deepEqual(await Promise.all([first, envelope('second')].map(e => store.stageShareHandoff(ctx, e))), [true, false]);
  assert.equal(JSON.parse(wal()).autoSend, false);
  assert.equal(JSON.parse(wal()).mode, 'draft');
  for (const key of ['other', ' ', 'first ']) assert.equal(await store.consumePendingShareHandoff(ctx, key), undefined);
  runtime.failKey = flow.SHARE_HANDOFF_CONSUMED_KEY;
  assert.equal(await store.consumePendingShareHandoff(ctx, 'first'), undefined);
  assert.equal(JSON.parse(wal()).token, 'first');
  runtime.failKey = '';
  const results = await Promise.all(Array.from({ length: 5 }, () => store.consumePendingShareHandoff(ctx, 'first')));
  assert.deepEqual(results.filter(Boolean).map(e => e.token), ['first']);
  assert.equal(wal(), '');
  assert.equal(await store.stageShareHandoff(ctx, first), false);
});

test('failed launches release their own slot but cannot cancel a newer review', async () => {
  assert.equal(await store.stageShareHandoff(ctx, envelope('launch')), true);
  await store.cancelShareHandoff(ctx, 'launch');
  assert.equal(wal(), '');
  assert.equal(await store.stageShareHandoff(ctx, envelope('retry')), true);
  await store.cancelShareHandoff(ctx, 'launch');
  assert.equal((await store.consumePendingShareHandoff(ctx, 'retry')).token, 'retry');
});

test('expired WAL and old consume markers are evicted, forged timestamps and unsafe arrays never stage', async () => {
  const now = Date.now();
  const expired = { ...envelope('expired'), createdAtMs: now - flow.SHARE_HANDOFF_TTL_MS, expiresAtMs: now };
  const put = db.prepare('INSERT OR REPLACE INTO widget_kv(k,v) VALUES (?, ?)');
  put.run(flow.SHARE_HANDOFF_WAL_KEY, JSON.stringify(expired));
  put.run(flow.SHARE_HANDOFF_CONSUMED_KEY, JSON.stringify([{ token: 'old', consumedAtMs: now - flow.SHARE_HANDOFF_CONSUMED_TTL_MS }]));
  assert.equal(await store.consumePendingShareHandoff(ctx), undefined);
  assert.equal(wal(), '');
  assert.equal(db.prepare('SELECT v FROM widget_kv WHERE k=?').get(flow.SHARE_HANDOFF_CONSUMED_KEY).v, '[]');
  for (const change of [expired, { expiresAtMs: now + 86400000 }, { mediaUris: [pdf, pdf] }, { mediaUris: [photo, 'fd://7'] },
    { mediaUris: Array(9).fill(photo) }, { mediaUris: ['file://docs/../private'] }, { targetSessionId: 'orphan' }]) {
    assert.equal(await store.stageShareHandoff(ctx, { ...envelope('invalid'), ...change }), false);
  }
});

test('sandbox checks cover intermediate and leaf symlinks, oversize, foreign roots and replacement before consume', async () => {
  const file = { ...envelope('sandbox'), mediaUris: [local] };
  for (const link of [ctx.filesDir + '/review', ctx.filesDir + '/review/page.png']) {
    runtime.link = link;
    assert.equal(await store.stageShareHandoff(ctx, file), false);
  }
  runtime.link = '';
  runtime.size = access.MAX_SHARE_FILE_BYTES + 1;
  assert.equal(await store.stageShareHandoff(ctx, file), false);
  runtime.size = 128;
  assert.equal(await store.stageShareHandoff(ctx, { ...file, mediaUris: [local.replace('/files/', '/preferences/')] }), false);
  assert.equal(await store.stageShareHandoff(ctx, file), true);
  runtime.link = ctx.filesDir + '/review';
  assert.equal(await store.consumePendingShareHandoff(ctx, file.token), undefined);
  assert.equal(wal(), '');
  runtime.link = '';
});

test('receiver catches synchronous SDK errors and closes every grant including the file over budget', async () => {
  const want = { parameters: { text: 'Review' } };
  assert.equal((await ShareReceiver.parseWant(want)).text, 'Review');
  runtime.system.getSharedData = async () => ({ getRecords: () => mixed });
  assert.equal((await ShareReceiver.readPayload(want)).mediaUris.length, 2);
  runtime.size = access.MAX_SHARE_FILE_BYTES + 1;
  assert.equal((await ShareReceiver.readPayload(want)).hasContent, false);
  assert.equal(runtime.closed, 3);
  runtime.size = access.MAX_SHARE_FILE_BYTES;
  assert.equal(await access.validProviderBatch([photo, pdf, photo.replace('/1/', '/2/')]), false);
  assert.equal(runtime.closed, 6);
  runtime.size = 128;
  runtime.system.getSharedData = async () => ({ getRecords: () => Array(17).fill(mixed[0]) });
  assert.equal((await ShareReceiver.readPayload(want)).hasContent, false);
});

test('stale callbacks cannot invoke providers in the background or after resume; pending results are fenced', async () => {
  const controller = native.nativeHarmonyShare;
  const deliveries = [];
  const destination = { async share(data) { deliveries.push(data); }, async reject() {} };
  const gate = Promise.withResolvers();
  let calls = 0;
  controller.register('chat', 7, async () => { calls++; return gate.promise; });
  const stale = events[0].cb;
  stale(destination);
  controller.suspend();
  stale(destination);
  controller.resume();
  stale(destination);
  gate.resolve({ data: 'obsolete' });
  await new Promise(setImmediate);
  assert.equal(calls, 1);
  assert.deepEqual(deliveries, []);
  controller.register('chat', 7, async () => ({ data: 'current' }));
  events.at(-1).cb(destination);
  await new Promise(setImmediate);
  assert.deepEqual(deliveries, ['current']);
  controller.unregisterAll();
  assert.equal(controller.listenerCount(), 0);
});

test('native file export validates the live sandbox, and absent or throwing capabilities fail closed', async () => {
  const controller = native.nativeHarmonyShare;
  controller.resolveWindowId({ getHostContext: () => ctx, getWindowName: () => 'main' });
  assert.ok(native.buildFileSharedData('image/png', local, 'Review'));
  runtime.link = ctx.filesDir + '/review';
  assert.equal(native.buildFileSharedData('image/png', local, 'Review'), undefined);
  runtime.link = '';
  globalThis.canIUse = cap => cap === 'SystemCapability.Collaboration.HarmonyShare';
  assert.equal(native.buildTextSharedData('Review', 'hello'), undefined);
  for (const capability of [() => false, () => { throw new Error('unavailable'); }]) {
    globalThis.canIUse = capability;
    assert.equal(native.buildTextSharedData('Review', 'hello'), undefined);
    assert.equal(await store.stageShareHandoff(ctx, envelope('unavailable')), false);
    controller.register('unsupported', 1, async () => ({}));
    assert.equal(controller.listenerCount(), 0);
  }
  globalThis.canIUse = () => true;
  controller.unregisterAll();
});
