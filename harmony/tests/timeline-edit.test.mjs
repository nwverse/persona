import assert from 'node:assert/strict';
import fs from 'node:fs';
import { registerHooks } from 'node:module';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath, pathToFileURL } from 'node:url';

const testDir = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(testDir, '..', '..');
const coreDir = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets', 'core');
const modelsDir = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets', 'models');
const componentsDir = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets', 'components');
const resourcesDir = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'resources');

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith('.') && context.parentURL) {
      const parentDir = path.dirname(fileURLToPath(context.parentURL));
      for (const ext of ['.ts', '.ets']) {
        const candidate = path.resolve(parentDir, specifier + ext);
        if (fs.existsSync(candidate)) {
          return { url: pathToFileURL(candidate).href, shortCircuit: true };
        }
      }
    }
    return nextResolve(specifier, context);
  },
});

const {
  harmonyTimelineEditor,
  timelineClassLabelKey,
  timelineClearOverridePatch,
  timelineInactiveChoices,
  timelinePositionEditPatch,
  timelineSceneEditPatch,
} = await import(pathToFileURL(path.join(coreDir, 'TimelineEdits.ts')).href);

const {
  decodePlacementRead,
  publicPlacementAccess,
  UI_PLACEMENTS_TIMELINE_V1_FEATURE,
  UI_PLACEMENTS_TIMELINE_V2_FEATURE,
} = await import(pathToFileURL(path.join(coreDir, 'UIPlacementsLegacyCompat.ts')).href);

const { UIPlacementReads } = await import(pathToFileURL(path.join(coreDir, 'UIPlacementReads.ts')).href);

const owner = { kind: 'hub_public', hub_scope: 'example-hub', manager_id: 'layout-manager' };
const recommendationDigest = 'timeline-recommendation-v2';

function makeTimelineRecommendation() {
  return {
    digest: recommendationDigest,
    baseline: [],
    timeline: {
      catalog: [
        { class_id: 'supervision', default_position: 'inside', hosts: ['web', 'ios', 'android', 'harmony'] },
        { class_id: 'patrol_followup', default_position: 'inside', hosts: ['web', 'harmony'] },
        { class_id: 'mode_change', default_position: 'outside', hosts: ['web', 'harmony'] },
        { class_id: 'draft_suggestion', default_position: 'outside', hosts: ['web'] },
      ],
      baseline: [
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
      ],
      disclosures: ['collapsed', 'expanded'],
      groupings: ['adjacent', 'same_class', 'single'],
      styles: ['compact', 'card'],
    },
  };
}

function makeRead({
  revision = 'r1',
  adopted = false,
  overrides = [],
  effectiveTimeline = undefined,
  timelineV2 = true,
  withTimelineRec = true,
} = {}) {
  const recommendation = makeTimelineRecommendation();
  if (!withTimelineRec) delete recommendation.timeline;
  return {
    layout: {
      owner,
      revision,
      baseline: [],
      overrides: [],
      timeline: {
        adopted,
        baseline: [],
        overrides,
      },
    },
    recommendation,
    effectiveTimeline,
    timelineV2,
  };
}

test('timeline-compat.json fixture: pre-adoption inactive choices and take_over_timeline batch ordering', () => {
  const fixturePath = path.join(repoRoot, 'spec', 'fixtures', 'ui-placements', 'timeline-compat.json');
  const fixture = JSON.parse(fs.readFileSync(fixturePath, 'utf8'));
  const keepCase = fixture.cases.find((c) => c.name === 'take_over_timeline_keep_inactive_and_edit');
  assert.ok(keepCase);

  const read = {
    layout: keepCase.input.layout,
    recommendation: makeTimelineRecommendation(),
    timelineV2: true,
  };

  // Pre-existing overrides stored before adoption are surfaced as inactive choices.
  const inactive = timelineInactiveChoices(read);
  assert.deepEqual(inactive, [
    { scope: 'web:regular', classId: 'mode_change', position: 'inside' },
  ]);

  const editor = harmonyTimelineEditor(read, 'compact', 'ready');
  assert.ok(editor);
  assert.equal(editor.adopted, false);
  assert.equal(editor.needsTakeover, true);
  assert.equal(editor.inactiveChoices.length, 1);
  // Only Harmony-hosted classes are exposed (draft_suggestion is web-only here).
  assert.deepEqual(editor.rows.map((r) => r.classId), ['supervision', 'patrol_followup', 'mode_change']);
  // Pre-adoption rows cannot clear overrides yet.
  assert.equal(editor.rows.every((r) => r.canRestore === false), true);

  // First edit prepends take_over_timeline as the first operation of the batch with keep_inactive_choices.
  const patchKeep = timelinePositionEditPatch(read, 'compact', 'supervision', 'outside', true);
  assert.ok(patchKeep);
  assert.equal(patchKeep.revision, 'r1');
  assert.deepEqual(patchKeep.owner, owner);
  assert.equal(patchKeep.operations.length, 2);
  assert.deepEqual(patchKeep.operations[0], {
    op: 'take_over_timeline',
    revision: 'r1',
    recommendation_digest: recommendationDigest,
    keep_inactive_choices: true,
  });
  assert.deepEqual(patchKeep.operations[1], {
    op: 'set_timeline_position',
    scope: 'harmony:compact',
    class_id: 'supervision',
    position: 'outside',
  });

  // Explicit false or omitted keep_inactive_choices discards inactive overrides.
  const patchDiscard = timelinePositionEditPatch(read, 'compact', 'supervision', 'outside', false);
  assert.equal(patchDiscard.operations[0].keep_inactive_choices, false);
  const patchOmitted = timelinePositionEditPatch(read, 'compact', 'supervision', 'outside');
  assert.equal('keep_inactive_choices' in patchOmitted.operations[0], false);
});

test('first scene edit prepends take_over_timeline; subsequent adopted edits omit take_over_timeline and allow restore', () => {
  const preAdoption = makeRead({ adopted: false });
  const sceneTakeover = timelineSceneEditPatch(
    preAdoption,
    'regular',
    { initial_disclosure: 'expanded', grouping: 'same_class', style: 'card' },
    true,
  );
  assert.ok(sceneTakeover);
  assert.equal(sceneTakeover.operations.length, 2);
  assert.equal(sceneTakeover.operations[0].op, 'take_over_timeline');
  assert.deepEqual(sceneTakeover.operations[1], {
    op: 'set_timeline_scene',
    scope: 'harmony:regular',
    initial_disclosure: 'expanded',
    grouping: 'same_class',
    style: 'card',
  });

  const adoptedRead = makeRead({
    revision: 'r2',
    adopted: true,
    overrides: [
      { scope: 'harmony:compact', entries: [{ class_id: 'supervision', position: 'outside' }] },
    ],
    effectiveTimeline: [
      {
        scope: 'harmony:compact',
        initial_disclosure: 'expanded',
        grouping: 'same_class',
        style: 'card',
        entries: [
          { class_id: 'supervision', position: 'outside' },
          { class_id: 'patrol_followup', position: 'inside' },
          { class_id: 'mode_change', position: 'outside' },
        ],
      },
    ],
  });

  assert.deepEqual(timelineInactiveChoices(adoptedRead), []);
  const editor = harmonyTimelineEditor(adoptedRead, 'compact', 'ready');
  assert.ok(editor);
  assert.equal(editor.adopted, true);
  assert.equal(editor.needsTakeover, false);
  assert.equal(editor.disclosure, 'expanded');
  assert.equal(editor.grouping, 'same_class');
  assert.equal(editor.style, 'card');
  const supRow = editor.rows.find((r) => r.classId === 'supervision');
  assert.equal(supRow.position, 'outside');
  assert.equal(supRow.canRestore, true);

  // Already adopted: no take_over_timeline op.
  const adoptedPos = timelinePositionEditPatch(adoptedRead, 'compact', 'patrol_followup', 'outside');
  assert.deepEqual(adoptedPos.operations, [
    { op: 'set_timeline_position', scope: 'harmony:compact', class_id: 'patrol_followup', position: 'outside' },
  ]);
  const adoptedScene = timelineSceneEditPatch(adoptedRead, 'compact', { style: 'compact' });
  assert.deepEqual(adoptedScene.operations, [
    { op: 'set_timeline_scene', scope: 'harmony:compact', style: 'compact' },
  ]);
  const clearOp = timelineClearOverridePatch(adoptedRead, 'compact', 'position', 'supervision');
  assert.deepEqual(clearOp.operations, [
    { op: 'clear_timeline_override', scope: 'harmony:compact', leaf: 'position', class_id: 'supervision' },
  ]);
  // Non-overridden class cannot be cleared.
  assert.equal(timelineClearOverridePatch(adoptedRead, 'compact', 'position', 'patrol_followup'), undefined);
});

test('fail closed on protected/unknown/non-Harmony classes, invalid scene leaves, and legacy Hubs without timeline_v2', () => {
  const read = makeRead({ adopted: true });
  assert.equal(timelinePositionEditPatch(read, 'compact', 'protected', 'inside'), undefined);
  assert.equal(timelinePositionEditPatch(read, 'compact', 'unknown', 'inside'), undefined);
  assert.equal(timelinePositionEditPatch(read, 'compact', 'draft_suggestion', 'inside'), undefined);
  assert.equal(timelinePositionEditPatch(read, 'compact', 'supervision', 'hidden'), undefined);
  assert.equal(timelineSceneEditPatch(read, 'compact', {}), undefined);
  assert.equal(timelineSceneEditPatch(read, 'compact', { style: 'invalid' }), undefined);
  assert.equal(timelineClearOverridePatch(makeRead({ adopted: false }), 'compact', 'position', 'supervision'), undefined);

  // Older Hub without ui_placements_timeline_v2 returns undefined so UI keeps legacy background switch.
  const legacyRead = makeRead({ timelineV2: false });
  assert.equal(harmonyTimelineEditor(legacyRead, 'compact', 'ready'), undefined);
  assert.equal(timelinePositionEditPatch(legacyRead, 'compact', 'supervision', 'outside'), undefined);
  assert.equal(timelineSceneEditPatch(legacyRead, 'compact', { style: 'card' }), undefined);
});

test('UIPlacementReads negotiates timeline_v2, submits take_over_timeline batch, rereads, and blocks timeline ops on v1 Hubs', async () => {
  const helloV2 = {
    hub_id: 'example-hub',
    features: ['ui_placements_v1', UI_PLACEMENTS_TIMELINE_V1_FEATURE, UI_PLACEMENTS_TIMELINE_V2_FEATURE],
    ui_placements_owner: owner,
  };
  const accessV2 = publicPlacementAccess(helloV2, 'example-hub');
  assert.equal(accessV2?.timeline, true);
  assert.equal(accessV2?.timelineV2, true);

  let current = {
    layout: { owner, revision: 'r1', baseline: [], overrides: [], timeline: { adopted: false, baseline: [], overrides: [] } },
    recommendation: makeTimelineRecommendation(),
    effective_timeline: makeTimelineRecommendation().timeline.baseline,
  };
  const getCalls = [];
  const patchCalls = [];
  let published;

  const reads = new UIPlacementReads((value) => { published = value; });
  await reads.connect(
    helloV2,
    'example-hub',
    async (view, timeline) => {
      getCalls.push({ view, timeline });
      return current;
    },
    async (patch, view, timeline) => {
      patchCalls.push({ patch, view, timeline });
      current = {
        layout: {
          owner,
          revision: 'r2',
          baseline: [],
          overrides: [],
          timeline: {
            adopted: true,
            baseline: [],
            overrides: [{ scope: 'harmony:compact', entries: [{ class_id: 'supervision', position: 'outside' }] }],
          },
        },
        recommendation: makeTimelineRecommendation(),
        effective_timeline: [
          {
            scope: 'harmony:compact',
            initial_disclosure: 'collapsed',
            grouping: 'adjacent',
            style: 'compact',
            entries: [{ class_id: 'supervision', position: 'outside' }],
          },
        ],
      };
      return { layout: current.layout };
    },
  );

  assert.equal(getCalls.length, 1);
  assert.equal(getCalls[0].timeline, true);
  assert.equal(published?.timelineV2, true);
  assert.equal(published?.layout.timeline?.adopted, false);

  const patch = timelinePositionEditPatch(published, 'compact', 'supervision', 'outside', true);
  assert.ok(patch);
  const ok = await reads.patch(patch);
  assert.equal(ok, true);
  assert.equal(patchCalls.length, 1);
  assert.equal(patchCalls[0].timeline, true);
  assert.equal(patchCalls[0].patch.operations[0].op, 'take_over_timeline');
  assert.equal(getCalls.length, 2, 'authoritative reread ran after timeline write');
  assert.equal(published?.layout.revision, 'r2');
  assert.equal(published?.layout.timeline?.adopted, true);

  // Older Hub with only v1 blocks timeline write operations fail-closed.
  const helloV1 = {
    hub_id: 'example-hub',
    features: ['ui_placements_v1', UI_PLACEMENTS_TIMELINE_V1_FEATURE],
    ui_placements_owner: owner,
  };
  let v1PatchCount = 0;
  const v1Reads = new UIPlacementReads(() => {});
  await v1Reads.connect(
    helloV1,
    'example-hub',
    async () => ({ layout: { owner, revision: 'r1', baseline: [], overrides: [] }, recommendation: makeTimelineRecommendation() }),
    async () => { v1PatchCount += 1; return { layout: { owner, revision: 'r2', baseline: [], overrides: [] } }; },
  );
  const blocked = await v1Reads.patch({
    owner,
    revision: 'r1',
    operations: [{ op: 'take_over_timeline', revision: 'r1', recommendation_digest: recommendationDigest }],
  });
  assert.equal(blocked, false);
  assert.equal(v1PatchCount, 0);

  // decodePlacementRead retains effective_timeline when valid.
  const decoded = decodePlacementRead(current, owner);
  assert.equal(decoded?.effectiveTimeline?.[0]?.entries?.[0]?.position, 'outside');
});

test('all HarmonyOS locales ship every timeline class label and the all-assistants takeover notice', () => {
  const allClasses = [
    'supervision', 'conversation_relay', 'patrol_followup', 'scheduled_task', 'settled_dispatch',
    'settled_approval', 'inbox_auto_forward', 'extension_info', 'task_done_notice', 'auto_rollover',
    'today_briefing', 'active_task_card', 'answered_receipt', 'draft_suggestion',
    'dynamic_view_report', 'compaction_recap', 'mode_change', 'device_handoff',
  ];
  const requiredUiKeys = [
    'timeline_editor_position_inside',
    'timeline_editor_position_outside',
    'timeline_editor_disclosure',
    'timeline_editor_disclosure_collapsed',
    'timeline_editor_disclosure_expanded',
    'timeline_editor_grouping',
    'timeline_editor_grouping_adjacent',
    'timeline_editor_grouping_same_class',
    'timeline_editor_grouping_single',
    'timeline_editor_style',
    'timeline_editor_style_compact',
    'timeline_editor_style_card',
    'timeline_takeover_title',
    'timeline_takeover_all_assistants_notice',
    'timeline_takeover_inactive_heading',
    'timeline_takeover_keep_inactive',
    'timeline_takeover_confirm',
  ];

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const stringEntries = JSON.parse(
      fs.readFileSync(path.join(resourcesDir, locale, 'element', 'string.json'), 'utf8'),
    ).string;
    const bgEntries = JSON.parse(
      fs.readFileSync(path.join(resourcesDir, locale, 'element', 'background_activity.json'), 'utf8'),
    ).string;
    const byName = new Map([...stringEntries, ...bgEntries].map((item) => [item.name, item.value]));

    for (const classId of allClasses) {
      const key = timelineClassLabelKey(classId);
      assert.ok(byName.get(key), `${locale} missing class label key ${key}`);
    }
    for (const key of requiredUiKeys) {
      assert.ok(byName.get(key), `${locale} missing timeline UI key ${key}`);
    }
    if (locale === 'zh_CN') {
      assert.match(byName.get('timeline_takeover_all_assistants_notice'), /将应用到所有助手/);
    }
    if (locale === 'base' || locale === 'en_US') {
      assert.match(byName.get('timeline_takeover_all_assistants_notice'), /Applies to all assistants/);
    }
  }
});

test('ConversationLayoutSettings wires native timeline editing, takeover sheet, all-assistants notice, and keep_inactive_choices', () => {
  const source = fs.readFileSync(path.join(componentsDir, 'ConversationLayoutSettings.ets'), 'utf8');
  assert.match(source, /harmonyTimelineEditor/);
  assert.match(source, /timelinePositionEditPatch/);
  assert.match(source, /timelineSceneEditPatch/);
  assert.match(source, /timelineClearOverridePatch/);
  assert.match(source, /timeline_takeover_all_assistants_notice/);
  assert.match(source, /timelineTakeoverSheet/);
  assert.match(source, /timelineKeepInactive/);
  assert.match(source, /editTimelinePlacement/);
  // Legacy fallback row remains intact when timelineEditor is undefined.
  assert.match(source, /this\.backgroundActivityRow\(\)/);

  const clientSource = fs.readFileSync(path.join(modelsDir, 'ClientModel.ets'), 'utf8');
  assert.match(clientSource, /async editTimelinePlacement\(/);
});
