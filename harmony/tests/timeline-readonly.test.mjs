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
  assessTimelineEntry,
  effectiveTimelineForFormFactor,
  isTimelineEligibleConversation,
  projectTimeline,
  resolveHarmonyTimelineReadPolicy,
  sessionHistorySupportsFoldClasses,
  timelineFoldClasses,
  transcriptFoldQueryParams,
} = await import('../entry/src/main/ets/core/TimelinePolicy.ts');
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
// 2. Protected, failed, pending/unconfirmed, running, and unknown stay visible
// ---------------------------------------------------------------------------

test('protected, failed, pending/unconfirmed, live tail, and unknown entries always remain outside groups', () => {
  const bucket = effectiveTimelineForFormFactor(EFFECTIVE_BUCKETS, 'compact');
  const movableMeta = (id, classId, seq) => ({
    id, class_id: classId, eligibility: 'movable', anchor: { source_kind: 'transcript', seq },
  });

  const rows = [
    // Movable inside class -> groups inside.
    { id: 'm1', meta: movableMeta('t1', 'patrol_followup', 1) },
    // Failed entry (locked_outside + failure_or_alert) -> outside, splits group.
    { id: 'fail-meta', meta: { id: 't2', class_id: 'patrol_followup', eligibility: 'locked_outside', lock_reason: 'failure_or_alert', anchor: { source_kind: 'transcript', seq: 2 } } },
    // Pending / unconfirmed entry -> outside.
    { id: 'pending-meta', meta: { id: 't3', class_id: 'patrol_followup', eligibility: 'locked_outside', lock_reason: 'unconfirmed', anchor: { source_kind: 'transcript', seq: 3 } } },
    // Protected class -> outside.
    { id: 'protected-row', meta: { id: 't4', class_id: 'protected', eligibility: 'movable', anchor: { source_kind: 'transcript', seq: 4 } } },
    // Unknown class (explicit unknown or future unrecognized class) -> outside.
    { id: 'unknown-row', meta: { id: 't5', class_id: 'unknown', eligibility: 'movable', anchor: { source_kind: 'transcript', seq: 5 } } },
    { id: 'future-row', meta: { id: 't6', class_id: 'future_unregistered_class', eligibility: 'movable', anchor: { source_kind: 'transcript', seq: 6 } } },
    // Missing metadata -> outside.
    { id: 'no-meta' },
    // Terminal error transcript item even if metadata falsely claims movable -> fail-closed outside.
    { id: 'terminal-err', meta: movableMeta('t8', 'patrol_followup', 8), item: { id: '8#0', seq: 8, role: 'assistant', kind: 'text', is_error: true, text: 'API Error: timeout' } },
    // Unpaired (still running / incomplete) tool call even with movable metadata -> fail-closed outside.
    { id: 'unpaired-tool', meta: movableMeta('t9', 'patrol_followup', 9), item: { id: '9#0', seq: 9, role: 'assistant', kind: 'tool_use', tool_use_id: 'call-open', tool_name: 'mcp_persona_task_review' } },
    // Movable inside class followed by a live running tail -> m2 groups inside, live tail stays outside.
    { id: 'm2', meta: movableMeta('t10', 'scheduled_task', 10) },
    { id: 'live-tail', meta: movableMeta('t11', 'scheduled_task', 11) },
  ];

  const projection = projectTimeline(rows, bucket, { running: true });
  assert.equal(projection.mode, 'timeline');
  const byId = new Map(projection.entries.map(e => [e.key, e]));
  assert.equal(byId.get('m1').disposition, 'inside');
  assert.equal(byId.get('m2').disposition, 'inside');
  for (const visibleId of ['fail-meta', 'pending-meta', 'protected-row', 'unknown-row', 'future-row', 'no-meta', 'terminal-err', 'unpaired-tool', 'live-tail']) {
    assert.equal(byId.get(visibleId).disposition, 'outside', `${visibleId} must stay outside`);
  }
  assert.equal(byId.get('fail-meta').reason, 'locked_outside');
  assert.equal(byId.get('protected-row').reason, 'protected_class');
  assert.equal(byId.get('unknown-row').reason, 'unknown_class');
  assert.equal(byId.get('future-row').reason, 'unknown_class');
  assert.equal(byId.get('terminal-err').reason, 'fail_visible_item');
  assert.equal(byId.get('unpaired-tool').reason, 'fail_visible_item');
  assert.equal(byId.get('live-tail').reason, 'live_tail');
  assert.equal(projection.groups.length, 2, 'protected/failed rows split groups cleanly');
});

test('timelineFoldClasses excludes protected, unknown, and invalid policies', () => {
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

  // Unknown scene value invalidates the policy fail-closed.
  const invalid = {
    scope: 'harmony:compact',
    style: 'future_style',
    entries: [{ class_id: 'patrol_followup', position: 'inside' }],
  };
  assert.equal(timelineFoldClasses(invalid), '');
  assert.equal(assessTimelineEntry({
    id: 'x', class_id: 'patrol_followup', eligibility: 'movable', anchor: { source_kind: 'transcript', seq: 1 },
  }, { scope: 'harmony:compact', positions: new Map([['patrol_followup', 'inside']]), disclosure: 'collapsed', grouping: 'single', style: 'card', valid: false }).disposition, 'outside');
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

test('cached transcript snapshots are tagged with foldMode and rejected on open when timeline policy differs', async () => {
  const store = new Map();
  const local = {
    async get(k) { return store.get(k) || ''; },
    async put(k, v) { store.set(k, v); },
    async remove(k) { store.delete(k); },
  };
  const row = { machine: 'm1', session: 'conv-cache', id: 'conv-cache', kind: 'conversation' };

  // Seed disk with an untagged legacy folded snapshot.
  const legacyPayload = JSON.stringify({
    items: [{
      id: 'fold:legacy#0', seq: 10, role: 'assistant', kind: 'fold',
      fold: { through_seq: 12, through_id: '12#0', scope: 'background', rounds: 1, categories: [{ kind: 'patrol', count: 1 }] },
    }],
    covered: 12,
    history: 'h1',
    hasMore: false,
    loadedOnce: true,
  });
  store.set('transcript:cache-key', legacyPayload);

  // Opening under an adopted timeline policy must reject the untagged legacy snapshot and fetch fresh items.
  const publishedTimeline = [];
  const timelineModel = new TranscriptModel(
    row,
    {
      transport: { send() {} },
      async call(path) {
        if (path.includes('limit=80')) {
          return {
            items: [{ id: '11#0', seq: 11, role: 'assistant', kind: 'text', text: 'fresh-timeline' }],
            history: 'h1',
            to_seq: 11,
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
      timeline: { foldClasses: 'patrol_followup', timelineMeta: true, policyKey: 'k1' },
    },
  );
  await timelineModel.open();
  // Wait for persistSnapshot to flush (first emit writes immediately since lastPersistAt === 0).
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(publishedTimeline.some(ids => ids.includes('fold:legacy#0')), false, 'incompatible legacy snapshot must not be restored');
  assert.deepEqual(timelineModel.reducer.items.map(i => i.id), ['11#0']);

  // Persisted snapshot is tagged with the active foldMode.
  const persisted = JSON.parse(store.get('transcript:cache-key'));
  assert.equal(persisted.foldMode, 'timeline:k1:1');
  await timelineModel.close();

  // Reopening under a different policy k2 must reject the k1 snapshot too.
  const publishedK2 = [];
  const k2Model = new TranscriptModel(
    row,
    {
      transport: { send() {} },
      async call() {
        return {
          items: [{ id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'fresh-k2' }],
          history: 'h1',
          to_seq: 12,
          has_more: false,
        };
      },
    },
    local,
    'cache-key',
    items => publishedK2.push(items.map(i => i.id)),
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
  await k2Model.open();
  assert.equal(publishedK2.some(ids => ids.includes('11#0')), false, 'mismatched timeline snapshot must not be restored');
  assert.deepEqual(k2Model.reducer.items.map(i => i.id), ['12#0']);
  await k2Model.close();
});
