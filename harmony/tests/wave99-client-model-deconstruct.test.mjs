import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ClientConnectionController } = await import('../entry/src/main/ets/models/ClientConnectionController.ets');
const { ClientSessionStore } = await import('../entry/src/main/ets/models/ClientSessionStore.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const createClient = testFixture(ClientModel, stopClientTimers);

function fixture(id = 'workspace') {
  const model = createClient();
  model.profile = new HubProfile(id, '', 'https://primary.example.com/');
  model.profile.manager = 'work';
  model.profile.hubId = id;
  model.profiles = [model.profile];
  return model;
}

function session(id, machine = 'first', data = {}) {
  const row = new ResourceRow(id, id, 'session');
  row.machine = machine;
  row.session = id;
  row.raw = JSON.stringify(data);
  return row;
}

test('Wave 99: the observable façade delegates to both real controllers', () => {
  const source = readFileSync(new URL('../entry/src/main/ets/models/ClientModel.ets', import.meta.url), 'utf8');
  assert.ok(source.trimEnd().split('\n').length < 8500);
  assert.match(source, /@ObservedV2\s+export class ClientModel/);
  for (const field of ['connected', 'sessions', 'conversations', 'machines', 'managers']) {
    assert.match(source, new RegExp(`@Trace ${field}:`));
  }
  const model = fixture();
  assert.ok(model.connection instanceof ClientConnectionController);
  assert.ok(model.sessionStore instanceof ClientSessionStore);
  for (const [delegate, methods] of [
    ['connection', ['selectProfile', 'scheduleReconnect', 'background', 'foregrounded']],
    ['sessionStore', ['refresh', 'publishDirectory', 'mergeArchivedSearchRow', 'setConversationArchived']]
  ]) {
    for (const method of methods) {
      assert.match(source, new RegExp(` ${method}\\([^\\n]*?\\{\\s+(?:return )?this\\.${delegate}\\.${method}\\(`));
    }
  }
});

test('Wave 99: public event callbacks retain the owning model as their receiver', () => {
  const model = fixture();
  const received = [];
  model.setDeviceEvents(function (payload) { received.push([this, JSON.parse(payload).type]); });
  model.setCallEvents(function (type, data) { received.push([this, type, data.type]); });
  model.event(JSON.stringify({ type: 'tool_call' }));
  model.event(JSON.stringify({ type: 'urgent_call' }));
  assert.equal(received.length, 2);
  assert.equal(received[0][0], model);
  assert.equal(received[1][0], model);
  assert.equal(received[0][1], 'tool_call');
  assert.deepEqual(received[1].slice(1), ['urgent_call', 'urgent_call']);
});

test('Wave 99: a failed automatic route is deferred for the next dial without rewriting the profile', async t => {
  const model = fixture();
  const profile = model.profile;
  profile.pin = 'B'.repeat(43);
  profile.addresses = ['https://backup.example.com/'];
  model.vault = { async get() { return 'synthetic'; } };
  const attempted = [];
  globalThis.clientTestTransports = attempted;
  globalThis.clientTestRequest = async () => { throw new Error('offline'); };
  t.after(() => { delete globalThis.clientTestTransports; delete globalThis.clientTestRequest; });
  await model.selectProfile(profile, true);
  assert.equal(model.error, 'offline');
  assert.notEqual(model.reconnectTimer, -1);
  await model.selectProfile(profile, true);
  assert.deepEqual(attempted.map(config => config.baseUrl), ['https://primary.example.com/', 'https://backup.example.com/']);
  assert.equal(profile.baseUrl, 'https://primary.example.com/');
});

test('Wave 99: retry gates, backoff, and stale generation or manager callbacks', t => {
  const model = fixture();
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const calls = [];
  model.selectProfile = async (profile, keep) => { calls.push([profile.id, keep]); };
  for (const [field, value] of [['foreground', false], ['hubCompat', 'appTooOld'], ['pairingRequired', true],
    ['reconnectPaused', true], ['error', 'cloudflare_access_required']]) {
    const original = model[field];
    model[field] = value;
    model.scheduleReconnect();
    assert.equal(model.reconnectTimer, -1, field);
    model[field] = original;
  }
  model.scheduleReconnect();
  model.generation++;
  t.mock.timers.tick(1000);
  assert.equal(model.reconnectTimer, -1);
  model.scheduleReconnect();
  model.profile.manager = 'other';
  t.mock.timers.tick(2000);
  assert.equal(model.reconnectTimer, -1);
  model.scheduleReconnect();
  model.scheduleReconnect();
  t.mock.timers.tick(3999);
  assert.deepEqual(calls, []);
  t.mock.timers.tick(1);
  assert.deepEqual(calls, [['workspace', true]]);
});

test('Wave 99: background keep-alive is suspended only while still in background', async () => {
  const model = fixture();
  const events = [];
  model.repository = { close() { events.push('close'); } };
  model.ssh.stop = () => events.push('stop');
  model.selectProfile = async () => { events.push('resume'); };
  await model.background(true);
  assert.equal(model.foreground, false);
  assert.deepEqual(events, []);
  model.suspendBackgroundTransport();
  assert.deepEqual(events, ['stop', 'close']);
  await model.foregrounded();
  assert.equal(model.foreground, true);
  model.suspendBackgroundTransport();
  assert.deepEqual(events, ['stop', 'close', 'resume']);
});

test('Wave 99: conversation lookup preserves first-match legacy order and replaces snapshot indexes', () => {
  const model = fixture();
  const first = session('chat'), legacy = session('chat', ''), second = session('chat', 'second');
  for (const row of [first, legacy, second]) row.kind = 'conversation';
  model.conversations = [first, legacy, second];
  assert.equal(model.revisionConversationRow(session('chat')), first);
  assert.equal(model.revisionConversationRow(session('chat', 'second')), legacy);
  assert.equal(model.revisionConversationRow(session('chat', '')), first);
  model.conversations = [second, first];
  assert.equal(model.revisionConversationRow(session('chat', 'second')), second);
  assert.equal(model.revisionConversationRow(session('chat', 'missing')), undefined);
  const row = session('chat');
  model.sessions = [row];
  const key = model.target(row);
  assert.equal(model.cachedSessionByTarget(key), row);
  const replacement = session('chat');
  model.sessions = [replacement];
  assert.equal(model.cachedSessionByTarget(key), replacement);
  model.profile.manager = 'other';
  assert.equal(model.cachedSessionByTarget(key), undefined);
  assert.equal(model.cachedSessionByTarget(model.target(row)), replacement);
});

test('Wave 99: archive search is isolated, and stale snapshots cannot retire newer optimistic edits', () => {
  const model = fixture();
  const store = model.sessionStore;
  const row = session('active'), other = session('active', 'other');
  const original = [row, other];
  model.sessions = original;
  const rawRecord = { session_id: 'archived', machine_id: 'first' };
  const hit = model.mergeArchivedSearchRow({ rawRecord, archived: true, session_id: 'archived', machine_id: 'first' });
  assert.equal(hit.data().archived, true);
  assert.equal(rawRecord.archived, undefined);
  assert.equal(model.sessions, original);
  const before = store.optimisticArchiveEpoch;
  model.setConversationArchived('first', 'active', true);
  assert.equal(model.sessions[0].data().archived, true);
  assert.equal(model.sessions[1], other);
  store.reconcileOptimisticArchiveSnapshot(before, [], []);
  assert.equal(store.applyOptimisticArchiveState([row])[0].data().archived, true);
  const confirmed = session('active', 'first', { archived: true });
  assert.equal(store.applyOptimisticArchiveState([confirmed])[0], confirmed);
  assert.equal(store.applyOptimisticArchiveState([row])[0], row);
  model.setConversationArchived('first', 'active', true);
  store.reconcileOptimisticArchiveSnapshot(store.optimisticArchiveEpoch, [], []);
  assert.equal(store.applyOptimisticArchiveState([row])[0], row);
});

test('Wave 99: withdrawn queue summaries survive omission but not an explicit clear or machine change', () => {
  const model = fixture();
  const previous = session('chat', 'first', { withdrawn_queued_ids: ['queued'] });
  const incoming = session('chat'), other = session('chat', 'second');
  const cleared = session('chat', 'first', { withdrawn_queued_ids: [] });
  const result = model.preserveWithdrawnQueuedSummaries([previous], [incoming, other, cleared]);
  assert.deepEqual(result[0].data().withdrawn_queued_ids, ['queued']);
  assert.equal(incoming.data().withdrawn_queued_ids, undefined);
  assert.equal(result[1], other);
  assert.equal(result[2], cleared);
});

test('Wave 99: directory reconciles eligible views, projects offline copies and excludes deleted and assistant rows', () => {
  const root = fixture(), child = fixture('secondary');
  root.profiles = [root.profile, child.profile];
  root.views.set(child.scope(), child);
  child.directoryParent = root;
  root.connected = true;
  root.sessions = [session('visible'), session('gone', 'first', { deleted: true }), session('assistant', 'first', { assistant: true })];
  child.connected = false;
  child.sessions = [session('remote')];
  child.sessions[0].state = 'working';
  child.machines = [new ResourceRow('second', 'Computer', 'machine')];
  child.publishDirectory();
  assert.deepEqual(root.directorySessions.map(row => row.id), ['visible', 'remote']);
  assert.equal(root.directorySessions[1].state, 'offline');
  assert.equal(child.sessions[0].state, 'working');
  assert.equal(root.directoryMachines[0].group, child.profile.id);
  const published = root.directorySessions;
  root.publishDirectory();
  assert.equal(root.directorySessions, published);
  root.forgettingProfiles.add(child.profile.id);
  root.publishDirectory();
  assert.deepEqual(root.directorySessions.map(row => row.id), ['visible']);
  assert.deepEqual(root.directoryMachines, []);
});
