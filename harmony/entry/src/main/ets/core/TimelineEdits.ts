// HarmonyOS timeline placement editing and first-edit takeover builder (#37328).
//
// Timeline editing is offered only when the public placement owner advertises
// `ui_placements_timeline_v2` and provides `recommendation.timeline`.
// Before the first edit (`layout.timeline?.adopted !== true`), the UI explains that changes apply
// to all assistants, previews any pre-existing inactive choices, and submits `take_over_timeline`
// as the first operation of the batch followed by the user's edit. Once adopted, subsequent edits
// submit only the timeline edit operation without repeating `take_over_timeline`.

import type {
  UIPlacementClearTimelineOverride,
  UIPlacementOp,
  UIPlacementPatch,
  UIPlacementScope,
  UIPlacementSetTimelinePosition,
  UIPlacementSetTimelineScene,
  UIPlacementTakeOverTimeline,
  UIPlacementTimelineBucket,
  UIPlacementTimelineCatalogEntry,
  UIPlacementTimelineClassID,
  UIPlacementTimelineDisclosure,
  UIPlacementTimelineEntry,
  UIPlacementTimelineGrouping,
  UIPlacementTimelineLeaf,
  UIPlacementTimelinePosition,
  UIPlacementTimelineStyle,
} from '../models/UIPlacementsWire';
import { harmonyPlacementScope, placementEditorWritable } from './UIPlacementProjection';
import type { UIPlacementFormFactor } from './UIPlacementProjection';
import type { UIPlacementEditorStatus } from './UIPlacementReads';
import type { UIPlacementRead } from './UIPlacementsLegacyCompat';

export interface HarmonyTimelineClassRow {
  readonly classId: UIPlacementTimelineClassID;
  readonly labelKey: string;
  readonly position: UIPlacementTimelinePosition;
  readonly canEdit: boolean;
  readonly canRestore: boolean;
}

export interface HarmonyTimelineInactiveChoice {
  readonly scope: UIPlacementScope;
  readonly classId: UIPlacementTimelineClassID;
  readonly position: UIPlacementTimelinePosition;
}

export interface HarmonyTimelineEditor {
  readonly adopted: boolean;
  readonly needsTakeover: boolean;
  readonly canEdit: boolean;
  readonly scope: UIPlacementScope;
  readonly revision: string;
  readonly recommendationDigest: string;
  readonly rows: readonly HarmonyTimelineClassRow[];
  readonly inactiveChoices: readonly HarmonyTimelineInactiveChoice[];
  readonly disclosure: UIPlacementTimelineDisclosure;
  readonly disclosures: readonly UIPlacementTimelineDisclosure[];
  readonly grouping: UIPlacementTimelineGrouping;
  readonly groupings: readonly UIPlacementTimelineGrouping[];
  readonly style: UIPlacementTimelineStyle;
  readonly styles: readonly UIPlacementTimelineStyle[];
}

export interface HarmonyTimelineSceneUpdate {
  readonly initial_disclosure?: UIPlacementTimelineDisclosure;
  readonly grouping?: UIPlacementTimelineGrouping;
  readonly style?: UIPlacementTimelineStyle;
}

export type HarmonyTimelinePositionChoice = UIPlacementTimelinePosition | 'restore';

export function timelineClassLabelKey(classId: UIPlacementTimelineClassID): string {
  switch (classId) {
    case 'supervision': return 'bg_cat_supervision';
    case 'conversation_relay': return 'bg_cat_conversation';
    case 'patrol_followup': return 'bg_cat_patrol';
    case 'scheduled_task': return 'bg_cat_scheduled_task';
    case 'settled_dispatch': return 'bg_cat_internal_review';
    case 'settled_approval': return 'bg_cat_settled_approval';
    case 'inbox_auto_forward': return 'bg_cat_auto_forward';
    case 'extension_info': return 'bg_cat_extension';
    case 'task_done_notice': return 'bg_cat_notice';
    case 'auto_rollover': return 'bg_cat_auto_section';
    case 'today_briefing': return 'timeline_class_today_briefing';
    case 'active_task_card': return 'timeline_class_active_task_card';
    case 'answered_receipt': return 'timeline_class_answered_receipt';
    case 'draft_suggestion': return 'timeline_class_draft_suggestion';
    case 'dynamic_view_report': return 'timeline_class_dynamic_view_report';
    case 'compaction_recap': return 'timeline_class_compaction_recap';
    case 'mode_change': return 'timeline_class_mode_change';
    case 'device_handoff': return 'timeline_class_device_handoff';
  }
}

function effectiveBucketForScope(
  buckets: readonly UIPlacementTimelineBucket[] | undefined,
  formFactor: UIPlacementFormFactor,
): UIPlacementTimelineBucket | undefined {
  if (!Array.isArray(buckets)) return undefined;
  for (const scope of [harmonyPlacementScope(formFactor), formFactor, 'global']) {
    const match = buckets.find((candidate: UIPlacementTimelineBucket) => candidate?.scope === scope);
    if (match) return match;
  }
  return undefined;
}

function harmonyCatalogEntries(read: UIPlacementRead): UIPlacementTimelineCatalogEntry[] {
  const catalog = read.recommendation.timeline?.catalog;
  if (!Array.isArray(catalog)) return [];
  return catalog.filter((entry: UIPlacementTimelineCatalogEntry) =>
    entry && typeof entry.class_id === 'string' && Array.isArray(entry.hosts) && entry.hosts.includes('harmony'));
}

function hasExactClassOverride(
  read: UIPlacementRead,
  scope: UIPlacementScope,
  classId: UIPlacementTimelineClassID,
): boolean {
  const overrides = read.layout.timeline?.overrides;
  if (!Array.isArray(overrides)) return false;
  const bucket = overrides.find((candidate: UIPlacementTimelineBucket) => candidate?.scope === scope);
  if (!bucket || !Array.isArray(bucket.entries)) return false;
  return bucket.entries.some((entry: UIPlacementTimelineEntry) =>
    entry?.class_id === classId && (entry.position === 'inside' || entry.position === 'outside'));
}

/** Pre-existing overrides stored before adoption that are currently inactive and can be kept or discarded. */
export function timelineInactiveChoices(read: UIPlacementRead | undefined): HarmonyTimelineInactiveChoice[] {
  if (!read || read.layout.timeline?.adopted === true) return [];
  const overrides = read.layout.timeline?.overrides;
  if (!Array.isArray(overrides)) return [];
  const choices: HarmonyTimelineInactiveChoice[] = [];
  for (const bucket of overrides) {
    if (!bucket || typeof bucket.scope !== 'string' || !Array.isArray(bucket.entries)) continue;
    for (const entry of bucket.entries) {
      if (!entry || typeof entry.class_id !== 'string') continue;
      if (entry.position !== 'inside' && entry.position !== 'outside') continue;
      choices.push({ scope: bucket.scope, classId: entry.class_id, position: entry.position });
    }
  }
  return choices;
}

/** Build the HarmonyOS timeline editor view model. Returns undefined unless `ui_placements_timeline_v2` is active. */
export function harmonyTimelineEditor(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  status: UIPlacementEditorStatus,
): HarmonyTimelineEditor | undefined {
  if (!read || read.timelineV2 !== true || !read.recommendation.digest || !read.recommendation.timeline) {
    return undefined;
  }
  const catalog = harmonyCatalogEntries(read);
  if (catalog.length === 0) return undefined;

  const scope = harmonyPlacementScope(formFactor);
  const adopted = read.layout.timeline?.adopted === true;
  const canEdit = placementEditorWritable(status);
  const effective = effectiveBucketForScope(read.effectiveTimeline, formFactor) ??
    effectiveBucketForScope(read.recommendation.timeline.baseline, formFactor);

  const positions = new Map<UIPlacementTimelineClassID, UIPlacementTimelinePosition>();
  if (effective && Array.isArray(effective.entries)) {
    for (const entry of effective.entries) {
      if (entry && (entry.position === 'inside' || entry.position === 'outside')) {
        positions.set(entry.class_id, entry.position);
      }
    }
  }

  const rows: HarmonyTimelineClassRow[] = catalog.map((entry: UIPlacementTimelineCatalogEntry): HarmonyTimelineClassRow => ({
    classId: entry.class_id,
    labelKey: timelineClassLabelKey(entry.class_id),
    position: positions.get(entry.class_id) ?? entry.default_position,
    canEdit,
    canRestore: canEdit && adopted && hasExactClassOverride(read, scope, entry.class_id),
  }));

  const disclosures = Array.isArray(read.recommendation.timeline.disclosures)
    ? read.recommendation.timeline.disclosures : [];
  const groupings = Array.isArray(read.recommendation.timeline.groupings)
    ? read.recommendation.timeline.groupings : [];
  const styles = Array.isArray(read.recommendation.timeline.styles)
    ? read.recommendation.timeline.styles : [];

  return {
    adopted,
    needsTakeover: !adopted,
    canEdit,
    scope,
    revision: read.layout.revision,
    recommendationDigest: read.recommendation.digest,
    rows,
    inactiveChoices: timelineInactiveChoices(read),
    disclosure: effective?.initial_disclosure ?? disclosures[0] ?? 'collapsed',
    disclosures,
    grouping: effective?.grouping ?? groupings[0] ?? 'adjacent',
    groupings,
    style: effective?.style ?? styles[0] ?? 'compact',
    styles,
  };
}

function buildTakeOverOp(
  read: UIPlacementRead,
  keepInactiveChoices?: boolean,
): UIPlacementTakeOverTimeline {
  const op: UIPlacementTakeOverTimeline = {
    op: 'take_over_timeline',
    revision: read.layout.revision,
    recommendation_digest: read.recommendation.digest,
  };
  if (keepInactiveChoices !== undefined) op.keep_inactive_choices = keepInactiveChoices;
  return op;
}

/**
 * Build a PATCH changing one configurable timeline class's position (`inside` | `outside`).
 * Before adoption, prepends `take_over_timeline` as the first operation of the atomic batch.
 * Rejects unregistered, non-Harmony-hosted, `protected`, or `unknown` class IDs.
 */
export function timelinePositionEditPatch(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  classId: UIPlacementTimelineClassID,
  position: UIPlacementTimelinePosition,
  keepInactiveChoices?: boolean,
): UIPlacementPatch | undefined {
  if (!read || read.timelineV2 !== true || !read.recommendation.digest || !read.recommendation.timeline) {
    return undefined;
  }
  if (position !== 'inside' && position !== 'outside') return undefined;
  const catalog = harmonyCatalogEntries(read);
  if (!catalog.some((entry: UIPlacementTimelineCatalogEntry) => entry.class_id === classId)) return undefined;

  const operations: UIPlacementOp[] = [];
  if (read.layout.timeline?.adopted !== true) {
    operations.push(buildTakeOverOp(read, keepInactiveChoices));
  }
  const setOp: UIPlacementSetTimelinePosition = {
    op: 'set_timeline_position',
    scope: harmonyPlacementScope(formFactor),
    class_id: classId,
    position,
  };
  operations.push(setOp);
  return { owner: read.layout.owner, revision: read.layout.revision, operations };
}

/**
 * Build a PATCH updating timeline scene leaves (`initial_disclosure`, `grouping`, `style`).
 * Before adoption, prepends `take_over_timeline` as the first operation of the atomic batch.
 */
export function timelineSceneEditPatch(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  scene: HarmonyTimelineSceneUpdate,
  keepInactiveChoices?: boolean,
): UIPlacementPatch | undefined {
  if (!read || read.timelineV2 !== true || !read.recommendation.digest || !read.recommendation.timeline) {
    return undefined;
  }
  const timelineRec = read.recommendation.timeline;
  const setOp: UIPlacementSetTimelineScene = {
    op: 'set_timeline_scene',
    scope: harmonyPlacementScope(formFactor),
  };
  let hasLeaf = false;
  if (scene.initial_disclosure !== undefined) {
    if (!timelineRec.disclosures.includes(scene.initial_disclosure)) return undefined;
    setOp.initial_disclosure = scene.initial_disclosure;
    hasLeaf = true;
  }
  if (scene.grouping !== undefined) {
    if (!timelineRec.groupings.includes(scene.grouping)) return undefined;
    setOp.grouping = scene.grouping;
    hasLeaf = true;
  }
  if (scene.style !== undefined) {
    if (!timelineRec.styles.includes(scene.style)) return undefined;
    setOp.style = scene.style;
    hasLeaf = true;
  }
  if (!hasLeaf) return undefined;

  const operations: UIPlacementOp[] = [];
  if (read.layout.timeline?.adopted !== true) {
    operations.push(buildTakeOverOp(read, keepInactiveChoices));
  }
  operations.push(setOp);
  return { owner: read.layout.owner, revision: read.layout.revision, operations };
}

/** Clear one timeline override leaf once the timeline is adopted. */
export function timelineClearOverridePatch(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  leaf: UIPlacementTimelineLeaf,
  classId?: UIPlacementTimelineClassID,
): UIPlacementPatch | undefined {
  if (!read || read.timelineV2 !== true || read.layout.timeline?.adopted !== true) return undefined;
  if (leaf === 'position' && !classId) return undefined;
  if (leaf !== 'position' && classId !== undefined) return undefined;
  const scope = harmonyPlacementScope(formFactor);
  if (leaf === 'position' && classId && !hasExactClassOverride(read, scope, classId)) return undefined;
  const clearOp: UIPlacementClearTimelineOverride = {
    op: 'clear_timeline_override',
    scope,
    leaf,
  };
  if (classId !== undefined) clearOp.class_id = classId;
  return { owner: read.layout.owner, revision: read.layout.revision, operations: [clearOp] };
}
