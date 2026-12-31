import assert from 'node:assert/strict';
import test from 'node:test';
import { startCore, wire } from './host.mjs';
import '../support/client-model-host.mjs';
import { stopClientTimers } from '../support/test-resources.mjs';
import { CoreSyncDriver, HUB_SOCKET_FEATURES, registerSyncCoreFactory, socketOpening, syncFrameMeta }
  from '../../entry/src/main/ets/core/CoreSyncDriver.ts';

const { ClientModel } = await import('../../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile } = await import('../../entry/src/main/ets/models/Wire.ets');
const connect = { kind: 'connect', config: { hub: 1, credential: 1 } };
const hello = (generation, stream, seq, resumed = false) => ({ kind: 'frame', generation,
  meta: syncFrameMeta({ type: 'hello', event_stream: stream, event_seq: seq, resumed }) });
const failed = (generation, close_code = null) => ({ kind: 'socket_failed', generation, close_code,
  http_status: null, closed_quiet: false, jitter: 0.5 });
const turn = () => new Promise(resolve => setImmediate(resolve));

// The same generated request and reply codecs as PersonaCore.sync, in front of the real OHOS handle registry.
async function setup(t) {
  const core = startCore();
  const handle = await core.coreCreate(wire.encodeConfig({}));
  let now = 0, closing, opens = 0, closes = 0;
  const client = { open() { opens++; }, now: () => now,
    async sync(command) { return wire.decodeSyncReply(await core.coreSync(handle, wire.encodeSyncCommand(command))); },
    close() { closes++; closing = core.coreClose(handle); } };
  t.mock.timers.enable({ apis: ['setTimeout'] });
  t.after(() => registerSyncCoreFactory(null));
  const finish = async () => {
    await closing;
    assert.equal(opens, 1); assert.equal(closes, 1);
    assert.deepEqual(core.takeCallbacks(handle), []);
    await core.end();
  };
  registerSyncCoreFactory(() => client);
  return { finish, tick(ms) { now += ms; t.mock.timers.tick(ms); } };
}

async function drained(driver) { await driver.pending; await turn(); }

test('real sync adapter: replayed cursor, adjacent broadcasts, restart jitter, grace and canceled callbacks', async t => {
  const { tick, finish } = await setup(t);
  const retries = [], phases = [];
  const driver = CoreSyncDriver.open({ retry: open => retries.push(open), phase: p => phases.push(p.kind), fallback: assert.fail });
  const first = socketOpening(await driver.step(connect));
  assert.deepEqual(first.query, [['features', HUB_SOCKET_FEATURES]]);
  assert.deepEqual((await driver.step(hello(1, 'stream', 4))).map(a => a.kind), ['send_ws', 'did_connect', 'cancel_timer']);
  for (const seq of [7, 9, 6]) driver.note(1, syncFrameMeta({ type: 'todos', event_seq: seq }));
  driver.note(1, syncFrameMeta({ type: 'extension_ui_stream', event_seq: 91 }));
  driver.note(1, syncFrameMeta({ type: 'hub_restarting' }));
  const drop = await driver.step(failed(1));
  assert.deepEqual(drop.map(a => [a.timer.kind.kind, a.timer.at]), [['grace', 30000], ['reconnect', 275]]);
  tick(274); await drained(driver); assert.equal(retries.length, 0);
  tick(1); await drained(driver);
  assert.deepEqual(retries[0].query.slice(1), [['event_stream', 'stream'], ['event_seq', '9']]);
  const resumed = await driver.step(hello(2, 'stream', 80, true));
  assert.equal(resumed.find(a => a.kind === 'did_connect').refetch, false);
  driver.note(2, syncFrameMeta({ type: 'todos', event_seq: 10 }));
  driver.note(1, syncFrameMeta({ type: 'todos', event_seq: 99 }));
  const next = await driver.step(failed(2));
  assert.deepEqual(next.map(a => [a.timer.kind.kind, a.timer.at]), [['grace', 8275], ['reconnect', 725]]);
  tick(450); await drained(driver);
  assert.deepEqual(retries[1].query.at(-1), ['event_seq', '10']);
  tick(7550); await drained(driver);
  assert.deepEqual(phases, ['connecting']);
  await driver.step(hello(3, '', 100, true));
  assert.deepEqual(socketOpening(await driver.step(connect)).query, first.query);
  driver.close(); driver.close();
  tick(60000); await drained(driver);
  assert.equal(retries.length, 2);
  assert.deepEqual(phases, ['connecting', 'online']);
  await finish();
});

test('real sync adapter: stalled phase, path recovery, suspension, wake deadline and stale generations', async t => {
  const { tick, finish } = await setup(t);
  const phases = [];
  const driver = CoreSyncDriver.open({ retry: assert.fail, phase: p => phases.push(p.kind), fallback: assert.fail });
  await driver.step(connect);
  await driver.step(hello(1, 'stream', 4));
  await driver.step({ kind: 'socket_health', generation: 1, stalled: true });
  tick(1499); await drained(driver); assert.deepEqual(phases, []);
  tick(1); await drained(driver); assert.deepEqual(phases, ['connecting']);
  await driver.step({ kind: 'network_path', up: false });
  assert.equal(driver.shown.kind, 'waiting');
  const replace = await driver.step({ kind: 'network_path', up: true });
  assert.deepEqual(replace.map(a => a.kind), ['close_socket', 'open_socket', 'show_phase']);
  assert.equal(socketOpening(replace).generation, 2);
  await driver.step(hello(2, 'stream', 9, true));
  assert.equal((await driver.step({ kind: 'network_path', up: true }))[0].kind, 'ping');
  assert.equal((await driver.step({ kind: 'background' }))[0].generation, 2);
  assert.deepEqual(await driver.step(failed(2)), []);
  const wake = socketOpening(await driver.step({ kind: 'wake_push' }));
  assert.equal(wake.generation, 4);
  assert.deepEqual(wake.query.at(-1), ['event_seq', '4']);
  await driver.step({ kind: 'foreground' });
  await driver.step(hello(4, 'stream', 4, true));
  tick(25000); await drained(driver);
  assert.deepEqual(await driver.step({ kind: 'ensure_connected' }), []);
  await driver.step({ kind: 'background' });
  assert.equal(socketOpening(await driver.step({ kind: 'foreground' })).generation, 6);
  driver.close();
  await finish();
});

function connection(t) {
  const model = new ClientModel();
  const profile = new HubProfile('fixture', 'Workspace', 'https://primary.example.com/');
  profile.hubId = profile.id; profile.manager = 'work';
  model.profile = profile; model.profiles = [profile]; model.ready = true;
  model.vault = { async get() { return 'synthetic'; } };
  const sockets = [];
  globalThis.clientTestRequest = async () => JSON.stringify({ default: 'work', managers: [{ id: 'work' }] });
  const host = model.connection.host, dial = host.connectHubSocket;
  host.connectHubSocket = (socket, ...args) => {
    socket.connect = async (frame, state, _binary, _key, query) => {
      sockets.push({ frame: data => frame(JSON.stringify(data)), state, query, hellos: 0 });
      const current = sockets.at(-1);
      socket.hello = () => { current.hellos++; return true; };
      state('ready');
    };
    return dial(socket, ...args);
  };
  model.reconcileWrites = model.drainAutoSendOfflineQueue = async () => {};
  let hydrated = 0;
  host.hydrateSessionListAfterHello = async () => { model.sessionsReady = true; hydrated++; };
  model.sessionStore.hasLiveRoster = () => hydrated > 0;
  t.after(() => { model.connection.retireSync(); stopClientTimers(model); delete globalThis.clientTestRequest; });
  return { model, sockets, hydrated: () => hydrated };
}

test('controller uses real driver generations on retry and foreground; voice keepalive and retired sockets are fenced', async t => {
  const { tick, finish } = await setup(t);
  const { model, sockets, hydrated } = connection(t);
  t.mock.method(Math, 'random', () => 0.5);
  await model.selectProfile(model.profile);
  const driver = model.connection.sync;
  const greeting = { type: 'hello', hub_id: 'fixture', features: [], event_stream: 's &+', event_seq: 2 };
  sockets[0].frame({ type: 'broadcast', event_seq: 101 }); // Cannot consume the first hello's send action.
  sockets[0].frame(greeting);
  sockets[0].frame({ type: 'broadcast', event_seq: 6 });
  sockets[0].frame({ type: 'extension_ui_stream', event_seq: 100 });
  await drained(driver);
  assert.equal(sockets[0].hellos, 1); assert.equal(hydrated(), 1);
  sockets[0].state('offline');
  await drained(driver);
  assert.equal(model.connected, false); assert.equal(model.error, '');
  tick(449); await drained(driver); assert.equal(sockets.length, 1);
  tick(1); await drained(driver);
  assert.deepEqual(sockets[1].query.slice(1), [['event_stream', 's &+'], ['event_seq', '6']]);
  sockets[0].frame({ type: 'broadcast', event_seq: 222 });
  sockets[1].frame({ ...greeting, event_seq: 12, resumed: true });
  sockets[1].frame({ type: 'broadcast', event_seq: 7 });
  await drained(driver);
  assert.equal(sockets[1].hellos, 1); assert.equal(hydrated(), 1);
  await model.background(true);
  model.activateForeground(); await model.foregrounded();
  assert.equal(sockets.length, 2);
  await model.background(); model.activateForeground(); await model.foregrounded();
  assert.deepEqual(sockets[2].query.at(-1), ['event_seq', '7']);
  model.connection.retireSync();
  assert.equal(driver.active, false);
  await finish();
});

for (const pendingWrite of [false, true]) test(`offline cold start recovers exactly once (pending write: ${pendingWrite})`, async t => {
  const { tick, finish } = await setup(t);
  const { model, sockets } = connection(t);
  model.handleNetworkResilienceEvent('lost', false, false, false);
  await model.selectProfile(model.profile);
  const driver = model.connection.sync;
  sockets[0].state('offline');
  await drained(driver);
  model.navigationSaving = pendingWrite;
  model.handleNetworkResilienceEvent('available', true, true, false);
  await drained(driver);
  assert.equal(sockets.length, 2);
  assert.equal(model.connected, true);
  tick(1000); await drained(driver);
  assert.equal(sockets.length, 2, 'a retired timer cannot dial twice');
  model.connection.retireSync();
  await finish();
});

test('socket failure racing a path replacement cannot consume the only retry', async t => {
  const { tick, finish } = await setup(t);
  const { model, sockets } = connection(t);
  await model.selectProfile(model.profile);
  const driver = model.connection.sync;
  sockets[0].frame({ type: 'hello', hub_id: 'fixture', features: [], event_stream: 's', event_seq: 3 });
  await drained(driver);
  model.handleNetworkResilienceEvent('lost', false, false, false);
  model.handleNetworkResilienceEvent('available', true, true, false);
  sockets[0].state('offline');
  await drained(driver);
  assert.equal(driver.active, false);
  registerSyncCoreFactory(null);
  tick(1000); await turn();
  assert.equal(sockets.length, 2);
  assert.equal(model.connected, true);
  await finish();
});

for (const beforeForeground of [false, true]) test(`recover a silent retained voice socket (path up in background: ${beforeForeground})`, async t => {
  const { finish } = await setup(t);
  const { model, sockets } = connection(t);
  await model.selectProfile(model.profile);
  const driver = model.connection.sync;
  sockets[0].frame({ type: 'hello', hub_id: 'fixture', features: [], event_stream: 's', event_seq: 3 });
  await drained(driver);
  await model.background(true);
  model.handleNetworkResilienceEvent('lost', false, false, false);
  if (beforeForeground) model.handleNetworkResilienceEvent('available', true, true, false);
  await drained(driver);
  assert.equal(sockets.length, 1);
  model.activateForeground();
  if (!beforeForeground) model.handleNetworkResilienceEvent('available', true, true, false);
  await drained(driver);
  assert.equal(sockets.length, 2);
  assert.deepEqual(sockets[1].query.at(-1), ['event_seq', '3']);
  model.connection.retireSync();
  await finish();
});

test('bounded broadcast bursts preserve per-generation maxima across every hello and suspension', async t => {
  const { finish } = await setup(t);
  const driver = CoreSyncDriver.open({ retry: assert.fail, phase: assert.fail, fallback: assert.fail });
  let opening = socketOpening(await driver.step(connect));
  let seed = 0x51872;
  const draw = n => { seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0; return seed % n; };
  for (let round = 0; round < 32; round++) {
    const generation = opening.generation;
    const stream = 'stream-' + round;
    const start = draw(50);
    await driver.step(hello(generation, stream, start));
    let expected = start;
    for (let i = 0; i < 40; i++) {
      const seq = draw(200), stale = draw(5) === 1, privateFrame = draw(3) === 0;
      driver.note(stale ? generation - 1 : generation,
        syncFrameMeta({ type: privateFrame ? 'extension_ui_stream' : 'todos', event_seq: seq }));
      if (!stale && !privateFrame) expected = Math.max(expected, seq);
    }
    await driver.step({ kind: 'background' });
    opening = socketOpening(await driver.step({ kind: 'foreground' }));
    assert.deepEqual(opening.query.slice(1), [['event_stream', stream], ['event_seq', String(expected)]], `round ${round}`);
    assert.equal(opening.generation, generation + 2);
  }
  driver.close();
  await finish();
});

test('controller never resumes from a cached roster when hydration did not publish on the current route', async t => {
  const { tick, finish } = await setup(t);
  const { model, sockets } = connection(t);
  t.mock.method(Math, 'random', () => 0.5);
  model.sessionStore.hasLiveRoster = () => false;
  model.sessionsReady = true;
  await model.selectProfile(model.profile, true);
  const driver = model.connection.sync;
  sockets[0].frame({ type: 'hello', hub_id: 'fixture', features: [], event_stream: 's', event_seq: 98 });
  await drained(driver);
  sockets[0].state('offline');
  await drained(driver);
  tick(450); await drained(driver);
  assert.equal(sockets[1].query, undefined);
  model.connection.retireSync();
  await finish();
});

for (const failure of ['absent', 'open', 'start']) test(`controller falls back to TypeScript on ${failure}`, async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  if (failure !== 'absent') registerSyncCoreFactory(() => ({
    open() { if (failure === 'open') throw new Error('unavailable'); }, now: () => 0,
    async sync() { throw new Error('failed'); }, close() {}
  }));
  t.after(() => registerSyncCoreFactory(null));
  const { model, sockets } = connection(t);
  await model.selectProfile(model.profile);
  assert.equal(model.connection.sync, null);
  assert.equal(sockets[0].query, undefined);
  sockets[0].frame({ type: 'hello', hub_id: 'fixture', features: [] });
  assert.equal(sockets[0].hellos, 1);
  sockets[0].state('offline');
  t.mock.timers.tick(999); await turn(); assert.equal(sockets.length, 1);
  t.mock.timers.tick(1); await turn(); assert.equal(sockets.length, 2);
});
