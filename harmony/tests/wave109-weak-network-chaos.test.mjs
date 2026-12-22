import './support/client-model-host.mjs';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';
import { NetworkLinkTelemetryTracker, scrubTelemetryPayload } from '../entry/src/main/ets/core/NetworkTelemetry.ts';
import { ReconnectEpochFence } from '../entry/src/main/ets/core/ReconnectEpochFence.ts';
import { MAX_AUTO_EARLIER_FILLS, TranscriptPaginationGuard } from '../entry/src/main/ets/core/TranscriptPaginationGuard.ts';
import * as reading from '../entry/src/main/ets/core/ConversationReading.ts';

// Keep the real frame parser, HTTP text boundary, telemetry bridge and connection
// controller. Only the device kits and actual dial are substituted.
registerHooks({
  resolve(specifier, context, next) {
    if (/\/(HubTransport|HarmonyNetworkTelemetry)\.ets$/.test(context.parentURL)) {
      if (specifier.startsWith('@kit.') || specifier === './NativeScreenVideo') return { url: 'wave109:kit', shortCircuit: true };
      return resolveArkTSImport(specifier, context.parentURL);
    }
    if (specifier === '../platform/HubTransport' && context.parentURL?.endsWith('ClientConnectionController.ets')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url !== 'wave109:kit') return next(url, context);
    return { format: 'module', shortCircuit: true, source: `
      export const hilog={error(){}}, bundleManager={}, deviceInfo={}, i18n={getSystemLanguage:()=> 'en'},
        cert={}, cryptoFramework={}, connection={}, socket={}, rcp={}, NativeScreenVideo={};
      export const url={URL:{parseURL:s=>new URL(s)}};
      export const util={TextEncoder:class {encodeInto(s){return new TextEncoder().encode(s)}},
        TextDecoder:{create:()=>({decodeToString:b=>new TextDecoder().decode(b)})}};` };
  }
});
const { HubTransport, EndpointConfig } = await import('../entry/src/main/ets/platform/HubTransport.ets');
const { HarmonyNetworkTelemetry } = await import('../entry/src/main/ets/platform/HarmonyNetworkTelemetry.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile } = await import('../entry/src/main/ets/models/Wire.ets');

function socket(t) {
  const client = new HubTransport(new EndpointConfig('https://private.test/', 'fixture', 'private-secret', ''));
  client.clientMetadata = () => ({});
  client.connectSecure = async () => {};
  client.send = () => true;
  client.enqueueFrame = async () => {};
  t.after(() => client.close());
  return client;
}
function collect(t) {
  const bridge = new HarmonyNetworkTelemetry();
  bridge.attachTransportObservers();
  t.after(() => { bridge.dispose(); HubTransport.setDemoModeSource(() => false); });
  return bridge;
}
async function admitted(t, key = 8) {
  const client = socket(t);
  await client.connect(() => {}, undefined, undefined, key);
  assert.equal(client.hello([]), true);
  return client;
}
const settle = () => new Promise(resolve => setImmediate(resolve));

test('a real 1001 frame is a restart; a background OS error is not a close frame', async t => {
  const bridge = collect(t);
  const first = await admitted(t);
  first.processControl(8, Uint8Array.of(3, 233, ...Buffer.from('Bearer private-secret 192.0.2.10')));
  await settle();
  const retained = await admitted(t);
  bridge.onBackground();
  retained.failSocket(Object.assign(Error('private.test'), { code: 57 }));
  bridge.onForeground();
  await admitted(t);
  const snapshot = bridge.exportDiagnostics();
  const [restart, lost] = snapshot.transactions;
  assert.equal(snapshot.transactions.length, 2);
  assert.equal(restart.name, 'ws.drop');
  assert.equal(restart.attributes.close_code, 1001);
  assert.equal(restart.attributes.cause, 'restart');
  assert.equal(restart.attributes.app_state, 'foreground');
  assert.ok(!('error_code' in restart.attributes));
  assert.equal(lost.attributes.error_code, 57);
  assert.ok(!('close_code' in lost.attributes));
  assert.equal(lost.attributes.cause, 'other');
  assert.equal(lost.attributes.app_state, 'background');
  assert.doesNotMatch(JSON.stringify(snapshot), /private|Bearer|192\.0\.2|fixture|locale|culture/);
});

for (const reason of ['route', 'stalled', 'config']) test(`${reason}: only replacement hello ends the switch, even across failed dials`, async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 100 });
  const bridge = collect(t), old = await admitted(t);
  old.beginReplacement(reason);
  old.close();
  old.failSocket(Error('late'));
  t.mock.timers.tick(10);
  bridge.link.pathChanged({ online: false, bearer: 'none', expensive: false });
  const failed = socket(t);
  await failed.connect(() => {}, undefined, undefined, 8);
  failed.failSocket(Error('dial'));
  t.mock.timers.tick(40);
  bridge.link.pathChanged({ online: true, bearer: 'wifi', expensive: false });
  const next = socket(t);
  await next.connect(() => {}, undefined, undefined, 8);
  assert.deepEqual(bridge.exportDiagnostics().transactions.map(tx => tx.name), ['net.offline']);
  t.mock.timers.tick(10);
  next.hello([]); next.hello([]);
  assert.deepEqual(bridge.exportDiagnostics().transactions.slice(1), [{ name: 'ws.switch', op: 'network.reroute',
    startMs: 100, endMs: 160, attributes: { reason, down_ms: 60, offline_ms: 40 } }]);
});

test('disconnect, background, and Demo Mode never report a replacement or leak it into the next admission', async t => {
  const bridge = collect(t);
  const first = await admitted(t);
  first.beginReplacement('route');
  HubTransport.cancelSocketRecovery(8);
  const second = await admitted(t);
  second.beginReplacement('stalled');
  bridge.onBackground(); bridge.onForeground();
  const third = await admitted(t);
  HubTransport.setDemoModeSource(() => true);
  third.beginReplacement('config');
  const demo = await admitted(t);
  demo.failSocket(Object.assign(Error('demo'), { code: 57 }));
  await admitted(t);
  HubTransport.setDemoModeSource(() => false);
  await admitted(t);
  assert.deepEqual(bridge.exportDiagnostics().transactions, []);
});

test('schema rejects arbitrary codes, reasons, lifecycle values, identifiers, headers and culture', () => {
  const dirty = { name: 'ws.drop', op: 'network.reconnect', attributes: { close_code: 1006, error_code: '192.0.2.9',
    app_state: 'private.test', reason: 'Bearer private', user: 'name', locale: 'ja-JP', timezone: 'UTC',
    ip: '2001:db8::1', culture: 'en', host: 'private.test', headers: { Authorization: 'Bearer private' } } };
  assert.deepEqual(scrubTelemetryPayload(dirty), { name: dirty.name, op: dirty.op, attributes: {} });
  const spans = [], link = new NetworkLinkTelemetryTracker(tx => spans.push(tx));
  link.socket(1, 'drop', false, 1, { appState: 'suspended', errorCode: -1005, closeCode: 1000 });
  link.socket(1, 'hello', false, 3);
  assert.deepEqual(scrubTelemetryPayload(spans[0]).attributes, { down_ms: 2, offline_ms: 0, attempts: 0,
    cause: 'other', app_state: 'suspended', error_code: -1005, close_code: 1000 });
});

const ScrollSource = { DRAG: 1, FLING: 2, SCROLLER: 3, SCROLLER_ANIMATION: 4, SCROLL_BAR: 5, OTHER_USER_INPUT: 6 };
const deps = { ...reading, TranscriptPaginationGuard, ScrollSource, Tokens: { page: 12 }, FrameCallback: class {},
  Scroller: class {}, LengthMetrics: { vp: x => x }, ScrollAlign: { START: 1 } };
const source = readFileSync(new URL('../entry/src/main/ets/models/ConversationTranscriptReading.ets', import.meta.url), 'utf8');
const Reader = new Function(...Object.keys(deps), stripTypeScriptTypes(source.replace(/^import .*$/gm, '')
  .replace(/^export /gm, '').replace(/@ObservedV2|@Trace /g, '')) + '\nreturn ConversationTranscriptReading;')(...Object.values(deps));
function readerFixture() {
  const requests = [], frames = [], jumps = [], fence = new ReconnectEpochFence();
  const items = [{ id: '10', seq: 10 }];
  const model = { connected: true, selected: { kind: 'session' }, messages: [{ itemId: '10' }],
    scope: () => 'scope', target: () => 'room', transcriptHistory: () => 'history', transcriptItems: () => items,
    repo: () => ({ transport: { reconnectFence: fence } }), connectionGeneration: () => 1, owns: () => true,
    hasMoreMessages: true, oldestTranscriptSeq: 10, holdHistoryRendering: () => () => {},
    loadOlder: async () => {
      requests.push(model.oldestTranscriptSeq);
      const seq = --model.oldestTranscriptSeq;
      items.unshift({ id: String(seq), seq });
      model.messages.unshift({ itemId: String(seq) });
      return true;
    } };
  const lines = [{ readingId: '10' }];
  const reader = new Reader({ model: () => model, active: () => true, lines: () => lines, feed: () => ({ nextCursor: '' }),
    searchHitId: () => '', decisionTool: () => undefined, getUIContext: () => ({ postFrameCallback: frame => frames.push(frame) }), environment: () => ({}),
    lineIndexCache: () => ({ get: () => 1 }), linesPosVersion: () => 1, fieldFocused: () => false, readingHeader: () => undefined,
    syncTimeline() { lines.splice(0, lines.length, ...model.messages.map(m => ({ readingId: m.itemId }))); } });
  reader.scroller.getItemRect = () => ({ y: 3, height: 40 });
  reader.scroller.scrollToIndex = index => jumps.push(index);
  reader.readingRestoring = false;
  return { model, reader, requests, fence, jumps, flush() { for (const frame of frames.splice(0)) frame.onFrame(0); } };
}

for (const mode of ['repeat', 'held', 'suppressed', 'forward']) test(`automatic earlier paging stops after one ${mode} page even with has_more`, async () => {
  const { reader, model, requests } = readerFixture();
  const ordinary = model.loadOlder;
  model.loadOlder = async () => {
    await ordinary();
    if (mode === 'repeat') model.oldestTranscriptSeq = 10;
    if (mode === 'forward') model.oldestTranscriptSeq = 11;
    if (mode === 'held') model.messages[0].held = {};
    if (mode === 'suppressed') model.messages.shift();
    return true;
  };
  for (let i = 0; i < 5; i++) await reader.loadEarlier(false);
  assert.deepEqual(requests, [10]);
  assert.equal(model.hasMoreMessages, true);
  model.loadOlder = async () => { model.hasMoreMessages = false; return ordinary(); };
  await reader.loadEarlier(true);
  assert.equal(requests.length, 2);
});

test('eight relayout and anchor scrolls cannot buy a fifth fill; a real upward drag can', async () => {
  const { reader, requests, flush } = readerFixture();
  for (let i = 0; i < 8; i++) {
    await reader.loadEarlier(false); flush();
    reader.userScroll(480, ScrollSource.SCROLLER);
    reader.userScroll(-480, ScrollSource.SCROLLER_ANIMATION);
    reader.pullHistory(-480); reader.reachedEarliest();
  }
  assert.equal(MAX_AUTO_EARLIER_FILLS, 4);
  assert.deepEqual(requests, [10, 9, 8, 7]);
  reader.userScroll(-1, ScrollSource.FLING);
  reader.reachedEarliest(); await settle();
  assert.equal(requests.length, 4);
  reader.userScroll(-3, ScrollSource.DRAG);
  reader.pullHistory(-3); await settle();
  assert.deepEqual(requests, [10, 9, 8, 7, 6]);
});

test('scope, conversation, and history replacement retire previous stalls and pending completions', () => {
  const guard = new TranscriptPaginationGuard();
  let page = guard.begin('a/room/h', 10);
  assert.equal(guard.begin('a/room/h', 10), undefined);
  for (const key of ['b/room/h', 'b/room2/h', 'b/room2/new']) {
    const old = page;
    page = guard.begin(key, 10);
    assert.ok(page);
    assert.equal(guard.finish(old, 9, true, true), false);
    assert.equal(guard.finish(page, 10, false, true), false);
    assert.equal(guard.begin(key, 10), undefined);
  }
});

test('a wake cancels pending UI writes and post-frame anchor restoration without wedging the next read', async () => {
  const { reader, model, fence, jumps, flush } = readerFixture();
  const deferred = Promise.withResolvers(), normal = model.loadOlder;
  model.loadOlder = () => deferred.promise;
  const pending = reader.loadEarlier(false);
  fence.advance(); deferred.resolve(false); await pending;
  assert.equal(reader.earlierFailed, false);
  assert.equal(reader.readingLoading, false);
  model.loadOlder = normal;
  await reader.loadEarlier(false); fence.advance(); flush();
  assert.deepEqual(jumps, []);
  await reader.loadEarlier(false); flush();
  assert.equal(jumps.length, 1);
});

test('a reconnect storm rejects stale HTTP success and error deliveries before the reducer', async t => {
  const client = socket(t), fence = client.reconnectFence;
  const pending = [], applied = [];
  const reply = data => ({ data: new TextEncoder().encode(JSON.stringify(data)).buffer, status: 200 });
  client.requestData = () => { const d = Promise.withResolvers(); pending.push(d); return d.promise; };
  const read = path => client.request(path).then(text => { applied.push(JSON.parse(text).seq); }, error => assert.equal(error.code, 'request_updated'));
  const path = '/api/v1/sessions/m/s/items?before_seq=10';
  const operations = [];
  for (let i = 0; i < 30; i++) {
    fence.advance(i % 3 ? 'scope' : 'other');
    operations.push(read(i % 2 ? path : '/api/v1/assistant/conversations/c/feed?older_cursor=x'));
  }
  pending.pop().resolve(reply({ seq: 29, writer_epoch: 5 }));
  for (const [i, d] of pending.reverse().entries()) {
    if (i % 2) d.reject(Error('late'));
    else d.resolve(reply({ seq: i, writer_epoch: 9000 }));
  }
  await Promise.all(operations);
  for (const writer_epoch of [4, 6, undefined, 5]) {
    const op = read(path); pending.pop().resolve(reply({ seq: writer_epoch ?? 7, writer_epoch })); await op;
  }
  assert.deepEqual(applied, [29, 6, 7]);
});

test('writer watermark survives reconnects, not a scope change; old A tickets cannot write on returning to A', () => {
  const fence = new ReconnectEpochFence(), first = fence.advance('A');
  assert.ok(fence.admit(first, 7));
  const next = fence.advance();
  assert.ok(!fence.admit(first, 800));
  for (const stale of [6, -1, 7.1, NaN, Infinity, '8', null]) assert.equal(fence.admit(next, stale), false);
  assert.ok(fence.admit(next)); assert.ok(fence.admit(next, 7));
  assert.ok(fence.admit(fence.advance('B'), 1));
  const last = fence.advance('A');
  assert.ok(!fence.admit(first, 900)); assert.ok(fence.admit(last, 2));
});

test('controller discards delayed dial states and old writer frames, while the surviving socket keeps receiving', async t => {
  const model = new ClientModel();
  model.profile = new HubProfile('fixture', '', 'https://private.test/');
  model.profile.hubId = 'fixture';
  t.after(() => stopClientTimers(model));
  const seen = [], controller = model.connection;
  controller.host.event = payload => seen.push(JSON.parse(payload).seq);
  const first = socket(t), current = socket(t);
  const dial = transport => controller.connectHubSocket(transport, 'fixture', () => true, undefined, assert.fail);
  const open = Promise.withResolvers();
  first.connectSecure = () => open.promise;
  const pending = dial(first);
  controller.handleNetworkResilienceEvent('lost', false, false, false);
  await dial(current);
  open.resolve(); await settle();
  first.stateCallback('offline');
  assert.equal(await pending, false);
  assert.equal(model.connected, true);
  for (const [seq, writer_epoch] of [[1, 12], [2, 11], [3, undefined], [4, 13]]) {
    current.messageCallback(JSON.stringify({ type: 'items', seq, writer_epoch }));
  }
  assert.deepEqual(seen, [1, 3, 4]);
  controller.disconnect();
  current.stateCallback('online');
  assert.equal(model.connected, false);
});


for (const reason of ['route', 'config', 'stalled']) test(`controller connects ${reason} replacement to the original recovery key`, async t => {
  const bridge = collect(t), model = new ClientModel();
  const controller = model.connection;
  model.profile = new HubProfile('fixture', '', 'https://private.test/');
  model.profile.hubId = 'fixture';
  model.profiles = [model.profile];
  t.after(() => stopClientTimers(model));
  // Stop profile selection at the credential boundary, then drive the socket owner directly.
  model.vault = { get: async () => undefined };
  await model.selectProfile(model.profile, true);
  model.reconnectPaused = false; model.pairingRequired = false; model.error = '';
  const old = socket(t), repository = { transport: old, close() { this.transport.close(); },
    replaceTransport(next) { const previous = this.transport; this.transport = next; previous.close(); } };
  model.repository = repository;
  controller.host.event = () => repository.transport.hello([]);
  const hello = JSON.stringify({ type: 'hello', hub_id: 'fixture', writer_epoch: 23 });
  await controller.connectHubSocket(old, 'fixture', () => repository.transport === old, undefined, assert.fail);
  old.messageCallback(hello);
  const previous = old.reconnectFence.capture();
  if (reason === 'route') {
    t.mock.method(HubTransport.prototype, 'connectSecure', async function () {
      this.send = () => true;
      this.clientMetadata = () => ({});
      setImmediate(() => this.messageCallback(hello));
    });
    assert.equal(await controller.handoffRoute({ url: 'https://second.test/', isVia: false, pin: '' },
      'synthetic', undefined, 'wifi', () => true), true);
    t.after(() => repository.close());
  } else {
    if (reason === 'config') await model.selectProfile(model.profile, true);
    else {
      controller.handleNetworkResilienceEvent('lost', false, false, false);
      controller.handleNetworkResilienceEvent('available', true, true, false, 'wifi');
      await settle();
    }
    const next = socket(t);
    repository.transport = next; model.repository = repository;
    await controller.connectHubSocket(next, 'fixture', () => true, undefined, assert.fail);
    next.messageCallback(hello);
  }
  assert.equal(old.reconnectFence.current(previous), false);
  old.stateCallback('offline');
  assert.equal(model.connected, true);
  assert.deepEqual(bridge.exportDiagnostics().transactions.map(tx => [tx.name, tx.attributes.reason]), [['ws.switch', reason]]);
});


test('a resolved prefetch is retired when its writer or path changes, before a later scroll can consume it', async t => {
  const model = new ClientModel(), link = socket(t), controller = model.connection;
  model.profile = new HubProfile('fixture', '', 'https://private.test/');
  model.profile.hubId = 'fixture';
  t.after(() => stopClientTimers(model));
  model.repository = { transport: link };
  controller.host.event = () => {};
  await controller.connectHubSocket(link, 'fixture', () => true, undefined, assert.fail);
  model.hasMoreMessages = true;
  let closes = 0;
  const buffered = { close() { closes++; } };
  link.requestData = async () => ({ data: new TextEncoder().encode('{"writer_epoch":12}').buffer });
  const path = '/api/v1/sessions/m/s/items?before_seq=10';
  model.transcript = buffered;
  await link.request(path);
  link.messageCallback('{"type":"items","writer_epoch":13}');
  assert.equal(closes, 1);
  assert.equal(model.transcript, undefined);
  model.transcript = buffered;
  link.requestData = async () => ({ data: new TextEncoder().encode('{}').buffer });
  await link.request(path);
  controller.handleNetworkResilienceEvent('bearer_change', true, false, false, 'cellular');
  assert.equal(closes, 2);
  assert.equal(model.transcript, undefined);
  assert.equal(model.connected, true);
});

test('a bearer transition leaves an initial transcript read eligible for bounded retry', async t => {
  const link = socket(t), response = Promise.withResolvers();
  link.requestData = () => response.promise;
  const pending = link.request('/api/v1/sessions/m/s/items?limit=80');
  link.reconnectFence.advance();
  response.resolve({ data: new TextEncoder().encode('{}').buffer });
  await assert.rejects(pending, e => e.status === 0 && e.code === 'transport_failed');
});

test('a fully withdrawn display page still allows a tap to advance the reducer and activity feed', async () => {
  const { reader, model } = readerFixture();
  model.oldestTranscriptSeq = 0;
  let reads = 0;
  model.loadOlder = async () => { reads++; return true; };
  const feed = { nextCursor: 'older', async loadMore() { this.nextCursor = ''; return true; } };
  reader.host.feed = () => feed;
  await reader.loadEarlier(true);
  assert.equal(reads, 1);
  assert.equal(feed.nextCursor, '');
});
