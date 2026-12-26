import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
});

const {
  applyServerPlanPatch,
  COMPACT_FOCUS_PRESET_ID,
  planAllKeys,
  planGlobalChangeCount,
  planOverrideCount,
  planTotalChangeCount,
  protectedUndoPatch,
} = await import('../entry/src/main/ets/core/UIPlacementProjection.ts');
const {
  decodePlacementPlan,
  decodePlacementProtectedUndo,
  decodePlacementRead,
  publicPlacementAccess,
  UI_PLACEMENTS_FEATURE,
  UI_PLACEMENTS_PLAN_FEATURE,
} = await import('../entry/src/main/ets/core/UIPlacementsLegacyCompat.ts');
const { UIPlacementReads } = await import('../entry/src/main/ets/core/UIPlacementReads.ts');

const planFixture = JSON.parse(readFileSync(new URL('../../spec/fixtures/ui-placements/plan.json', import.meta.url), 'utf8'));
const OWNER = { kind: 'hub_public', hub_scope: 'example-hub', manager_id: 'shared-owner' };

function makeRead(options = {}) {
  const revision = options.revision ?? 'rev-1';
  const read = {
    layout: { owner: OWNER, revision, baseline: [], overrides: [] },
    recommendation: { digest: options.digest ?? 'digest-1', baseline: [] },
  };
  if (options.protectedUndo) read.protected_undo = options.protectedUndo;
  return read;
}

function presetPlan(options = {}) {
  const plan = {
    owner: options.owner ?? OWNER,
    revision: options.revision ?? 'rev-1',
    scope: options.scope ?? 'harmony:compact',
    source: { kind: 'preset', preset_id: options.presetId ?? COMPACT_FOCUS_PRESET_ID },
    plan_digest: options.planDigest ?? 'plan-digest-preset-1',
    changes: options.changes ?? [
      {
        key: 'opaque-preset-key-1',
        region_id: 'core/conversation.header',
        id: 'core/conversation.new-chat',
        leaf: 'visibility',
        write_scope: 'harmony:compact',
        current: { visibility: 'pinned' },
        target: { visibility: 'more' },
        state: 'overrides',
      },
    ],
  };
  const timelineChanges = options.timeline_changes !== undefined ? options.timeline_changes : [
    {
      key: 'opaque-timeline-key-2',
      class_id: 'mode_change',
      write_scope: 'global',
      current: 'outside',
      target: 'inside',
      state: 'update',
    },
  ];
  if (timelineChanges !== null) plan.timeline_changes = timelineChanges;
  return plan;
}

const hello = (features = [UI_PLACEMENTS_FEATURE, UI_PLACEMENTS_PLAN_FEATURE]) => ({
  hub_id: OWNER.hub_scope,
  ui_placements_owner: OWNER,
  features,
});

const receipt = (revision, protectedUndo) => {
  const body = { layout: { owner: OWNER, revision, baseline: [], overrides: [] } };
  if (protectedUndo) body.protected_undo = protectedUndo;
  return body;
};

test('decodePlacementPlan parses shared plan.json fixtures, preserves opaque keys, and rejects duplicate keys across changes and timeline_changes', () => {
  for (const testCase of planFixture.cases) {
    const expected = testCase.expected.plan;
    const decoded = decodePlacementPlan(expected, expected.owner, expected.scope, expected.source);
    assert.deepEqual(decoded, expected, testCase.name);
  }
  const dup = presetPlan({
    timeline_changes: [{
      key: 'opaque-preset-key-1',
      class_id: 'mode_change',
      write_scope: 'global',
      target: 'inside',
      state: 'new',
    }],
  });
  assert.equal(decodePlacementPlan(dup, OWNER, 'harmony:compact', dup.source), undefined);
});

test('decode retains protected_undo only while its revision matches', () => {
  const raw = makeRead({
    revision: 'rev-7',
    protectedUndo: { revision: 'rev-7', preset_id: 'compact_focus', scopes: ['harmony:compact', 'global'] },
  });
  const read = decodePlacementRead(raw, OWNER);
  assert.deepEqual(read.protectedUndo, {
    revision: 'rev-7', preset_id: 'compact_focus', scopes: ['harmony:compact', 'global'],
  });
  const stale = decodePlacementRead({ ...raw, protected_undo: { revision: 'rev-old', preset_id: 'compact_focus' } }, OWNER);
  assert.equal(stale.protectedUndo, undefined);
  assert.equal(decodePlacementProtectedUndo({ revision: '' }, 'rev-7'), undefined);
});

test('older Hub without ui_placements_plan_v1 hides presets and refuses applyPreset while keeping single-item editing', async () => {
  assert.equal(publicPlacementAccess(hello([UI_PLACEMENTS_FEATURE]), OWNER.hub_scope)?.planSupported, undefined);
  assert.equal(publicPlacementAccess(hello(), OWNER.hub_scope)?.planSupported, true);

  let current;
  let planFetches = 0;
  const writes = [];
  const reads = new UIPlacementReads(value => { current = value; });
  await reads.connect(
    hello([UI_PLACEMENTS_FEATURE]),
    OWNER.hub_scope,
    async () => makeRead(),
    async request => { writes.push(request); return receipt('rev-2'); },
    async () => { planFetches++; return presetPlan(); },
  );
  assert.equal(current.planSupported, undefined, 'legacy Hub read does not advertise planSupported');
  assert.equal(await reads.fetchPlan('compact', { kind: 'preset', preset_id: COMPACT_FOCUS_PRESET_ID }), undefined);
  assert.equal(await reads.applyPreset('compact'), 'unavailable');
  assert.equal(planFetches, 0, 'older Hub never probes /placements/plan');
  assert.equal(writes.length, 0);

  // Single-item editing still works on older Hubs without ui_placements_plan_v1.
  const singleItemPatch = {
    owner: OWNER,
    revision: 'rev-1',
    operations: [{ op: 'set_visibility', target: { scope: 'harmony:compact', region_id: 'core/conversation.header', id: 'core/conversation.topics' }, visibility: 'hidden' }],
  };
  await reads.patch(singleItemPatch);
  assert.equal(writes.length, 1);
});

test('applyPreset fetches server preset plan, submits batch-exclusive apply_plan, and rereads protected_undo', async () => {
  let current, status;
  let serverState = makeRead();
  let gets = 0;
  const planCalls = [];
  const writes = [];
  const reads = new UIPlacementReads(value => { current = value; }, value => { status = value; });
  await reads.connect(
    hello(),
    OWNER.hub_scope,
    async () => { gets++; return serverState; },
    async request => {
      writes.push(request);
      if (request.operations[0].op === 'apply_plan') {
        const marker = { revision: 'rev-2', preset_id: COMPACT_FOCUS_PRESET_ID, scopes: ['harmony:compact', 'global'] };
        serverState = makeRead({ revision: 'rev-2', protectedUndo: marker });
        return receipt('rev-2', marker);
      }
      serverState = makeRead({ revision: 'rev-3' });
      return receipt('rev-3');
    },
    async (scope, source, view) => {
      planCalls.push([scope, source, view]);
      return presetPlan();
    },
  );

  const plan = await reads.fetchPlan('compact', { kind: 'preset', preset_id: COMPACT_FOCUS_PRESET_ID });
  assert.equal(planTotalChangeCount(plan), 2);
  assert.deepEqual(planAllKeys(plan), ['opaque-preset-key-1', 'opaque-timeline-key-2']);
  assert.equal(planOverrideCount(plan), 1);
  assert.equal(planGlobalChangeCount(plan), 1);
  assert.equal(await reads.applyPreset('compact'), 'applied');
  assert.equal(planCalls.length, 2);
  assert.equal(gets, 2);
  assert.equal(writes.length, 1);
  assert.deepEqual(writes[0], {
    owner: OWNER,
    revision: 'rev-1',
    operations: [{
      op: 'apply_plan',
      revision: 'rev-1',
      plan_digest: 'plan-digest-preset-1',
      scope: 'harmony:compact',
      source: { kind: 'preset', preset_id: COMPACT_FOCUS_PRESET_ID },
      selected: ['opaque-preset-key-1', 'opaque-timeline-key-2'],
    }],
  });
  assert.equal(current.layout.revision, 'rev-2');
  assert.equal(current.protectedUndo.preset_id, COMPACT_FOCUS_PRESET_ID);
  assert.equal(status, 'ready');

  assert.equal(await reads.undoProtected(), 'undone');
  assert.deepEqual(writes[1], {
    owner: OWNER,
    revision: 'rev-2',
    operations: [{ op: 'undo_grouped_adoption', revision: 'rev-2' }],
  });
  assert.equal(current.layout.revision, 'rev-3');
  assert.equal(current.protectedUndo, undefined);
});

test('applyPreset treats empty server plan as noop and handles plan_conflict with reread without replay', async () => {
  const writes = [];
  const reads = new UIPlacementReads(() => {});
  await reads.connect(
    hello(),
    OWNER.hub_scope,
    async () => makeRead(),
    async req => { writes.push(req); return receipt('rev-2'); },
    async () => presetPlan({ changes: [], timeline_changes: [] }),
  );
  assert.equal(await reads.applyPreset('compact'), 'noop');
  assert.equal(writes.length, 0);

  let current, status, gets = 0;
  const conflictWrites = [];
  const conflictReads = new UIPlacementReads(value => { current = value; }, value => { status = value; });
  await conflictReads.connect(
    hello(),
    OWNER.hub_scope,
    async () => makeRead({ revision: gets++ === 0 ? 'rev-1' : 'rev-latest' }),
    async req => {
      conflictWrites.push(req);
      throw Object.assign(new Error('plan expired'), { status: 409, code: 'plan_conflict' });
    },
    async () => presetPlan(),
  );
  assert.equal(await conflictReads.applyPreset('compact'), 'conflict');
  assert.equal(status, 'conflict');
  assert.equal(conflictWrites.length, 1);
  assert.equal(gets, 2);
  assert.equal(current.layout.revision, 'rev-latest');
});

test('applyServerPlanPatch and protectedUndoPatch fail closed on stale revisions or missing plan capability', () => {
  const plan = presetPlan();
  const read = { ...makeRead(), planSupported: true };
  assert.ok(applyServerPlanPatch(read, plan, ['opaque-preset-key-1']));
  assert.equal(applyServerPlanPatch({ ...read, planSupported: false }, plan, ['opaque-preset-key-1']), undefined);
  assert.equal(applyServerPlanPatch(read, { ...plan, revision: 'rev-stale' }, ['opaque-preset-key-1']), undefined);
  assert.equal(applyServerPlanPatch(read, plan, ['unknown-key']), undefined);

  const undoRead = decodePlacementRead(makeRead({ revision: 'rev-2', protectedUndo: { revision: 'rev-2', preset_id: 'compact_focus' } }), OWNER);
  assert.deepEqual(protectedUndoPatch(undoRead), {
    owner: OWNER,
    revision: 'rev-2',
    operations: [{ op: 'undo_grouped_adoption', revision: 'rev-2' }],
  });
});
