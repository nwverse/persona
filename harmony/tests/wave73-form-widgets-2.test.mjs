import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';

const formMock = {
  store: new Map(),
  updated: []
};
globalThis.__wave73FormMock = formMock;

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.AbilityKit') return { url: 'w73:ability', shortCircuit: true };
    if (specifier === '@kit.FormKit') return { url: 'w73:form', shortCircuit: true };
    if (specifier === '../formability/PersonaFormAbility') return { url: 'w73:formability', shortCircuit: true };
    if (specifier === './WidgetSharedStore') return { url: 'w73:store', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(fileURLToPath(candidate))) {
          return { url: candidate.href, shortCircuit: true };
        }
      }
    }
    if (
      context.parentURL?.startsWith('file://') &&
      (specifier.startsWith('./') || specifier.startsWith('../')) &&
      !/\.(ts|mts|cts|ets|js|mjs|cjs|json)$/.test(specifier)
    ) {
      const candidate = new URL(`${specifier}.ts`, context.parentURL);
      if (existsSync(fileURLToPath(candidate))) {
        return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w73:ability') return { format: 'module', shortCircuit: true, source: 'export const common = {};' };
    if (url === 'w73:form') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const m = globalThis.__wave73FormMock;
          export const formBindingData = { createFormBindingData: (o) => ({ data: o }) };
          export const formProvider = { async updateForm(id, b) { m.updated.push({ id, b }); } };
        `
      };
    }
    if (url === 'w73:formability') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const WIDGET_FORM_DIMS_KEY = 'form_dims';
          export const WIDGET_FORM_IDS_KEY = 'form_ids';
          export const WIDGET_PREFS_NAME = 'persona_widget_store';
          export const WIDGET_SNAPSHOT_KEY = 'snapshot';
        `
      };
    }
    if (url === 'w73:store') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const m = globalThis.__wave73FormMock;
          export const widgetSharedStore = {
            async get(_c, k) { return m.store.get(k) || ''; },
            async getMany(_c, ks) { const o = {}; for (const k of ks) o[k] = m.store.get(k) || ''; return o; },
            async update(_c, ks, fn) {
              const cur = {}; for (const k of ks) cur[k] = m.store.get(k) || '';
              const res = fn(cur);
              for (const [k, v] of Object.entries(res.writes || {})) m.store.set(k, v);
              return res.result;
            }
          };
        `
      };
    }
    if (url.endsWith('.ets')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw) };
    }
    return next(url, context);
  }
});

const {
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  applyOptimisticTodoToggle,
  buildWidgetCardsSnapshot,
  defaultWidgetCardsSnapshot,
  extractSafeWidgetProvider,
  formatWidgetMeetingCountdown,
  parseWidgetCardsSnapshot,
  reconcileWidgetMeetingAtTime,
  serializeWidgetCardsSnapshot,
  toCardFormBindingObject,
  toOverviewWidgetBindingObject,
  updateWidgetCardsBackgroundMeta
} = await import('../entry/src/main/ets/core/WidgetCards.ts');
const { buildWidgetSnapshot, defaultWidgetSnapshot } = await import('../entry/src/main/ets/core/WidgetSnapshot.ts');
const { encodeHomeShortcutRoute, parseHomeLaunchWant } = await import('../entry/src/main/ets/core/HomeShortcuts.ts');
const { buildWidgetCardsSnapshotFromModel, syncWidgetSnapshot } = await import('../entry/src/main/ets/platform/NativeFormSync.ets');

const BASE = new URL('../entry/src/main/', import.meta.url);
const readText = (rel) => readFileSync(new URL(rel, BASE), 'utf8');
const readJson = (rel) => JSON.parse(readText(rel));

test('Wave 73: Swarm pulse projection, uncapped active count, single vs multi-swarm deep-link fencing', () => {
  const now = 1_700_000_000_000;
  const single = buildWidgetCardsSnapshot({
    profileId: 'hub-a',
    managerId: 'mgr-a',
    swarms: [
      { machine: 'mac-studio', session: 's-1', swarmId: 'sw-1', title: 'Release Squad', active: true, workingCount: 2, waitingCount: 1, totalCount: 4, doneThreads: 3, totalThreads: 6 },
      { machine: 'mac-mini', session: 's-2', swarmId: 'sw-2', title: 'Idle Squad', active: false, workingCount: 0, waitingCount: 0, totalCount: 2, doneThreads: 2, totalThreads: 2 }
    ],
    nowMs: now
  });
  assert.equal(single.swarmActiveCount, 1);
  assert.equal(single.swarmWorkingCount, 2);
  assert.equal(single.swarmWaitingCount, 1);
  assert.equal(single.swarmTotalCount, 4);
  assert.equal(single.swarmProgress, 50);
  assert.equal(single.swarmTitle, 'Release Squad');
  assert.equal(single.swarmMachine, 'mac-studio');
  assert.equal(single.swarmSession, 's-1');

  const multi = buildWidgetCardsSnapshot({
    profileId: 'hub-a',
    managerId: 'mgr-a',
    swarms: [
      { machine: 'mac-1', session: 's-1', swarmId: 'sw-1', title: 'Squad 1', active: true, workingCount: 1, waitingCount: 0, totalCount: 2, doneThreads: 1, totalThreads: 4 },
      { machine: 'mac-2', session: 's-2', swarmId: 'sw-2', title: 'Squad 2', active: true, workingCount: 2, waitingCount: 1, totalCount: 3, doneThreads: 2, totalThreads: 4 }
    ],
    nowMs: now
  });
  assert.equal(multi.swarmActiveCount, 2);
  assert.equal(multi.swarmWorkingCount, 3);
  assert.equal(multi.swarmWaitingCount, 1);
  assert.equal(multi.swarmTotalCount, 5);
  assert.equal(multi.swarmProgress, 38);
  assert.equal(multi.swarmMachine, '', 'multi-swarm must clear single session route');
  assert.equal(multi.swarmSession, '', 'multi-swarm must clear single session route');

  // Sensitive Swarm title redacted cleanly
  const redactedSwarm = buildWidgetCardsSnapshot({
    swarms: [
      { machine: 'mac-1', session: 's-1', swarmId: 'sw-sec', title: '{"access_token":"secretValue123"}', active: true, workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1 }
    ],
    nowMs: now
  });
  assert.equal(redactedSwarm.swarmTitle, '');
  assert.doesNotMatch(JSON.stringify(redactedSwarm), /secretValue123/);
});

test('Wave 73: Next Meeting selection, fail-closed privacy, conflicting duplicate IDs, provider allowlist & countdown', () => {
  const now = 1_700_000_000_000;
  assert.equal(extractSafeWidgetProvider('https://zoom.us/j/12345?pwd=secret'), 'Zoom');
  assert.equal(extractSafeWidgetProvider('https://teams.microsoft.com/l/meetup-join/abc'), 'Teams');
  assert.equal(extractSafeWidgetProvider('https://meet.google.com/abc-defg-hij'), 'Google Meet');
  assert.equal(extractSafeWidgetProvider('https://vc.feishu.cn/j/123'), 'Feishu');
  assert.equal(extractSafeWidgetProvider('Room 301, 123 Main St'), '');

  // Priority: live > starting_soon > upcoming, ignoring all-day & malformed ends
  const liveSnap = buildWidgetCardsSnapshot({
    meetings: [
      { id: 'allday', title: 'Holiday', provider: 'Zoom', startMs: now - 1000, endMs: now + 86_400_000, allDay: true, autoJoinEnabled: false, isPrivate: false },
      { id: 'badend', title: 'Inverted', provider: 'Zoom', startMs: now - 1000, endMs: now - 5000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'soon-1', title: 'Design Sync', provider: 'https://zoom.us/j/999?pwd=hide', startMs: now + 300_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: true, isPrivate: false },
      { id: 'live-1', title: 'Standup', provider: 'https://meet.google.com/xyz', startMs: now - 120_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: true, isPrivate: false }
    ],
    nowMs: now
  });
  assert.equal(liveSnap.nextMeetingId, 'live-1');
  assert.equal(liveSnap.nextMeetingPhase, 'live');
  assert.equal(liveSnap.nextMeetingTitle, 'Standup');
  assert.equal(liveSnap.nextMeetingProvider, 'Google Meet');
  assert.equal(liveSnap.nextMeetingAutoJoin, true);
  assert.equal(liveSnap.nextMeetingRedacted, false);
  assert.equal(formatWidgetMeetingCountdown('live', now - 120_000, now + 1_800_000, now), 'LIVE');

  // Missing isPrivate fails closed; private entry redacts title & provider
  const privSnap = buildWidgetCardsSnapshot({
    meetings: [
      { id: 'm-miss', title: 'Confidential Board', provider: 'https://zoom.us/j/1', startMs: now + 600_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false }
    ],
    nowMs: now
  });
  assert.equal(privSnap.nextMeetingPhase, 'starting_soon');
  assert.equal(privSnap.nextMeetingRedacted, true);
  assert.equal(privSnap.nextMeetingTitle, '');
  assert.equal(privSnap.nextMeetingProvider, '');
  assert.doesNotMatch(JSON.stringify(privSnap), /Confidential Board|Zoom/);

  // Sensitive title redacts BOTH title and provider
  const secSnap = buildWidgetCardsSnapshot({
    meetings: [
      { id: 'm-sec', title: '{"password":"exampleValue123"}', provider: 'Zoom', startMs: now + 600_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ],
    nowMs: now
  });
  assert.equal(secSnap.nextMeetingRedacted, true);
  assert.equal(secSnap.nextMeetingTitle, '');
  assert.equal(secSnap.nextMeetingProvider, '');
  assert.doesNotMatch(JSON.stringify(secSnap), /exampleValue123|Zoom/);

  // Conflicting duplicate meeting IDs fail closed regardless of ordering
  const pubEntry = { id: 'm-dup', title: 'DupSecret', provider: 'Zoom', startMs: now + 120_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false };
  const privEntry = { id: 'm-dup', title: 'DupSecret', provider: 'Zoom', startMs: now + 180_000, endMs: now + 2_400_000, allDay: false, autoJoinEnabled: false, isPrivate: true };
  for (const order of [[pubEntry, privEntry], [privEntry, pubEntry]]) {
    const dup = buildWidgetCardsSnapshot({ meetings: order, nowMs: now });
    assert.equal(dup.nextMeetingRedacted, true);
    assert.equal(dup.nextMeetingTitle, '');
    assert.equal(dup.nextMeetingProvider, '');
  }

  // Unknown-end bounded to 1h
  const oldNull = buildWidgetCardsSnapshot({
    meetings: [
      { id: 'old-null', title: 'Stale Null End', provider: 'Zoom', startMs: now - 2 * 3_600_000, endMs: null, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ],
    nowMs: now
  });
  assert.equal(oldNull.nextMeetingPhase, 'none');

  // Time reconciliation: upcoming -> starting_soon -> live -> none
  const upSnap = buildWidgetCardsSnapshot({
    meetings: [
      { id: 'm-time', title: 'Architecture Sync', provider: 'Zoom', startMs: now + 25 * 60_000, endMs: now + 55 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ],
    nowMs: now
  });
  assert.equal(upSnap.nextMeetingPhase, 'upcoming');
  assert.equal(formatWidgetMeetingCountdown('upcoming', upSnap.nextMeetingStartsAtMs, upSnap.nextMeetingEndsAtMs, now), '25m');
  assert.equal(reconcileWidgetMeetingAtTime(upSnap, now + 12 * 60_000).nextMeetingPhase, 'starting_soon');
  assert.equal(reconcileWidgetMeetingAtTime(upSnap, now + 25 * 60_000).nextMeetingPhase, 'live');
  const exp = reconcileWidgetMeetingAtTime(upSnap, now + 55 * 60_000);
  assert.equal(exp.nextMeetingPhase, 'none');
  assert.equal(exp.nextMeetingId, '');
  assert.equal(exp.nextMeetingTitle, '');
  assert.equal(formatWidgetMeetingCountdown('upcoming', upSnap.nextMeetingStartsAtMs, upSnap.nextMeetingEndsAtMs, now + 55 * 60_000), '');
  assert.equal(formatWidgetMeetingCountdown('upcoming', now + 30_000, now + 600_000, now), '<1m');
  assert.equal(formatWidgetMeetingCountdown('upcoming', now + 135 * 60_000, now + 180 * 60_000, now), '2h 15m');
});

test('Wave 73: snapshot round-trip, legacy v1 compat, optimistic toggle & background meta preservation, bindings & legacy fallback', () => {
  const now = 1_700_000_000_000;
  const full = buildWidgetCardsSnapshot({
    profileId: 'hub-1',
    managerId: 'mgr-1',
    todos: [{ id: 't-1', title: 'Ship Wave 73', done: false, urgent: true, dueDate: '', dueAt: '', stage: '', state: 'open' }],
    swarms: [{ machine: 'mac', session: 's-1', swarmId: 'sw-1', title: 'Core Swarm', active: true, workingCount: 2, waitingCount: 0, totalCount: 3, doneThreads: 1, totalThreads: 2 }],
    meetings: [{ id: 'm-1', title: 'Launch Review', provider: 'Feishu', startMs: now + 600_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: true, isPrivate: false }],
    todayTokens: 12_500,
    nowMs: now
  });

  // Round-trip serialization
  const parsed = parseWidgetCardsSnapshot(serializeWidgetCardsSnapshot(full));
  assert.equal(parsed.swarmActiveCount, 1);
  assert.equal(parsed.swarmTitle, 'Core Swarm');
  assert.equal(parsed.nextMeetingId, 'm-1');
  assert.equal(parsed.nextMeetingPhase, 'starting_soon');
  assert.equal(parsed.nextMeetingProvider, 'Feishu');

  // Legacy v1 JSON without Swarm/Meeting fields parses safely
  const legacyV1 = parseWidgetCardsSnapshot(JSON.stringify({ version: 1, needsYouCount: 2, workingCount: 1, openTodos: 3 }));
  assert.equal(legacyV1.swarmActiveCount, 0);
  assert.equal(legacyV1.nextMeetingPhase, 'none');
  assert.equal(legacyV1.needsYouCount, 2);

  // Optimistic todo toggle preserves Swarm & Meeting fields
  const toggled = applyOptimisticTodoToggle(full, [], 't-1', now + 1000);
  assert.equal(toggled.changed, true);
  assert.equal(toggled.snapshot.swarmTitle, 'Core Swarm');
  assert.equal(toggled.snapshot.nextMeetingId, 'm-1');

  // Background meta update preserves Swarm & Meeting fields and reconciles expired meetings
  const bgActive = updateWidgetCardsBackgroundMeta(full, 1, 2, now + 300_000);
  assert.equal(bgActive.reconcilePendingCount, 2);
  assert.equal(bgActive.swarmTitle, 'Core Swarm');
  assert.equal(bgActive.nextMeetingId, 'm-1');
  const bgExp = updateWidgetCardsBackgroundMeta(full, 0, 0, now + 3_600_000);
  assert.equal(bgExp.nextMeetingPhase, 'none');
  assert.equal(bgExp.swarmTitle, 'Core Swarm');

  // Form bindings across all 5 forms
  const overview = toCardFormBindingObject('PersonaWidgetCard', full, '4*4', now);
  assert.equal(overview.dimension, '4*4');
  assert.equal(overview.swarmWorkingCount, 2);
  assert.equal(overview.nextMeetingCountdown, '10m');
  assert.equal(overview.nextMeetingAutoJoin, true);

  const todosB = toCardFormBindingObject('TodosInteractiveWidget', full, '2*4', now);
  assert.equal(todosB.nextMeetingId, 'm-1');
  assert.equal(todosB.nextMeetingCountdown, '10m');

  const agentsB = toCardFormBindingObject('AgentsPulseWidget', full, '2*2', now);
  assert.equal(agentsB.dimension, '2*2');
  assert.equal(agentsB.swarmActiveCount, 1);
  assert.equal(agentsB.swarmMachine, 'mac');

  const quickB = toCardFormBindingObject('QuickRecordWidget', full, '2*2', now);
  assert.equal(quickB.swarmActiveCount, 1);
  assert.equal(quickB.nextMeetingPhase, 'starting_soon');

  // toOverviewWidgetBindingObject falls back to legacy ONLY when cards.updatedAt === 0 && legacy.updatedAt > 0
  const legacyOnly = buildWidgetSnapshot({ needsYouCount: 7, workingCount: 3, unreadCount: 2, topTitle: 'Legacy Alert', todayTokens: '5K', openTodos: 4, updatedAt: now, demoMode: false });
  const mergedFallback = toOverviewWidgetBindingObject(legacyOnly, defaultWidgetCardsSnapshot(), '2*4', now);
  assert.equal(mergedFallback.needsYouCount, 7);
  assert.equal(mergedFallback.topTitle, 'Legacy Alert');

  const mergedCardsWin = toOverviewWidgetBindingObject(legacyOnly, full, '4*4', now);
  assert.equal(mergedCardsWin.needsYouCount, 0);
  assert.equal(mergedCardsWin.swarmTitle, 'Core Swarm');
});

test('Wave 73: HomeShortcuts meetings routing, secret rejection & NativeFormSync owner-scoped extraction', async () => {
  const route = parseHomeLaunchWant('', {
    personaWidgetDest: 'meetings',
    meetingId: 'mtg-42',
    profile: 'hub-a',
    manager: 'mgr-a'
  });
  assert.ok(route);
  assert.equal(route.dest, 'meetings');
  assert.equal(route.meetingId, 'mtg-42');
  assert.equal(route.profile, 'hub-a');
  assert.equal(route.manager, 'mgr-a');
  assert.equal(JSON.parse(encodeHomeShortcutRoute(route)).meetingId, 'mtg-42');

  // Sensitive credential in meetingId stripped
  const badRoute = parseHomeLaunchWant('', {
    personaWidgetDest: 'meetings',
    meetingId: '{"password":"secretValue123"}'
  });
  assert.equal(badRoute.meetingId, '');

  // NativeFormSync extracts Swarm and ONLY same-scope meetings
  const now = Date.now();
  const swarmRow = {
    kind: 'session', id: 's-1', machine: 'mac-a', session: 's-1', title: 'Swarm Alpha', state: 'working',
    data: () => ({ swarm: { present: true, swarm_id: 'sw-1', title: 'Swarm Alpha', active: true, working_count: 2, waiting_count: 0, worker_count: 3, done_threads: 1, total_threads: 4 } })
  };
  const meetingObj = {
    id: 'm-scope', title: 'Team Demo', provider: 'Zoom', startMs: now + 300_000, endMs: now + 1_800_000,
    allDay: false, autoJoinEnabled: false, isPrivate: false
  };
  const makeModel = (scope) => ({
    profile: { id: 'hub-a', manager: 'mgr-a' },
    demo: false,
    directoryReady: true,
    directorySessions: [swarmRow],
    sessions: [swarmRow],
    todos: [],
    machines: [],
    messages: [],
    unresolvedWrites: [],
    todayTokens: 0,
    widgetMeetings: [meetingObj],
    widgetMeetingsScope: scope
  });

  const matched = buildWidgetCardsSnapshotFromModel(makeModel('hub-a\u0000mgr-a\u00000'));
  assert.equal(matched.swarmActiveCount, 1);
  assert.equal(matched.swarmTitle, 'Swarm Alpha');
  assert.equal(matched.nextMeetingId, 'm-scope');
  assert.equal(matched.nextMeetingTitle, 'Team Demo');

  const mismatched = buildWidgetCardsSnapshotFromModel(makeModel('hub-b\u0000mgr-b\u00000'));
  assert.equal(mismatched.nextMeetingPhase, 'none', 'cross-scope meetings must never leak into active hub snapshot');

  // syncWidgetSnapshot pushes Wave 73 PersonaWidgetCard binding
  formMock.store.clear();
  formMock.updated.length = 0;
  formMock.store.set(WIDGET_STORE_FORM_IDS_KEY, JSON.stringify(['f1']));
  formMock.store.set(WIDGET_STORE_FORM_DIMS_KEY, JSON.stringify({ f1: '4*4' }));
  formMock.store.set(WIDGET_STORE_FORM_NAMES_KEY, JSON.stringify({ f1: 'PersonaWidgetCard' }));
  await syncWidgetSnapshot({}, defaultWidgetSnapshot(), matched);
  assert.equal(formMock.updated.length, 1);
  assert.equal(formMock.updated[0].b.data.swarmTitle, 'Swarm Alpha');
  assert.equal(formMock.updated[0].b.data.nextMeetingId, 'm-scope');
});

test('Wave 73: form_config.json 2*2 AgentsPulse, 4-locale i18n parity & UI governance control-count guardrails', () => {
  const formCfg = readJson('resources/base/profile/form_config.json');
  const agentsForm = formCfg.forms.find((f) => f.name === 'AgentsPulseWidget');
  assert.ok(agentsForm);
  assert.deepEqual(agentsForm.supportDimensions, ['2*2', '2*4']);

  const requiredKeys = [
    'widget_swarm_label',
    'widget_meeting_live',
    'widget_meeting_join',
    'widget_meeting_redacted',
    'widget_meeting_auto_join'
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const json = readJson(`resources/${locale}/element/penkit_widgets_shortcuts.json`);
    const map = new Map(json.string.map((e) => [e.name, e.value]));
    for (const k of requiredKeys) {
      assert.ok(map.get(k)?.trim(), `${locale} missing key ${k}`);
    }
  }

  // Exact control-count baselines (no new Button / onClick AST nodes)
  const limits = {
    'ets/widget/pages/PersonaWidgetCard.ets': { buttons: 1, clicks: 5 },
    'ets/widget/pages/TodosInteractiveWidget.ets': { buttons: 2, clicks: 5 },
    'ets/widget/pages/AgentsPulseWidget.ets': { buttons: 1, clicks: 4 }
  };
  for (const [rel, max] of Object.entries(limits)) {
    const src = readText(rel);
    const btnCount = (src.match(/Button\(/g) || []).length;
    const clickCount = (src.match(/\.onClick\(/g) || []).length;
    assert.ok(btnCount <= max.buttons, `${rel}: Button count ${btnCount} > ${max.buttons}`);
    assert.ok(clickCount <= max.clicks, `${rel}: onClick count ${clickCount} > ${max.clicks}`);
    const codeOnly = src.replace(/\/\/[^\n]*/g, '').replace(/\/\*[\s\S]*?\*\//g, '');
    assert.doesNotMatch(codeOnly, /minFontScale|maxFontScale/, `${rel}: ArkUI Form cards must not use minFontScale/maxFontScale`);
  }
});
