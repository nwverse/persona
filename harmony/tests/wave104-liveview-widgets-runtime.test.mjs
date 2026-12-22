import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { buildCardUri, parseCardUri, widgetRouteParams } from '../entry/src/main/ets/core/CardRoutes.ts';
import { buildMeetingLiveViewSpec, parseLiveViewOpenRoute, reconcileMeetingStateAtTime } from '../entry/src/main/ets/core/FleetLiveState.ts';
import { encodeHomeShortcutRoute, parseHomeLaunchWant } from '../entry/src/main/ets/core/HomeShortcuts.ts';
import { parseXiaoYiWant } from '../entry/src/main/ets/core/XiaoYiRoutes.ts';
import { parseLockScreenState } from '../entry/src/main/ets/core/LockScreenLiveFormState.ts';
import { buildWidgetCardsSnapshot, toCardFormBindingObject, WIDGET_FORM_LIMIT } from '../entry/src/main/ets/core/WidgetCards.ts';
import { buildWidgetSnapshot, countdownMs, elapsedSinceMs } from '../entry/src/main/ets/core/WidgetSnapshot.ts';

const base = 1_800_000_000_000;
const rows = new Map(), mirror = new Map(), updates = [], views = [];
let tx, beforeWrite, beforeWant, rejectUpdates = false, failOpen = false;
const db = {
  beginTransaction() { tx = new Map(rows); },
  commit() { rows.clear(); for (const pair of tx) rows.set(...pair); tx = undefined; },
  rollBack() { tx = undefined; },
  async executeSql(sql, args) {
    if (!sql.startsWith('INSERT')) return;
    tx.set(...args);
    if (beforeWrite) await beforeWrite();
  },
  async querySql(_sql, [key]) {
    const data = tx ?? rows;
    return { goToFirstRow: () => data.has(key), getString: () => data.get(key), close() {} };
  }
};
globalThis.__wave104 = {
  db, mirror, updates, views,
  open() { if (failOpen) throw new Error('unavailable'); return db; },
  update(view) { if (rejectUpdates) throw new Error('denied'); views.push(view); },
  async want(info) { if (beforeWant) await beforeWant(); return info.wants[0]; }
};
globalThis.LocalStorage = class extends Map { setOrCreate(k, v) { this.set(k, v); } };
const kits = new Map([
  ['@kit.AbilityKit', `export const common = {}, Want = {}, bundleManager = { BundleFlag: {}, getBundleInfoForSelfSync: () => ({ name: 'test' }) },
    wantAgent = { OperationType: {}, WantAgentFlags: {}, getWantAgent: mock.want };`],
  ['@kit.LiveViewKit', `export class LiveViewLockScreenExtensionAbility {} export class LiveViewCardExtensionAbility {}
    export const liveViewManager = { LayoutType: { LAYOUT_TYPE_CUSTOM: 100 }, ExtensionType: {}, LineType: {}, IndicatorType: {},
      CapsuleType: {}, LifeCycleMode: {}, isLiveViewEnabled: async () => true,
      startLiveView: async view => mock.views.push(view), updateLiveView: async view => mock.update(view), stopLiveView: async () => {} };`],
  ['@kit.ArkData', `export const relationalStore = { SecurityLevel: {}, getRdbStore: async () => mock.open() },
    preferences = { getPreferences: async () => ({ getSync: k => mock.mirror.get(k) ?? '', put: async (k,v) => mock.mirror.set(k,v), flush: async () => {} }),
      getPreferencesSync: () => ({ getSync: k => mock.mirror.get(k) ?? '' }) };`],
  ['@kit.PushKit', 'export const pushService = {};'],
  ['@kit.FormKit', `export class FormExtensionAbility {} export const formInfo = {}, formBindingData = { createFormBindingData: o => o },
    formProvider = { updateForm: async (id, data) => mock.updates.push({ id, data }) };`],
  ['../design/Strings', 'export const tr = k => k, Strings = {};']
]);
registerHooks({
  resolve(specifier, context, next) {
    if (kits.has(specifier)) return { url: 'wave104:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('wave104:')) return { format: 'module', shortCircuit: true,
      source: 'const mock = globalThis.__wave104;\n' + kits.get(url.slice(8)) };
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});
const { parsePushPayload } = await import('../entry/src/main/ets/platform/NativePushKit.ets');
const { NativeLiveView } = await import('../entry/src/main/ets/platform/NativeLiveView.ets');
const { default: LockAbility } = await import('../entry/src/main/ets/liveview/PersonaLiveViewLockScreenAbility.ets');
const { default: CardAbility } = await import('../entry/src/main/ets/liveview/PersonaLiveViewCardAbility.ets');
const { syncWidgetSnapshot, clearWidgetSnapshot } = await import('../entry/src/main/ets/platform/NativeFormSync.ets');
const { widgetSharedStore, WIDGET_VALUE_LIMIT } = await import('../entry/src/main/ets/platform/WidgetSharedStore.ets');
const meeting = (id, startMs) => ({ id, startMs, endMs: startMs + 900_000, title: 'Private planning', provider: 'Meet',
  autoJoinEnabled: true, allDay: false, isPrivate: false });
const live = (id, startsAtMs) => ({ meetingId: id, startsAtMs, endsAtMs: startsAtMs + 900_000, phase: 'live',
  title: 'Private planning', provider: 'Meet', autoJoinEnabled: true, participantCount: 2, lockDetails: true, elapsedMs: 7 });
function controller(t) {
  const lv = new NativeLiveView();
  lv.enabled = lv.lockDetails = true;
  lv.setCustomCardEnabled(true);
  views.length = 0;
  t.after(async () => { beforeWant = undefined; await lv.stopMeeting(); await lv.stopRecording(); await lv.stopNow(); });
  return lv;
}

test('jitter, suspended refresh, repeated samples and clock rollback never accumulate timer ticks', () => {
  const start = base + 300_000;
  const cards = buildWidgetCardsSnapshot({ meetings: [meeting('one', start)], nowMs: base });
  let state = live('one', start);
  const strings = { liveTitle: 'Live', capsuleLive: 'Live', capsuleUpcoming: 'Soon', upcomingTitle: 'Soon', autoJoinBadge: 'Auto' };
  for (const offset of [-301_019, -204_100, -1, 0, 3017, 3017, 90_888, -903, 118_007]) {
    const now = start + offset;
    state = reconcileMeetingStateAtTime(state, now, 8888);
    assert.equal(state.elapsedMs, Math.max(0, offset));
    assert.equal(buildMeetingLiveViewSpec(state, strings, now).timerElapsedMs, Math.max(0, offset));
    const binding = toCardFormBindingObject('PersonaWidgetCard', cards, '2*4', now);
    assert.equal(binding.remainingMs, Math.max(0, -offset));
    assert.equal(binding.elapsedMs, Math.max(0, offset));
    assert.equal(binding.targetEpochMs, start);
    const quick = toCardFormBindingObject('QuickRecordWidget', cards, '2*2', now, start);
    assert.equal(quick.recordingElapsedMs, Math.max(0, offset));
    assert.equal(binding.nextMeetingCountdown, offset >= 0 ? 'LIVE' : offset === -301019 ? '5m' : offset === -204100 ? '3m' : '<1m');
  }
  assert.equal(countdownMs(NaN, base), 0);
  assert.equal(elapsedSinceMs(base, Infinity), 0);
  assert.equal(countdownMs(start, start + 1), 0);
});

test('recording resamples after WantAgent creation; paused elapsed time stays frozen', async t => {
  const lv = controller(t);
  let now = base;
  t.mock.method(Date, 'now', () => now);
  beforeWant = () => { now += 701; };
  const state = { phase: 'recording', startedAtMs: base - 5000, elapsedMs: 45, topic: 'Private planning',
    statusText: 'transcript snippet', recordingId: 'rec', lockScreenRedacted: true };
  for (const delta of [0, 1456, 48590, -7100]) {
    now = base + delta;
    assert.equal(await lv.startOrUpdateRecording(state, now), true);
    assert.equal(views.at(-1).timer.time, Math.max(0, 5701 + delta));
    assert.doesNotMatch(JSON.stringify(views.at(-1)), /Private planning|transcript snippet/);
  }
  await lv.startOrUpdateRecording({ ...state, phase: 'paused' }, base + 90_000);
  assert.equal(views.at(-1).timer.time, 45);
  assert.equal(views.at(-1).timer.isPaused, true);
});

test('late calendar responses, direct edits and end events cannot replace pending or published B', async t => {
  const lv = controller(t);
  const a = meeting('a', base - 20_000), b = meeting('b', base - 100);
  const sync = (items, revision) => lv.syncMeetingsFromSchedule(items, base, 'hub', 'mgr', revision);
  await sync([a], lv.reserveMeetingRevision());
  const late = lv.reserveMeetingRevision();
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  beforeWant = () => { entered.resolve(); return gate.promise; };
  const publishing = sync([a, b], lv.reserveMeetingRevision());
  await entered.promise;
  const stale = live('a', a.startMs);
  const send = state => lv.startOrUpdateMeeting(state, base + 200, 'hub', 'mgr');
  const attempts = [send(stale), send({ ...stale, phase: 'ended' }), sync([], late)];
  gate.resolve();
  assert.equal(await publishing, true);
  assert.deepEqual(await Promise.all(attempts), [false, false, false]);
  assert.equal(await sync([a], lv.reserveMeetingRevision()), false);
  assert.equal(await send(stale), false);
  assert.equal(lv.meetingState.meetingId, 'b');
  assert.equal(views.length, 2);
  assert.ok(views[1].sequence > views[0].sequence);
  const params = views[1].liveViewData.primary.clickAction.parameters;
  assert.equal(JSON.parse(parseLiveViewOpenRoute(params).routeJson).meetingId, 'b');
  assert.equal(parseLiveViewOpenRoute({ ...params, manager: 'foreign' }).kind, 'none');
  assert.equal(await send({ ...live('b', b.startMs), revision: late }), false);
  assert.equal(await send({ ...live('a', base + 50), revision: 9 }), true, 'a recurring ID with a fresh start is a new occurrence');
});

test('a failed replacement cannot prevent a fresh revocation of the still-visible meeting', async t => {
  const lv = controller(t);
  const a = meeting('a', base - 3000), b = meeting('b', base - 1000);
  assert.equal(await lv.syncMeetingsFromSchedule([a], base, 'hub', 'mgr', 1), true);
  rejectUpdates = true;
  try { assert.equal(await lv.syncMeetingsFromSchedule([b], base, 'hub', 'mgr', 2), false); }
  finally { rejectUpdates = false; }
  assert.match(JSON.stringify(views.at(-1)), /Private planning/);
  await lv.syncMeetingsFromSchedule([{ ...a, isPrivate: true }], base, 'hub', 'mgr', 3);
  assert.doesNotMatch(JSON.stringify(views.at(-1)), /Private planning/);
});

test('background push lock flag persists through the same owner’s local session fallback', async t => {
  const lv = controller(t);
  const fleet = { phase: 'working', working: 1, items: [{ id: 'mac/task', kind: 'working', title: 'Private planning' }] };
  const model = { profile: { id: 'hub', manager: 'mgr' }, machineName: () => 'mac', assistantReplyWorking: () => false,
    sessions: [{ kind: 'session', id: 'task', machine: 'mac', state: 'working', title: 'Private planning', data: () => ({}) }] };
  const parsed = parsePushPayload('BACKGROUND', { data: JSON.stringify({ locked: true, data: { fleet } }) });
  await lv.receiveFleetEvent(model, parsed.fleet, base);
  await lv.syncFromModel(model, base + 61000);
  await lv.setLockDetails(true);
  assert.doesNotMatch(JSON.stringify(views), /Private planning/);
  await lv.receiveFleetEvent(model, { locked: false, fleet }, base + 122000);
  assert.match(JSON.stringify(views.at(-1)), /Private planning/);
});

test('locked projections allow only counts, time, phase and safe action indicators, even with details opted in', async t => {
  const lv = controller(t);
  const privateText = 'Private planning participant@example.com transcript snippet confirm transfer';
  const params = { lockDetails: true, meetingTitle: privateText, statusLabel: privateText, subtitle: privateText,
    command: privateText, title: privateText, item0: privateText, topic: privateText, status: privateText, meetingPhase: 'upcoming',
    mode: 'meeting', phase: 'upcoming', working: '8', needsYou: '2', autoJoin: '1', targetEpochMs: String(base) };
  for (const mask of [{ locked: true }, { lockScreenRedacted: true }]) {
    const projected = parseLockScreenState({ ...params, ...mask });
    assert.equal(projected.redacted, true);
    assert.equal(projected.autoJoin, true);
    assert.equal(projected.targetEpochMs, base);
    assert.equal(projected.pendingCount, 2);
    assert.equal(projected.canApproveOnLockScreen, false);
    const card = new CardAbility().onRender({ ...params, ...mask }).storage;
    assert.equal(card.get('working'), '8');
    assert.equal(card.get('autoJoin'), '1');
    await lv.startOrUpdateMeeting({ ...live('item', base - 4000), ...mask, title: privateText }, base, 'hub', 'mgr');
    assert.doesNotMatch(JSON.stringify([projected, [...card], views.at(-1)]), /planning|participant@|snippet|transfer/);
  }
  let storage;
  new LockAbility().onSessionCreate({ parameters: params }, { loadContent: (_, value) => { storage = value; } });
  const raw = storage.get('lockScreenStateJson');
  assert.doesNotMatch(raw, /planning|participant@|snippet|transfer/);
  assert.equal(parseLockScreenState(JSON.parse(raw)).redacted, true);
  await lv.receiveFleetEvent({ profile: { id: 'hub', manager: 'mgr' } }, { locked: true, fleet: {
    phase: 'needsYou', needsYou: 1, items: [{ id: 'mac/one', kind: 'permission', title: privateText, detail: privateText }]
  } }, base);
  assert.doesNotMatch(JSON.stringify(views.at(-1)), /planning|participant@|snippet|transfer/);
});

// Execute the FormKit router methods, not just an independently assembled URI.
function launch(form, method, args, extra) {
  const source = readFileSync(new URL(`../entry/src/main/ets/widget/pages/${form}.ets`, import.meta.url), 'utf8');
  const methods = source.slice(source.indexOf('  private '), source.search(/^  (?:@Builder|build\()/m));
  let posted;
  const Card = new Function('widgetRouteParams', 'postCardAction', stripTypeScriptTypes(`class Card {\n${methods}\n}`) + '\nreturn Card;')(
    widgetRouteParams, (_, action) => { posted = action; });
  Object.assign(new Card(), { profileId: 'hub', managerId: 'mgr', topAgentProfile: 'hub', topAgentManager: 'mgr', ...extra })[method](...args);
  assert.equal(posted.abilityName, 'EntryAbility');
  return posted.params;
}

test('all five cards preserve scoped routes through cold and warm Want ingestion', () => {
  for (const [form, method, args, extra, dest] of [
    ['AgentsPulseWidget', 'openTopAgent', [], { topAgentMachine: 'mac', topAgentSession: 's/1' }, 'session'],
    ['PersonaWidgetCard', 'openRoute', ['hero'], { nextMeetingPhase: 'live', nextMeetingId: 'm-1' }, 'meetings'],
    ['QuickRecordWidget', 'launchAction', ['recording', true], {}, 'recording'],
    ['TodosInteractiveWidget', 'openTodo', ['t-1'], {}, 'todos'],
    ['UsageComputersWidget', 'openDestination', ['machines'], {}, 'machines']
  ]) {
    const params = launch(form, method, args, extra);
    for (const action of [undefined, 'ohos.want.action.home']) {
      const route = JSON.parse(encodeHomeShortcutRoute(parseHomeLaunchWant(action, params)));
      assert.deepEqual([route.dest, route.profile, route.manager], [dest, 'hub', 'mgr']);
      const deep = parseXiaoYiWant(params.personaCardUri, {});
      assert.equal(deep.dest, route.dest);
      assert.equal(deep.manager, route.manager);
      assert.equal(deep.todoId, route.todoId || '');
      if (dest === 'session') assert.equal(route.session, 's/1');
      if (dest === 'meetings') assert.equal(route.meetingId, 'm-1');
      if (dest === 'todos') assert.equal(route.todoId, 't-1');
      if (dest === 'recording') assert.equal(route.autoStart, true);
    }
  }
});

test('native occurrence identifiers survive round trips without admitting arbitrary emails', () => {
  const event = '3/42@1797897600000';
  const route = parseHomeLaunchWant('', widgetRouteParams('TodosInteractiveWidget', 'meetings', 'hub', 'mgr', event));
  assert.equal(route.meetingId, event);
  const fallback = parseHomeLaunchWant('', widgetRouteParams('PersonaWidgetCard', 'meetings', 'hub', 'mgr', 'participant@example.com'));
  assert.deepEqual([fallback.meetingId, fallback.profile, fallback.manager], ['', 'hub', 'mgr']);
});

test('foreign, malformed, ambiguous, unowned and credential-bearing routes fail closed', () => {
  const widget = 'persona://open/widget/PersonaWidgetCard?dest=meetings';
  const liveUri = 'persona://open/liveview?dest=meetings';
  for (const suffix of ['&dest=agents', '&profile=%ZZ', '&manager=m', '&profile=hub&profile=other', '&token=x',
    '&profile=hub%0A', '&profile=hub%2526token%253Dx', '&profile=sk-abcdefghijk', '&profile=u%40example.com',
    '&machine=mac', '&meetingId=one', '&profile=hub&meetingId=..%2Fprivate', '#dest=session', '&autoStart=1']) {
    assert.equal(parseHomeLaunchWant('', { personaCardUri: widget + suffix }), undefined, suffix);
    assert.equal(parseLiveViewOpenRoute({ personaCardUri: liveUri + suffix }).kind, 'none', suffix);
    assert.equal(parseXiaoYiWant(widget + suffix, { personaDest: 'assistant' }), undefined);
  }
  for (const uri of ['https://widget/PersonaWidgetCard?dest=meetings', 'persona://open/widget/Fake?dest=agents',
    'persona://open/widget/QuickRecordWidget?dest=machines', 'persona://open/liveview@other?dest=agents', 'persona://open?dest=agents',
    'persona://open/liveview?dest=share', 'persona://open/widget/liveview?dest=meetings', 'persona://open/widget/AgentsPulseWidget?dest=session']) {
    assert.equal(parseCardUri(uri, 'widget'), undefined);
    assert.equal(parseCardUri(uri, 'liveview'), undefined);
  }
  assert.equal(parseHomeLaunchWant('', { personaCardUri: widget, personaWidgetDest: 'recording' }), undefined);
  assert.equal(parseLiveViewOpenRoute({ dest: 'agents', uri: 'https://other.invalid' }).kind, 'none');
  assert.equal(buildCardUri('liveview', { dest: 'meetings', profile: 'token=hidden' }), '');
  assert.equal(buildCardUri('liveview', { dest: 'agents', token: 'hidden' }), 'persona://open/liveview?dest=agents');
});

test('bounded snapshots, form fanout and stale WAL transaction rollback survive a concurrent clear', async () => {
  rows.clear(); mirror.clear(); updates.length = 0;
  rows.set('form_ids', JSON.stringify(['__proto__', 'constructor', ...Array.from({ length: 150 }, (_, i) => `form-${i}`)]));
  const cards = buildWidgetCardsSnapshot({ profileId: 'hub', managerId: 'mgr', nowMs: base });
  const summary = buildWidgetSnapshot({ workingCount: 9, updatedAt: base });
  await syncWidgetSnapshot({}, summary, { ...cards, arbitrary: 'must not persist' });
  assert.equal(updates.length, WIDGET_FORM_LIMIT);
  assert.ok(updates.every(row => row.id.startsWith('form-')));
  assert.doesNotMatch(rows.get('cards_snapshot'), /must not persist/);
  await assert.rejects(widgetSharedStore.putMany({}, { snapshot: 'x'.repeat(WIDGET_VALUE_LIMIT + 1) }), /too_large/);
  const entered = Promise.withResolvers(), gate = Promise.withResolvers();
  beforeWrite = () => { beforeWrite = undefined; entered.resolve(); return gate.promise; };
  const stale = syncWidgetSnapshot({}, buildWidgetSnapshot({ workingCount: 99 }), cards);
  await entered.promise;
  const clear = clearWidgetSnapshot({}, 'hub');
  gate.resolve();
  await Promise.all([stale, clear]);
  assert.equal(JSON.parse(rows.get('snapshot')).workingCount, 0);
  assert.equal(mirror.get('snapshot'), rows.get('snapshot'));
  assert.equal(JSON.parse(mirror.get('cards_snapshot')).profileId, '');
  assert.ok(!updates.some(row => row.data.workingCount === 99));
  assert.equal(updates.at(-1).data.workingCount, 0);
});

test('a failed clear suppresses the stale mirror and WAL snapshots until a fresh owner commits', async () => {
  const cards = buildWidgetCardsSnapshot({ profileId: 'old', nowMs: base });
  await syncWidgetSnapshot({}, buildWidgetSnapshot({ workingCount: 4 }), cards);
  widgetSharedStore.resetForTests();
  failOpen = true;
  try { await clearWidgetSnapshot({}, 'old'); } finally { failOpen = false; }
  assert.equal(widgetSharedStore.readSyncMirror({}, 'cards_snapshot'), '');
  assert.equal((await widgetSharedStore.getMany({}, ['cards_snapshot'])).cards_snapshot, '');
  await syncWidgetSnapshot({}, buildWidgetSnapshot({ workingCount: 2 }), buildWidgetCardsSnapshot({ profileId: 'new' }));
  assert.equal(JSON.parse(widgetSharedStore.readSyncMirror({}, 'cards_snapshot')).profileId, 'new');
});
