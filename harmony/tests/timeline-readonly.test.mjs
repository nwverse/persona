import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, existsSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.endsWith('.so')) return { url: 'timeline-readonly-so:' + specifier, shortCircuit: true };
    if (specifier.startsWith('@kit.')) return { url: 'timeline-readonly-kit:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('timeline-readonly-so:')) return { format: 'module', shortCircuit: true, source: 'export default undefined;' };
    if (url.startsWith('timeline-readonly-kit:')) return { format: 'module', shortCircuit: true, source: `
      export const common = {};
      export const bundleManager = { getBundleInfoForSelf() { return { name: 'com.example.persona' }; } };
      export const cert = {};
      export const cryptoFramework = {};
      export const deviceInfo = {};
      export const hilog = { debug(){}, info(){}, warn(){}, error(){} };
      export const i18n = { getSystemLanguage() { return 'en-US'; } };
      export const rcp = {};
      export const socket = {};
      export const connection = {};
      export const relationalStore = {};
      export const util = {
        TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
        generateRandomUUID: () => 'synthetic-id',
      };
      export const tr = key => key;
      export const url = { URL: { parseURL: value => new URL(value) } };
      export const segment = encodeURIComponent;
      export const withSourceContext = text => text;
      export const messageDisplay = text => text;
      export const nativeNotifications = { async clear(){}, features() { return ['elicitation']; } };
    ` };
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  },
});

const {
  effectiveTimelineForFormFactor,
  isTimelineEligibleConversation,
  resolveHarmonyTimelineReadPolicy,
  sessionHistorySupportsFoldClasses,
  timelineFoldClasses,
  transcriptFoldQueryParams,
} = await import('../entry/src/main/ets/core/TimelinePolicy.ts');
const {
  projectUnifiedBackgroundGroups,
  selectStandaloneServerFolds,
} = await import('../entry/src/main/ets/core/UnifiedBackgroundFold.ts');
const {
  ASSISTANT_TIMELINE_V1_FEATURE,
  UI_PLACEMENTS_FEATURE,
  UI_PLACEMENTS_TIMELINE_V1_FEATURE,
  UI_PLACEMENTS_TIMELINE_V2_FEATURE,
  decodePlacementRead,
  publicPlacementAccess,
} = await import('../entry/src/main/ets/core/UIPlacementsLegacyCompat.ts');
const { UIPlacementReads } = await import('../entry/src/main/ets/core/UIPlacementReads.ts');
const { TranscriptModel } = await import('../entry/src/main/ets/models/TranscriptModel.ets');

const OWNER = { kind: 'hub_public', hub_scope: 'hub-1', manager_id: 'public-owner' };

const EFFECTIVE_BUCKETS = [
  {
    scope: 'global',
    initial_disclosure: 'collapsed',
    grouping: 'adjacent',
    style: 'compact',
    entries: [
      { class_id: 'supervision', position: 'inside' },
      { class_id: 'patrol_followup', position: 'inside' },
      { class_id: 'mode_change', position: 'outside' },
    ],
  },
  {
    scope: 'harmony:compact',
    initial_disclosure: 'collapsed',
    grouping: 'same_class',
    style: 'card',
    entries: [
      { class_id: 'patrol_followup', position: 'inside' },
      { class_id: 'scheduled_task', position: 'inside' },
      { class_id: 'supervision', position: 'outside' },
    ],
  },
];

function adoptedRead(options = {}) {
  const raw = {
    layout: {
      owner: OWNER,
      revision: options.revision ?? 'rev-1',
      baseline: [],
      overrides: [],
      timeline: {
        adopted: options.adopted ?? true,
        baseline: [],
        overrides: [],
      },
    },
    recommendation: { digest: 'd-1', baseline: [] },
    effective_timeline: options.effectiveTimeline ?? EFFECTIVE_BUCKETS,
  };
  const read = decodePlacementRead(raw, OWNER);
  if (options.timelineV2 !== false) read.timelineV2 = true;
  return read;
}

const MAIN_SCOPE = { rowKind: 'conversation', isMain: true, isDirection: false };
const DIRECTION_SCOPE = { rowKind: 'conversation', isMain: false, isDirection: true };

// ---------------------------------------------------------------------------
// 1. Contract 2.3 activation gate & cross-manager history capability checks
// ---------------------------------------------------------------------------

test('activation requires ui_placements_timeline_v2, layout.timeline.adopted, history fold_classes, and valid scope', () => {
  const read = adoptedRead();

  // All conditions met on main conversation -> selects harmony:compact bucket.
  const mainCompact = resolveHarmonyTimelineReadPolicy(read, 'compact', true, MAIN_SCOPE);
  assert.ok(mainCompact);
  assert.equal(mainCompact.bucket.scope, 'harmony:compact');
  assert.equal(mainCompact.foldClasses, 'patrol_followup,scheduled_task');

  // Regular form factor falls back to global when harmony:regular and regular are absent.
  const mainRegular = resolveHarmonyTimelineReadPolicy(read, 'regular', true, MAIN_SCOPE);
  assert.ok(mainRegular);
  assert.equal(mainRegular.bucket.scope, 'global');
  assert.equal(mainRegular.foldClasses, 'patrol_followup,supervision');

  // Direction session is eligible.
  const direction = resolveHarmonyTimelineReadPolicy(read, 'compact', true, DIRECTION_SCOPE);
  assert.ok(direction);
  assert.equal(direction.foldClasses, 'patrol_followup,scheduled_task');

  // Missing v2 (v1 only or absent) -> falls back to legacy.
  assert.equal(resolveHarmonyTimelineReadPolicy(adoptedRead({ timelineV2: false }), 'compact', true, MAIN_SCOPE), undefined);

  // Not adopted -> falls back to legacy even when v2 and effective_timeline are present.
  assert.equal(resolveHarmonyTimelineReadPolicy(adoptedRead({ adopted: false }), 'compact', true, MAIN_SCOPE), undefined);

  // Target session's history Manager lacks fold_classes -> falls back to legacy.
  assert.equal(resolveHarmonyTimelineReadPolicy(read, 'compact', false, MAIN_SCOPE), undefined);

  // Full log, notification drawer, detached main background, and ordinary agent sessions are excluded.
  assert.equal(resolveHarmonyTimelineReadPolicy(read, 'compact', true, { ...MAIN_SCOPE, fullLog: true }), undefined);
  assert.equal(resolveHarmonyTimelineReadPolicy(read, 'compact', true, { ...MAIN_SCOPE, notificationDrawer: true }), undefined);
  assert.equal(resolveHarmonyTimelineReadPolicy(read, 'compact', true, { ...MAIN_SCOPE, detachMainBackground: true }), undefined);
  assert.equal(resolveHarmonyTimelineReadPolicy(read, 'compact', true, { rowKind: 'session', isMain: false, isDirection: false }), undefined);
  assert.equal(resolveHarmonyTimelineReadPolicy(read, 'compact', true, { rowKind: 'conversation', isMain: false, isDirection: false }), undefined);
  assert.equal(isTimelineEligibleConversation({ rowKind: 'conversation', isMain: false, isDirection: true }), true);
});

test('cross-manager capability check never inherits default manager history support for another manager', () => {
  const roster = [
    { id: 'default-mgr', online: true },
    { id: 'other-mgr', online: true },
    { id: 'capable-mgr', online: true, assistantTimelineV1: true },
    { id: 'offline-mgr', online: false, assistantTimelineV1: true },
  ];
  // Default manager uses hub hello feature when roster omits explicit flag.
  assert.equal(sessionHistorySupportsFoldClasses('default-mgr', 'default-mgr', 'default-mgr', roster, [ASSISTANT_TIMELINE_V1_FEATURE]), true);
  // Different manager without explicit capability flag fails closed even if default manager has assistant_timeline_v1.
  assert.equal(sessionHistorySupportsFoldClasses('other-mgr', 'other-mgr', 'default-mgr', roster, [ASSISTANT_TIMELINE_V1_FEATURE]), false);
  // Different manager WITH explicit capability succeeds.
  assert.equal(sessionHistorySupportsFoldClasses('capable-mgr', 'capable-mgr', 'default-mgr', roster, []), true);
  // Offline manager fails closed.
  assert.equal(sessionHistorySupportsFoldClasses('offline-mgr', 'offline-mgr', 'default-mgr', roster, [ASSISTANT_TIMELINE_V1_FEATURE]), false);
  // No assistant_timeline_v1 anywhere -> false.
  assert.equal(sessionHistorySupportsFoldClasses('default-mgr', 'default-mgr', 'default-mgr', roster, []), false);
});

test('publicPlacementAccess and UIPlacementReads negotiate timeline=1 and prevent v2 leakage on downgrade', async () => {
  const v2Hello = {
    hub_id: OWNER.hub_scope,
    ui_placements_owner: OWNER,
    features: [UI_PLACEMENTS_FEATURE, UI_PLACEMENTS_TIMELINE_V2_FEATURE],
  };
  const v1Hello = {
    hub_id: OWNER.hub_scope,
    ui_placements_owner: OWNER,
    features: [UI_PLACEMENTS_FEATURE, UI_PLACEMENTS_TIMELINE_V1_FEATURE],
  };
  const legacyHello = {
    hub_id: OWNER.hub_scope,
    ui_placements_owner: OWNER,
    features: [UI_PLACEMENTS_FEATURE],
  };

  assert.equal(publicPlacementAccess(v2Hello, OWNER.hub_scope)?.timeline, true);
  assert.equal(publicPlacementAccess(v2Hello, OWNER.hub_scope)?.timelineV2, true);
  assert.equal(publicPlacementAccess(v1Hello, OWNER.hub_scope)?.timeline, true);
  assert.equal(publicPlacementAccess(v1Hello, OWNER.hub_scope)?.timelineV2, undefined);
  assert.equal(publicPlacementAccess(legacyHello, OWNER.hub_scope)?.timeline, undefined);

  let current;
  const calls = [];
  const reads = new UIPlacementReads(value => { current = value; });
  const get = async (view, _resolvedHost, timeline) => {
    calls.push([view, Boolean(timeline)]);
    return {
      layout: { owner: OWNER, revision: 'r1', baseline: [], overrides: [], timeline: { adopted: true, baseline: [], overrides: [] } },
      recommendation: { digest: 'd', baseline: [] },
      effective_timeline: EFFECTIVE_BUCKETS,
    };
  };

  await reads.connect(v2Hello, OWNER.hub_scope, get);
  assert.equal(current.timelineV2, true);
  assert.equal(current.effectiveTimeline.length, 2);

  // Downgrade to v1: timelineV2 must be cleared and never leak from cache.
  await reads.connect(v1Hello, OWNER.hub_scope, get);
  assert.equal(current.timelineV2, undefined);

  // Downgrade to pre-timeline Hub: effectiveTimeline and timelineV2 are both absent.
  await reads.connect(legacyHello, OWNER.hub_scope, get);
  assert.equal(current.timelineV2, undefined);
  assert.equal(current.effectiveTimeline, undefined);
  assert.deepEqual(calls, [['', true], ['', true], ['', false]]);
});

// ---------------------------------------------------------------------------
// 2. Real read & render path: protected/failed/pending/running/unknown stay visible
// ---------------------------------------------------------------------------

test('real read & render pipeline keeps failed, pending, running, owner/protected, and unknown items standalone outside background groups', async () => {
  // Read side: timelineFoldClasses never emits protected, unknown, unregistered classes, or invalid policies into fold_classes.
  assert.equal(timelineFoldClasses({
    scope: 'harmony:compact',
    initial_disclosure: 'collapsed',
    grouping: 'adjacent',
    style: 'compact',
    entries: [
      { class_id: 'scheduled_task', position: 'inside' },
      { class_id: 'patrol_followup', position: 'inside' },
      { class_id: 'protected', position: 'inside' },
      { class_id: 'unknown', position: 'inside' },
      { class_id: 'future_class', position: 'inside' },
      { class_id: 'supervision', position: 'outside' },
    ],
  }), 'patrol_followup,scheduled_task');
  assert.equal(timelineFoldClasses({
    scope: 'harmony:compact',
    style: 'future_style',
    entries: [{ class_id: 'patrol_followup', position: 'inside' }],
  }), '');

  // Render side: when TranscriptModel delivers a server-folded page alongside failed, pending,
  // unpaired/in-progress, owner/protected, and unknown/unclassified items, the real HarmonyOS
  // grouping pass (projectUnifiedBackgroundGroups + selectStandaloneServerFolds) keeps every one
  // of those items outside background groups and independently visible.
  const serverFold = {
    id: 'fold:bg-1#0', seq: 10, role: 'assistant', kind: 'fold',
    fold: { through_seq: 12, through_id: '12#0', scope: 'background', rounds: 2, categories: [{ kind: 'patrol', count: 2 }] },
  };
  const ownerMessage = { id: '20#0', seq: 20, role: 'user', kind: 'text', text: 'Owner question' };
  const ownerReply = { id: '21#0', seq: 21, role: 'assistant', kind: 'text', text: 'Direct answer' };
  const failedNotice = { id: '22#0', seq: 22, role: 'assistant', kind: 'text', is_error: true, text: 'API Error: timeout' };
  const pendingApproval = { id: '23#0', seq: 23, role: 'assistant', kind: 'tool_use', tool_use_id: 'call-pending', tool_name: 'mcp_persona_ask_user' };
  const unknownItem = { id: '24#0', seq: 24, role: 'assistant', kind: 'text', text: 'Unclassified update' };
  const liveRunningTail = { id: '25#0', seq: 25, role: 'assistant', kind: 'text', text: 'Streaming live reply' };

  const { model } = transcriptFixture((path) => {
    if (path.includes('limit=80')) {
      return {
        items: [serverFold, ownerMessage, ownerReply, failedNotice, pendingApproval, unknownItem, liveRunningTail],
        history: 'h1',
        to_seq: 25,
        has_more: false,
      };
    }
    return { items: [], history: 'h1' };
  }, {
    backgroundFold: true,
    timeline: { foldClasses: 'patrol_followup', timelineMeta: true, policyKey: 'k1' },
  });

  await model.latest();
  const renderedItems = model.reducer.items;
  assert.deepEqual(renderedItems.map(i => i.id), ['fold:bg-1#0', '20#0', '21#0', '22#0', '23#0', '24#0', '25#0']);

  const groups = projectUnifiedBackgroundGroups(renderedItems, {
    running: true,
    active: { pendingToolUseIds: new Set(['call-pending']) },
  });
  const groupedItemIds = new Set();
  for (const g of groups) {
    if (g.collapsed) {
      for (const itemId of g.itemIds) groupedItemIds.add(itemId);
    }
  }
  for (const standaloneId of ['20#0', '21#0', '22#0', '23#0', '24#0', '25#0']) {
    assert.equal(groupedItemIds.has(standaloneId), false, `${standaloneId} must remain standalone outside collapsed background groups`);
  }
  const renderedFoldIds = new Set();
  for (const g of groups) {
    for (const fid of g.serverFoldIds) renderedFoldIds.add(fid);
  }
  assert.equal(renderedFoldIds.has('fold:bg-1#0') || selectStandaloneServerFolds(renderedItems, groups, renderedFoldIds).some(f => f.id === 'fold:bg-1#0'), true);
  await model.close();
});

// ---------------------------------------------------------------------------
// 3. Pagination anchors, incremental after_seq, range expansion, and policy changes
// ---------------------------------------------------------------------------

function transcriptFixture(handler, options) {
  const calls = [];
  const repository = {
    async call(path) { calls.push(path); return handler(path); },
    transport: { send() {} },
  };
  const model = new TranscriptModel(
    { machine: 'machine-one', session: 'conv-main', id: 'conv-main', kind: 'conversation' },
    repository,
    { async get() { return ''; }, async put() {} },
    'timeline-wire-test', () => {}, error => { throw error; },
    () => {}, () => {}, false, options,
  );
  return { model, calls };
}

test('adopted timeline sends timeline_meta=1 and fold_classes on latest and before_seq, never fold_background or on after_seq/range', async () => {
  const foldAtStart = {
    id: 'fold:tl-1#0', seq: 10, kind: 'fold', role: 'assistant',
    fold: { through_seq: 18, through_id: '18#0', scope: 'background', rounds: 2, categories: [{ kind: 'patrol', count: 2 }] },
  };
  const { model, calls } = transcriptFixture((path) => {
    if (path.includes('limit=80')) {
      return {
        items: [foldAtStart, { id: '20#0', seq: 20, role: 'user', kind: 'text', text: 'latest' }],
        history: 'h1', to_seq: 20, has_more: true,
      };
    }
    if (path.includes('before_seq=')) {
      return {
        items: [{ id: '5#0', seq: 5, role: 'user', kind: 'text', text: 'earlier' }],
        history: 'h1', has_more: false,
      };
    }
    if (path.includes('after_seq=')) {
      return {
        items: [{ id: '21#0', seq: 21, role: 'assistant', kind: 'text', text: 'incremental' }],
        history: 'h1', from_seq: 0, to_seq: 21, more_after: false,
      };
    }
    if (path.includes('from_seq=')) {
      return {
        items: [{ id: '11#0', seq: 11, role: 'assistant', kind: 'text', text: 'expanded' }],
        more: false,
      };
    }
    return { items: [] };
  }, {
    backgroundFold: true,
    timeline: { foldClasses: 'patrol_followup,scheduled_task', timelineMeta: true, policyKey: 'k1' },
  });

  // 1. Latest read uses fold_classes and timeline_meta, never fold_background.
  await model.latest();
  const latestPath = calls.find(p => p.includes('limit=80'));
  assert.ok(latestPath.includes('timeline_meta=1'), latestPath);
  assert.ok(latestPath.includes('fold_classes=patrol_followup,scheduled_task'), latestPath);
  assert.equal(latestPath.includes('fold_background'), false, latestPath);

  // 2. Older pagination uses the fold's opening seq (10) as before_seq anchor with the same fold_classes.
  await model.older();
  const olderPath = calls.find(p => p.includes('before_seq='));
  assert.ok(olderPath.includes('before_seq=10'), olderPath);
  assert.ok(olderPath.includes('timeline_meta=1'), olderPath);
  assert.ok(olderPath.includes('fold_classes=patrol_followup,scheduled_task'), olderPath);
  assert.equal(olderPath.includes('fold_background'), false, olderPath);
  // Items stay strictly ordered across the fold anchor without losing or duplicating seq 10.
  assert.deepEqual(model.reducer.items.map(i => i.seq), [5, 10, 20]);

  // 3. Incremental after_seq read (triggered via gap/receive or readPlanDetails) never sends fold_classes or fold_background.
  await model.readPlanDetails({ done: 0, total: 1, current: '', steps: [] }, () => true);
  const afterPath = calls.find(p => p.includes('after_seq='));
  assert.ok(afterPath, 'expected after_seq read');
  assert.equal(afterPath.includes('fold_classes'), false, afterPath);
  assert.equal(afterPath.includes('fold_background'), false, afterPath);

  // 4. On-demand background fold range expansion never sends fold_classes or fold_background.
  const expanded = await model.expandBackgroundFold('fold:tl-1#0');
  assert.equal(expanded.items.length, 1);
  const rangePath = calls.find(p => p.includes('from_seq='));
  assert.ok(rangePath.includes('from_seq=10&through_seq=18&fold_work=1'), rangePath);
  assert.equal(rangePath.includes('fold_classes'), false, rangePath);
  assert.equal(rangePath.includes('fold_background'), false, rangePath);
  await model.close();
});

test('all-outside adopted timeline omits both fold_classes and fold_background, and policy switch invalidates prefetched older page', async () => {
  // All-outside policy: foldClasses === '' must NOT fall back to fold_background=1.
  assert.equal(transcriptFoldQueryParams(true, { foldClasses: '', timelineMeta: true }), '&timeline_meta=1');
  // Legacy mode (timeline undefined): keeps fold_background=1.
  assert.equal(transcriptFoldQueryParams(true, undefined), '&fold_background=1');
  assert.equal(transcriptFoldQueryParams(false, undefined), '');

  const { model, calls } = transcriptFixture((path) => {
    if (path.includes('before_seq=')) {
      return { items: [{ id: '4#0', seq: 4, role: 'user', kind: 'text' }], history: 'h1', has_more: false };
    }
    return { items: [], history: 'h1' };
  }, {
    backgroundFold: true,
    timeline: { foldClasses: 'patrol_followup', timelineMeta: true, policyKey: 'k1' },
  });
  model.reducer.restore({
    items: [{ id: '10#0', seq: 10, role: 'user', kind: 'text' }],
    covered: 10, history: 'h1', hasMore: true, loadedOnce: true,
  });

  // Prefetch older page under policy k1.
  model.prefetchOlder(10);
  const firstOlderCalls = calls.filter(p => p.includes('before_seq=10'));
  assert.equal(firstOlderCalls.length, 1);
  assert.ok(firstOlderCalls[0].includes('fold_classes=patrol_followup'));

  // Switch policy to all-outside ('') -> must drop bufferedOlder and re-fetch with no fold_classes/fold_background!
  model.setBackgroundFoldMode(true, { foldClasses: '', timelineMeta: true, policyKey: 'k2' });
  await model.older();
  const olderCalls = calls.filter(p => p.includes('before_seq=10'));
  assert.equal(olderCalls.length, 2, 'policy change must invalidate prefetched older page');
  assert.ok(olderCalls[1].includes('timeline_meta=1'));
  assert.equal(olderCalls[1].includes('fold_classes'), false);
  assert.equal(olderCalls[1].includes('fold_background'), false);
  await model.close();
});

test('policy change resets loaded folds, clears expansion cache, and fences in-flight latest responses for the same history', async () => {
  let gateResolve;
  const gate = new Promise(resolve => { gateResolve = resolve; });
  let latestCalls = 0;
  const { model, calls } = transcriptFixture(async (path) => {
    if (path.includes('from_seq=')) {
      return { items: [{ id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'expanded-old' }], more: false };
    }
    if (path.includes('limit=80')) {
      latestCalls += 1;
      if (latestCalls === 1) {
        return {
          items: [
            {
              id: 'fold:old#0', seq: 10, role: 'assistant', kind: 'fold',
              fold: { through_seq: 15, through_id: '15#0', scope: 'background', rounds: 2, categories: [{ kind: 'patrol', count: 2 }] },
            },
            { id: '20#0', seq: 20, role: 'assistant', kind: 'text', text: 'visible-tail' },
          ],
          history: 'h1',
          to_seq: 20,
          has_more: true,
        };
      }
      if (latestCalls === 2) {
        // Delayed response for old policy k1 that arrives after switching to k2 (same history 'h1').
        await gate;
        return {
          items: [
            {
              id: 'fold:stale-k1#0', seq: 10, role: 'assistant', kind: 'fold',
              fold: { through_seq: 15, through_id: '15#0', scope: 'background', rounds: 2, categories: [{ kind: 'patrol', count: 2 }] },
            },
            { id: '20#0', seq: 20, role: 'assistant', kind: 'text', text: 'stale-k1' },
          ],
          history: 'h1',
          to_seq: 20,
          has_more: true,
        };
      }
      // Fresh authoritative response under new policy k2 (all outside, no fold placeholder).
      return {
        items: [
          { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'unfolded-k2' },
          { id: '20#0', seq: 20, role: 'assistant', kind: 'text', text: 'visible-tail' },
        ],
        history: 'h1',
        to_seq: 20,
        has_more: false,
      };
    }
    return { items: [], history: 'h1' };
  }, {
    backgroundFold: true,
    timeline: { foldClasses: 'patrol_followup', timelineMeta: true, policyKey: 'k1' },
  });

  // Load initial folded transcript under k1 and populate background fold expansion cache.
  await model.latest();
  assert.deepEqual(model.reducer.items.map(i => i.id), ['fold:old#0', '20#0']);
  await model.expandBackgroundFold('fold:old#0');
  assert.ok(model.getBackgroundFoldExpansion('fold:old#0'));

  // Start an in-flight latest() under k1, then switch to k2 before it settles.
  const inflight = model.latest();
  model.setBackgroundFoldMode(true, { foldClasses: '', timelineMeta: true, policyKey: 'k2' });
  assert.equal(model.getBackgroundFoldExpansion('fold:old#0'), undefined, 'policy change clears fold expansion cache');
  gateResolve();
  await inflight;
  // Wait for the follow-up refresh triggered by fencing the stale in-flight response.
  await new Promise(resolve => setImmediate(resolve));
  await new Promise(resolve => setImmediate(resolve));

  assert.equal(latestCalls, 3, 'fenced stale response triggers a fresh latest under new policy');
  assert.deepEqual(model.reducer.items.map(i => i.id), ['12#0', '20#0'], 'old fold placeholder is replaced, not merged');
  assert.equal(calls.filter(p => p.includes('limit=80')).at(-1).includes('fold_classes'), false);
  await model.close();
});

test('mismatched cached snapshot stays readable offline and is replaced wholesale on first network page; legacy fold-off stays readable offline', async () => {
  const store = new Map();
  const local = {
    async get(k) { return store.get(k) || ''; },
    async put(k, v) { store.set(k, v); },
    async remove(k) { store.delete(k); },
  };
  const row = { machine: 'm1', session: 'conv-cache', id: 'conv-cache', kind: 'conversation' };

  // Seed disk with an untagged legacy folded snapshot.
  const legacyPayload = JSON.stringify({
    items: [
      {
        id: 'fold:legacy#0', seq: 10, role: 'assistant', kind: 'fold',
        fold: { through_seq: 12, through_id: '12#0', scope: 'background', rounds: 1, categories: [{ kind: 'patrol', count: 1 }] },
      },
      { id: '20#0', seq: 20, role: 'assistant', kind: 'text', text: 'cached-answer' },
    ],
    covered: 20,
    history: 'h1',
    hasMore: false,
    loadedOnce: true,
  });
  store.set('transcript:cache-key', legacyPayload);

  // 1. Offline cold start under an adopted timeline policy: mismatched local snapshot remains readable.
  let online = false;
  const publishedTimeline = [];
  const timelineModel = new TranscriptModel(
    row,
    {
      transport: { send() {} },
      async call(path) {
        if (!online) throw new Error('offline');
        if (path.includes('limit=80')) {
          return {
            items: [
              { id: '11#0', seq: 11, role: 'assistant', kind: 'text', text: 'fresh-unfolded' },
              { id: '20#0', seq: 20, role: 'assistant', kind: 'text', text: 'cached-answer' },
            ],
            history: 'h1',
            to_seq: 20,
            has_more: false,
          };
        }
        return { items: [], history: 'h1' };
      },
    },
    local,
    'cache-key',
    items => publishedTimeline.push(items.map(i => i.id)),
    () => {},
    () => {},
    () => {},
    true,
    {
      autoRetry: false,
      backgroundFold: true,
      timeline: { foldClasses: '', timelineMeta: true, policyKey: 'k1' },
    },
  );
  await timelineModel.open();
  assert.deepEqual(
    timelineModel.reducer.items.map(i => i.id),
    ['fold:legacy#0', '20#0'],
    'offline cold start with mismatched foldMode must still show local cached snapshot',
  );
  // Disk cache must NOT be overwritten with mismatched rows tagged as k1 while offline.
  assert.equal(JSON.parse(store.get('transcript:cache-key')).foldMode, undefined);

  // 2. Once network returns, first authoritative page replaces old fold placeholders wholesale (no merge).
  online = true;
  await timelineModel.latest();
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(
    timelineModel.reducer.items.map(i => i.id),
    ['11#0', '20#0'],
    'authoritative network page must replace old fold placeholder instead of merging',
  );
  assert.equal(JSON.parse(store.get('transcript:cache-key')).foldMode, 'timeline:k1:1');
  await timelineModel.close();

  // 3. Existing user who disabled background folding (legacy:0:0) cold-starting offline with an untagged snapshot stays readable.
  store.set('transcript:fold-off-key', legacyPayload);
  const foldOffModel = new TranscriptModel(
    row,
    {
      transport: { send() {} },
      async call() { throw new Error('offline'); },
    },
    local,
    'fold-off-key',
    () => {},
    () => {},
    () => {},
    () => {},
    true,
    { autoRetry: false, backgroundFold: false },
  );
  await foldOffModel.open();
  assert.deepEqual(
    foldOffModel.reducer.items.map(i => i.id),
    ['fold:legacy#0', '20#0'],
    'legacy fold-off user cold-starting offline must still read cached transcript',
  );
  await foldOffModel.close();
});

test('unknown future disclosure, grouping, or style stays on adopted timeline query with empty fold_classes and never reverts to fold_background=1', async () => {
  const unknownCases = [
    { name: 'unknown initial_disclosure', patch: { initial_disclosure: 'peek_future' } },
    { name: 'unknown grouping', patch: { grouping: 'semantic_cluster' } },
    { name: 'unknown style', patch: { style: 'ribbon_v3' } },
  ];

  for (const tc of unknownCases) {
    const read = adoptedRead({
      effectiveTimeline: [
        {
          scope: 'harmony:compact',
          initial_disclosure: 'collapsed',
          grouping: 'adjacent',
          style: 'compact',
          ...tc.patch,
          entries: [
            { class_id: 'patrol_followup', position: 'inside' },
            { class_id: 'scheduled_task', position: 'inside' },
          ],
        },
      ],
    });

    const policy = resolveHarmonyTimelineReadPolicy(read, 'compact', true, MAIN_SCOPE);
    assert.ok(policy, `${tc.name} must stay on adopted timeline policy instead of returning undefined`);
    assert.equal(policy.policy.valid, false, `${tc.name} marks policy.valid = false`);
    assert.equal(policy.foldClasses, '', `${tc.name} fails visible with empty foldClasses`);

    const query = transcriptFoldQueryParams(true, {
      foldClasses: policy.foldClasses,
      timelineMeta: true,
      policyKey: policy.key,
    });
    assert.equal(query, '&timeline_meta=1', `${tc.name} must send timeline_meta=1 without fold_background=1 or fold_classes`);

    // End-to-end verification through TranscriptModel.latest().
    const requests = [];
    const model = new TranscriptModel(
      { machine: 'm1', session: 'conv-unknown-scene', id: 'conv-unknown-scene', kind: 'conversation' },
      {
        transport: { send() {} },
        async call(reqPath) {
          requests.push(reqPath);
          return { items: [], history: 'h1', to_seq: 0, has_more: false };
        },
      },
      { async get() { return ''; }, async put() {}, async remove() {} },
      'unknown-scene:' + tc.name,
      () => {},
      () => {},
      () => {},
      () => {},
      false,
      {
        autoRetry: false,
        backgroundFold: true,
        timeline: { foldClasses: policy.foldClasses, timelineMeta: true, policyKey: policy.key },
      },
    );
    await model.latest();
    assert.equal(requests.length, 1);
    assert.match(requests[0], /timeline_meta=1/);
    assert.equal(requests[0].includes('fold_background'), false, `${tc.name} must never revert to fold_background=1`);
    assert.equal(requests[0].includes('fold_classes'), false, `${tc.name} must not send non-empty fold_classes`);
    await model.close();
  }
});

test('fold-mode switch cancels deferred persist timers and blocks flush/close from writing stale rows under the new foldMode', async () => {
  const store = new Map();
  const puts = [];
  const local = {
    async get(k) { return store.get(k) || ''; },
    async put(k, v) { puts.push({ key: k, payload: JSON.parse(v) }); store.set(k, v); },
    async remove(k) { store.delete(k); },
  };
  const row = { machine: 'm1', session: 'conv-persist-race', id: 'conv-persist-race', kind: 'conversation' };

  // Use a short throttle window to exercise the deferred persist timer deterministically.
  const origThrottle = TranscriptModel.PERSIST_THROTTLE_MS;
  TranscriptModel.PERSIST_THROTTLE_MS = 120;
  try {
    let phase = 1;
    const model = new TranscriptModel(
      row,
      {
        transport: { send() {} },
        async call(reqPath) {
          if (reqPath.includes('limit=80')) {
            if (phase === 1) {
              return {
                items: [
                  {
                    id: 'fold:old#0', seq: 10, role: 'assistant', kind: 'fold',
                    fold: { through_seq: 12, through_id: '12#0', scope: 'background', rounds: 1, categories: [{ kind: 'patrol', count: 1 }] },
                  },
                  { id: '20#0', seq: 20, role: 'assistant', kind: 'text', text: 'answer-1' },
                ],
                history: 'h1',
                to_seq: 20,
                has_more: false,
              };
            }
            return {
              items: [
                { id: '11#0', seq: 11, role: 'assistant', kind: 'text', text: 'fresh-unfolded' },
                { id: '20#0', seq: 20, role: 'assistant', kind: 'text', text: 'answer-1' },
              ],
              history: 'h1',
              to_seq: 20,
              has_more: false,
            };
          }
          return { items: [], history: 'h1' };
        },
      },
      local,
      'persist-race-key',
      () => {},
      () => {},
      () => {},
      () => {},
      true,
      {
        autoRetry: false,
        backgroundFold: true,
        timeline: { foldClasses: 'patrol_followup', timelineMeta: true, policyKey: 'k1' },
      },
    );

    // 1. Initial load anchors and persists under k1 immediately.
    await model.open();
    assert.equal(puts.length, 1);
    assert.equal(puts[0].payload.foldMode, 'timeline:k1:1');

    // 2. Push an incremental WS item while within throttle window -> schedules deferred persistTimer (non-immediate emit).
    model.receive({
      type: 'items',
      machine_id: 'm1',
      session_id: 'conv-persist-race',
      history: 'h1',
      from_seq: 21,
      to_seq: 21,
      items: [{ id: '21#0', seq: 21, role: 'assistant', kind: 'text', text: 'live-under-k1' }],
    });
    assert.equal(puts.length, 1, 'deferred persist timer should not have fired yet');

    // 3. Switch fold mode to k2 BEFORE the deferred timer fires.
    model.setBackgroundFoldMode(true, { foldClasses: '', timelineMeta: true, policyKey: 'k2' });

    // Wait past the old timer window AND call flush(): neither may write old k1 rows tagged as k2.
    await new Promise(resolve => setTimeout(resolve, 180));
    await model.flush();
    assert.equal(puts.length, 1, 'deferred timer and flush() must NOT persist stale k1 rows tagged as k2');
    assert.equal(JSON.parse(store.get('transcript:persist-race-key')).foldMode, 'timeline:k1:1');

    // 4. Closing before reload completes must ALSO not write stale rows tagged as k2.
    const modelBeforeReload = new TranscriptModel(
      row,
      { transport: { send() {} }, async call() { throw new Error('offline'); } },
      local,
      'persist-race-key',
      () => {},
      () => {},
      () => {},
      () => {},
      true,
      {
        autoRetry: false,
        backgroundFold: true,
        timeline: { foldClasses: '', timelineMeta: true, policyKey: 'k2' },
      },
    );
    await modelBeforeReload.open();
    await modelBeforeReload.close();
    assert.equal(puts.length, 1, 'close() during pendingAuthoritativeReplace must not tag stale cache with k2');

    // 5. Once authoritative reload under k2 completes, new rows persist cleanly with k2.
    phase = 2;
    await model.latest();
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(puts.length, 2, 'authoritative reload under k2 resumes persistence');
    assert.equal(puts[1].payload.foldMode, 'timeline:k2:1');
    assert.deepEqual(puts[1].payload.items.map(i => i.id), ['11#0', '20#0']);
    await model.close();
  } finally {
    TranscriptModel.PERSIST_THROTTLE_MS = origThrottle;
  }
});
