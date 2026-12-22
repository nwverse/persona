import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { scopeKey, sessionCapabilities } from '../entry/src/main/ets/core/Domain.ts';

// Run the actual ArkTS forward, storage and receipt paths without installing global loader hooks.
const read = name => readFileSync(new URL(`../entry/src/main/ets/models/${name}.ets`, import.meta.url), 'utf8');
function compile(body, names, deps = {}) {
  const js = stripTypeScriptTypes(body.replace(/^import .*;$/gm, '').replace(/^export /gm, '').replace(/@(ObservedV2|Trace)\s*/g, ''));
  return new Function(...Object.keys(deps), `${js}\nreturn {${names}};`)(...Object.values(deps));
}
const { Wire } = compile(read('Wire').match(/export class Wire \{[^]*?^}/m)[0], 'Wire');
const { ChatDraftStore, draftForwardRows } = compile(read('ChatDraftStore'), 'ChatDraftStore,draftForwardRows', { Wire });
const { PhoneChatForward } = compile(read('PhoneChatForward'), 'PhoneChatForward', {
  Wire, util: { generateRandomUUID: randomUUID }, withSourceContext: (text, refs) => JSON.parse(refs).contexts[0].msg + ':' + text
});
const client = read('ClientModel');
function method(name) {
  return client.match(new RegExp(`^  (?:private )?${name}\\([^]*?^  }`, 'm'))[0];
}
function fixture() {
  const timers = [], data = new Map();
  const services = { Wire, ChatDraftStore, draftForwardRows, setTimeout: fn => timers.push(fn) };
  const { ForwardTransferCleanup } = compile(read('ForwardTransferCleanup'), 'ForwardTransferCleanup', services);
  const { Owner } = compile(`class Owner {${['forwardDirectory', 'composerSession', 'capabilities', 'canForwardTo',
    'async receiveForward', 'draftContexts', 'async select'].map(method).join('\n')}}`, 'Owner', { ...services, ForwardTransferCleanup, scopeKey, sessionCapabilities });
  const local = {
    epoch: 1, revision() { return this.epoch; }, accepts(key, epoch) { return this.epoch === epoch; },
    async get(k) { return data.get(k) || ''; }, async put(k, v) { data.set(k, v); }, async keys(prefix) { return [...data.keys()].filter(k => k.startsWith(prefix)); },
    async remove(key, epoch, expected) { if (this.accepts(key, epoch) && expected === data.get(key)) data.delete(key); },
    async updateRecords(key, epoch, values, remove, current, expected) {
      assert.ok(current() && this.accepts(key, epoch));
      if (expected) for (const [k, v] of expected) assert.equal(data.get(k), v);
      if (remove.length && this.failCleanup) throw Error('storage unavailable');
      for (const [k, v] of values) data.set(k, v);
      for (const k of remove) data.delete(k);
    }
  };
  const row = { id: 'created', machine: 'desktop', manager: 'work', group: 'one', kind: 'session', state: 'idle', data: () => ({}) };
  const profile = { id: 'one', manager: 'work' };
  const scope = () => scopeKey({ groupId: profile.id, managerId: profile.manager });
  const target = JSON.stringify([scope(), row.kind, row.machine, row.id]);
  const owner = Object.assign(new Owner(), {
    profile, local, connected: true, selected: { id: 'elsewhere' }, views: new Map(), sessions: [], machines: [], conversations: [],
    scope, generation: 1, selectionGeneration: 0, chatVisibilityRevision: 0, echoedMessages: new Set(),
    cancelDraftTimer() {}, async persistDraft() {}, closeTranscript() {}, releaseTerminal() {}, clearPendingDecisions() {},
    feedbackChanged() {}, async restoreOutbox() {}, async loadOfflineQueueForCurrentChat() {}, messaging: { flushDeferredWithdrawnRestore() {} },
    async restoreCachedTranscript() {}, applyPendingShareDraft() {}, isChat: () => true, connectionGeneration: () => 1, owns: (g, s) => g === 1 && s === scope(),
    target() { return this.selected === row ? target : 'elsewhere'; }, imageLimits: () => ({ requestBytes: 4000000 }), draftTimer: -1,
    draft: '', sourceContext: '', draftRevision: '', repo() { return this.repository; }
  });
  const forward = new PhoneChatForward();
  const ready = forward.newDraft = { transfer: randomUUID(), refs: [{ kind: 'forward', msg: 'first' }],
    images: [{ item: 'first', id: randomUUID(), mime: 'image/png', data: 'AAEC'.repeat(35000) }] };
  const store = new ChatDraftStore(local);
  const run = (visible = () => false) => forward.afterNew(owner, row, ready, 'my note', () => true, visible);
  return { owner, row, ready, forward, local, data, timers, run, store, target, ForwardTransferCleanup, services };
}

test('108 forward: accept the scoped create result before directory refresh, never reopen stale picker or override revoked rights', async () => {
  const { owner, row, run, ready, forward } = fixture();
  assert.equal(owner.canForwardTo(row, true, true), false);
  const accepted = candidate => owner.canForwardTo(candidate, true, true, 'created');
  assert.ok(accepted(row));
  for (const patch of [{ manager: 'foreign' }, { group: 'foreign' }, { kind: 'conversation' }, { machine: '' }]) assert.ok(!accepted({ ...row, ...patch }));
  for (const policy of [{ read_only: true }, { deleted: true }, { archived: true }, { capabilities: { send: false } }]) {
    owner.sessions = [{ ...row, data: () => policy }];
    assert.ok(!accepted(row));
  }
  owner.sessions = [];
  owner.machines = [{ id: row.machine, data: () => ({ online: false }) }];
  assert.ok(!accepted(row));
  owner.machines = [{ id: row.machine, data: () => ({ online: true }) }];
  let sent = 0;
  owner.repository = { async send(to, text, id, context, images, admit) {
    sent++; assert.equal(to, row); assert.equal(text, 'first:my note'); assert.equal(id, ready.transfer);
    assert.equal(images[0].data, ready.images[0].data); assert.ok(admit());
  } };
  await run();
  assert.equal(sent, 1); assert.equal(owner.selected.id, 'elsewhere'); assert.equal(forward.newDraft, undefined);
});

test('108 forward: detached HTTP and local rejection restore only the accepted draft, including note and chunked photos', async () => {
  for (const error of [Object.assign(Error('rejected'), { status: 422 }), Error('local failure')]) {
    const { owner, ready, run, forward, target, store } = fixture();
    const another = { refs: [], images: [] };
    if (error.status) forward.newDraft = another;
    await store.save(target, { text: 'keep', context: '', revision: 'before' });
    owner.repository = { async send() { throw error; } };
    await assert.rejects(run(), error);
    const saved = await store.read(target);
    assert.equal(saved.text, 'keep\n\nmy note');
    assert.equal(draftForwardRows(saved.context).length, 1);
    assert.equal((await store.forwardedImages(target, saved.context, 4, () => true))[0].data, ready.images[0].data);
    assert.equal(owner.selected.id, 'elsewhere'); assert.equal(owner.draft, '');
    assert.equal(forward.newDraft, error.status ? another : undefined);
  }
});

test('108 forward: a computer going offline during rejection cannot strand the accepted draft or bypass revoked rights', async () => {
  for (const revoked of [false, true]) {
    const { owner, row, ready, forward, run, store, target } = fixture();
    owner.repository = { async send() {
      forward.clearNew();
      owner.machines = [{ id: row.machine, data: () => ({ online: false }) }];
      if (revoked) owner.sessions = [{ ...row, data: () => ({ read_only: true }) }];
      throw Object.assign(Error('rejected'), { status: 422 });
    } };
    await assert.rejects(run(), /rejected/);
    assert.equal(owner.canForwardTo(row, true, true, 'created'), false);
    const draft = await store.read(target);
    if (revoked) assert.equal(draft.context, '');
    else {
      assert.equal(draft.text, 'my note');
      assert.equal((await store.forwardedImages(target, draft.context, 4, () => true))[0].data, ready.images[0].data);
    }
  }
});

test('108 forward: uncertain writes never become retry drafts; retaining the tray when local recovery fails', async () => {
  for (const flags of [{ resultUnknown: true }, { resultPending: true }, {}]) {
    const { owner, run, ready, forward, local, target, store } = fixture();
    owner.repository = { async send() { throw Object.assign(Error('rejected'), flags); } };
    if (!Object.keys(flags).length) local.updateRecords = async () => { throw Error('disk full'); };
    await assert.rejects(run(), Object.keys(flags).length ? /rejected/ : /disk full/);
    assert.equal(forward.newDraft, ready); assert.equal((await store.read(target)).context, '');
  }
});

test('108 forward: acknowledged transfer disappears before failed cleanup and stays suppressed after a restart', async () => {
  const { owner, row, run, ready, local, store, target, data, timers, services, forward } = fixture();
  owner.selected = row;
  const older = { kind: 'forward', msg: 'older', local_transfer: 'other' };
  await store.save(target, { text: 'preserved', context: JSON.stringify({ contexts: [older] }), revision: 'older' });
  let visible = true, attempts = 0;
  const receive = owner.receiveForward.bind(owner);
  owner.receiveForward = async (...args) => { const ack = await receive(...args); visible = false; return ack; };
  owner.repository = { async send() { attempts++; } };
  local.failCleanup = true;
  local.put = async (k, v) => {
    if (k.includes(':delivered:')) assert.deepEqual(draftForwardRows(owner.sourceContext), [older]);
    data.set(k, v);
  };
  await run(() => visible);
  assert.equal(forward.newDraft, undefined); assert.equal(attempts, 1); assert.equal(timers.length, 1);
  const marker = [...data.keys()].find(k => k.endsWith(':delivered:' + ready.transfer));
  assert.ok(marker); assert.ok(!data.get(marker).includes(ready.images[0].data));
  assert.equal(owner.draft, 'preserved'); assert.deepEqual(draftForwardRows(owner.sourceContext), [older]);
  const cold = compile(read('ForwardTransferCleanup'), 'ForwardTransferCleanup', services).ForwardTransferCleanup;
  const saved = await store.read(target);
  assert.equal(draftForwardRows(saved.context).length, 2);
  await cold.restore(local, target, saved);
  assert.deepEqual(draftForwardRows(saved.context), [older]);
  await new Promise(resolve => setImmediate(resolve));
  assert.ok(data.has(marker)); local.failCleanup = false;
  await store.save(target, { ...saved, text: 'newer edit', revision: 'newer' });
  timers.splice(0).forEach(fn => fn());
  await new Promise(resolve => setImmediate(resolve));
  assert.ok(![...data.keys()].some(k => k.startsWith('draftmedia:')));
  assert.equal((await store.read(target)).text, 'newer edit'); assert.equal(attempts, 1);
});

test('108 forward: Forget and same-ID re-pair retire captured cleanup, including live suppression', async () => {
  const { owner, row, ready, local, store, target } = fixture();
  owner.selected = row;
  const acknowledge = await owner.receiveForward(row, ready.refs, ready.images, ready.transfer, () => true, true, 'created');
  local.epoch++;
  assert.equal(await acknowledge(), false);
  assert.equal(owner.sourceContext, (await store.read(target)).context); assert.ok(owner.sourceContext);
});


test('108 forward: a racing restore cannot republish a transfer whose cleanup finished during the read', async () => {
  const { owner, row, ready, local, target } = fixture();
  const acknowledge = await owner.receiveForward(row, ready.refs, ready.images, ready.transfer, () => true, true, 'created');
  const gate = Promise.withResolvers(), entered = Promise.withResolvers(), get = local.get.bind(local);
  let draftReads = 0;
  local.get = async k => {
    if (k === 'draft:' + target) draftReads++;
    if (k.endsWith(':delivered:' + ready.transfer)) { entered.resolve(); await gate.promise; }
    return get(k);
  };
  const opening = owner.select(row, false);
  await entered.promise;
  await acknowledge();
  gate.resolve();
  await opening;
  assert.ok(draftReads >= 3);
  assert.equal(owner.sourceContext, '');
});

test('108 forward: startup replays delivered obligations with colon-bearing transfer IDs and no live view', async () => {
  const { owner, row, ready, local, data, target, store, services } = fixture();
  ready.transfer = 'transfer:delivered:part';
  const acknowledge = await owner.receiveForward(row, ready.refs, ready.images, ready.transfer, () => true, true, 'created');
  local.failCleanup = true;
  await acknowledge();
  assert.ok([...data.keys()].some(k => k.endsWith(':delivered:' + encodeURIComponent(ready.transfer))));
  local.failCleanup = false;
  const cold = compile(read('ForwardTransferCleanup'), 'ForwardTransferCleanup', services).ForwardTransferCleanup;
  await cold.resume(local);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal((await store.read(target)).context, '');
  assert.ok(![...data.keys()].some(k => k.startsWith('draftmedia:')));
});
