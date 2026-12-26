// Read-only unified timeline policy and fail-closed projection for HarmonyOS (#37328).
//
// Activation follows parallel contract 2.3 and convergence design 8.4:
//   - public placements must advertise `ui_placements_timeline_v2`;
//   - `layout.timeline.adopted` must be true;
//   - the target session's history Manager must support `fold_classes` (`assistant_timeline_v1`);
//   - the surface must be a main conversation or direction session (never full log, notification drawer,
//     detached-to-notifications main chat, or ordinary agent session).
// When any condition is absent, callers stay on the legacy `fold_background` path unchanged.
// Failed, pending/unconfirmed, live/running, protected, and unknown entries always stay visible outside groups.

import { parseUIPlacementTimelineClassID } from '../models/UIPlacementsWire';
import type {
  UIPlacementOwnerRef,
  UIPlacementTimelineBucket,
  UIPlacementTimelineClassID,
  UIPlacementTimelineDisclosure,
  UIPlacementTimelineGrouping,
  UIPlacementTimelineStyle,
} from '../models/UIPlacementsWire';
import type { TranscriptItem } from './Domain';
import type { UIPlacementFormFactor } from './UIPlacementProjection';
import type { UIPlacementRead } from './UIPlacementsLegacyCompat';
import { ASSISTANT_TIMELINE_V1_FEATURE } from './UIPlacementsLegacyCompat';
import {
  buildResultMap,
  hasOwnerSource,
  isTerminalAssistantText,
  isTerminalFailVisibleNotice,
  roundSignal,
  type ActivePendingSignals,
} from './UnifiedBackgroundFold';

export type TimelineSafetyReason =
  | 'legacy'
  | 'boundary'
  | 'missing_metadata'
  | 'incomplete_metadata'
  | 'unknown_class'
  | 'protected_class'
  | 'unknown_eligibility'
  | 'locked_outside'
  | 'inconsistent_lock'
  | 'fail_visible_item'
  | 'live_tail'
  | 'no_policy'
  | 'invalid_policy'
  | 'position_outside'
  | 'movable';

export interface TimelineProjectionInput<T = Object> {
  readonly key?: string;
  readonly id?: string;
  readonly meta?: Object;
  readonly timeline?: Object;
  readonly timeline_entry?: Object;
  readonly item?: TranscriptItem;
  readonly boundary?: boolean;
  readonly breakBefore?: boolean;
  readonly breakAfter?: boolean;
  readonly data?: T;
}

export interface TimelineAssessment {
  readonly disposition: 'inside' | 'outside' | 'legacy';
  readonly reason: TimelineSafetyReason;
  readonly classId?: UIPlacementTimelineClassID | 'protected' | 'unknown';
}

export interface TimelineProjectedEntry<T = Object> extends TimelineAssessment {
  readonly key: string;
  readonly input: TimelineProjectionInput<T>;
  readonly index: number;
}

export interface TimelineGroup<T = Object> {
  readonly kind: 'group';
  readonly key: string;
  readonly entries: TimelineProjectedEntry<T>[];
  readonly classId?: UIPlacementTimelineClassID;
  readonly disclosure: UIPlacementTimelineDisclosure;
  readonly grouping: UIPlacementTimelineGrouping;
  readonly style: UIPlacementTimelineStyle;
}

export interface TimelineOutsideRow<T = Object> {
  readonly kind: 'entry';
  readonly entry: TimelineProjectedEntry<T>;
}

export type TimelineRow<T = Object> = TimelineOutsideRow<T> | TimelineGroup<T>;

export interface TimelineProjection<T = Object> {
  readonly mode: 'timeline' | 'legacy';
  readonly rows: TimelineRow<T>[];
  readonly entries: TimelineProjectedEntry<T>[];
  readonly groups: TimelineGroup<T>[];
  readonly outside: TimelineProjectedEntry<T>[];
}

export interface ResolvedTimelinePolicy {
  readonly scope: string;
  readonly positions: ReadonlyMap<string, 'inside' | 'outside' | 'invalid'>;
  readonly disclosure: UIPlacementTimelineDisclosure;
  readonly grouping: UIPlacementTimelineGrouping;
  readonly style: UIPlacementTimelineStyle;
  readonly valid: boolean;
}

export interface HarmonyTimelineReadPolicy {
  readonly bucket: UIPlacementTimelineBucket;
  readonly policy: ResolvedTimelinePolicy;
  /** Sorted CSV of known movable classes with position='inside'; '' when every class is outside. */
  readonly foldClasses: string;
  /** Stable fingerprint covering owner, scope, scene leaves and class positions. */
  readonly key: string;
}

export interface TranscriptTimelineQuery {
  /**
   * When defined (including ''), adopted timeline folding is active and `fold_background=1` is never sent.
   * When undefined, the legacy `fold_background` path stays unchanged.
   */
  readonly foldClasses?: string;
  readonly timelineMeta?: boolean;
  readonly policyKey?: string;
}

export interface ManagerTimelineCapability {
  readonly id: string;
  readonly online?: boolean;
  readonly assistantTimelineV1?: boolean;
  readonly foldClasses?: boolean;
  readonly features?: readonly string[];
}

export interface TimelineScopeContext {
  readonly rowKind: string;
  readonly isMain: boolean;
  readonly isDirection: boolean;
  readonly fullLog?: boolean;
  readonly notificationDrawer?: boolean;
  readonly detachMainBackground?: boolean;
}

export interface TimelineTranscriptGuard {
  readonly running?: boolean;
  readonly active?: ActivePendingSignals;
  readonly results?: ReadonlyMap<string, TranscriptItem>;
}

const VALID_SOURCE_KINDS: ReadonlySet<string> = new Set<string>(['transcript', 'feed', 'autofresh', 'mode_change']);

function asRecord(value: Object | undefined | null): Record<string, Object> | undefined {
  return value !== null && value !== undefined && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, Object> : undefined;
}

function nonEmptyString(value: Object | undefined | null): value is string {
  return typeof value === 'string' && value.length > 0;
}

function finiteNumber(value: Object | undefined | null): value is number {
  return typeof value === 'number' && Number.isFinite(value);
}

/** Exact scope lookup on already-resolved server buckets: harmony:<formFactor> -> <formFactor> -> global. */
export function effectiveTimelineForFormFactor(
  effective: readonly UIPlacementTimelineBucket[] | undefined,
  formFactor: UIPlacementFormFactor,
): UIPlacementTimelineBucket | undefined {
  if (!Array.isArray(effective)) return undefined;
  for (const scope of ['harmony:' + formFactor, formFactor, 'global']) {
    const bucket = effective.find((candidate: UIPlacementTimelineBucket) => candidate?.scope === scope);
    if (bucket) return bucket;
  }
  return undefined;
}

/** Resolve one already-effective timeline bucket. Any unknown scene value fails closed (`valid: false`). */
export function resolveTimelinePolicy(bucket: UIPlacementTimelineBucket | undefined): ResolvedTimelinePolicy | undefined {
  if (!bucket || typeof bucket.scope !== 'string' || bucket.scope.length === 0) return undefined;
  let valid = true;
  let disclosure: UIPlacementTimelineDisclosure = 'collapsed';
  let grouping: UIPlacementTimelineGrouping = 'single';
  let style: UIPlacementTimelineStyle = 'card';
  if (bucket.initial_disclosure !== undefined) {
    if (bucket.initial_disclosure === 'collapsed' || bucket.initial_disclosure === 'expanded') {
      disclosure = bucket.initial_disclosure;
    } else {
      valid = false;
    }
  }
  if (bucket.grouping !== undefined) {
    if (bucket.grouping === 'adjacent' || bucket.grouping === 'same_class' || bucket.grouping === 'single') {
      grouping = bucket.grouping;
    } else {
      valid = false;
    }
  }
  if (bucket.style !== undefined) {
    if (bucket.style === 'compact' || bucket.style === 'card') {
      style = bucket.style;
    } else {
      valid = false;
    }
  }
  const positions = new Map<string, 'inside' | 'outside' | 'invalid'>();
  if (Array.isArray(bucket.entries)) {
    for (const entry of bucket.entries) {
      const value = asRecord(entry as Object);
      if (!value || !nonEmptyString(value['class_id'])) continue;
      const classId = value['class_id'];
      const position = value['position'];
      if (position === 'inside' || position === 'outside') positions.set(classId, position);
      else positions.set(classId, 'invalid');
    }
  }
  return { scope: bucket.scope, positions, disclosure, grouping, style, valid };
}

/** Stable sorted CSV of known configurable classes with `position === 'inside'`. Protected/unknown never enter. */
export function timelineFoldClasses(bucket: UIPlacementTimelineBucket | undefined): string {
  const policy = resolveTimelinePolicy(bucket);
  if (!policy || !policy.valid || !bucket || !Array.isArray(bucket.entries)) return '';
  const classes = new Set<string>();
  for (const entry of bucket.entries) {
    if (entry?.position !== 'inside') continue;
    const parsed = parseUIPlacementTimelineClassID(entry.class_id);
    if (typeof parsed === 'string') classes.add(parsed);
  }
  return Array.from(classes).sort().join(',');
}

/** Stable identity fingerprint used to detect real timeline policy changes without redundant reloads. */
export function timelinePolicyFingerprint(
  bucket: UIPlacementTimelineBucket,
  owner?: Pick<UIPlacementOwnerRef, 'hub_scope' | 'manager_id'>,
  entryView: boolean = false,
): string {
  const positions: string[][] = (Array.isArray(bucket.entries) ? bucket.entries : [])
    .map((entry) => [entry.class_id, entry.position ?? ''])
    .sort((left: string[], right: string[]) => left[0].localeCompare(right[0]));
  return JSON.stringify([
    owner?.hub_scope ?? '',
    owner?.manager_id ?? '',
    entryView ? 'entry' : 'layout',
    bucket.scope,
    bucket.initial_disclosure ?? '',
    bucket.grouping ?? '',
    bucket.style ?? '',
    positions,
  ]);
}

/**
 * Determine whether the target session's history Manager supports `fold_classes` (`assistant_timeline_v1`).
 *
 * The Hub advertises public UI placement capabilities from `uiPlacementsOwner()` and `assistant_timeline_v1`
 * from the default Manager in `hello.features` (`server/internal/hub/extensions_link.go:270-287`). When the
 * target session belongs to a different Manager, never inherit the default Manager's history capability:
 * require an explicit capability signal on that Manager's roster entry.
 */
export function sessionHistorySupportsFoldClasses(
  sessionManager: string | undefined,
  profileManager: string | undefined,
  rosterDefaultId: string | undefined,
  managers: readonly ManagerTimelineCapability[],
  hubFeatures: readonly string[],
): boolean {
  const target = (sessionManager || profileManager || rosterDefaultId || '').trim();
  const rosterDefault = (rosterDefaultId || '').trim();
  if (target && managers.length > 0) {
    const entry = managers.find((candidate: ManagerTimelineCapability) => candidate.id.trim() === target);
    if (entry) {
      if (entry.online === false) return false;
      if (typeof entry.foldClasses === 'boolean') return entry.foldClasses;
      if (typeof entry.assistantTimelineV1 === 'boolean') return entry.assistantTimelineV1;
      if (Array.isArray(entry.features)) return entry.features.includes(ASSISTANT_TIMELINE_V1_FEATURE);
    }
  }
  const isDefault = !target || (rosterDefault !== '' && target === rosterDefault) ||
    (managers.length === 0 && rosterDefault === '');
  return isDefault && hubFeatures.includes(ASSISTANT_TIMELINE_V1_FEATURE);
}

/** Timeline folding applies only to main conversations and direction sessions, excluding full log and drawer views. */
export function isTimelineEligibleConversation(context: TimelineScopeContext): boolean {
  if (context.rowKind !== 'conversation') return false;
  if (!context.isMain && !context.isDirection) return false;
  if (context.fullLog === true || context.notificationDrawer === true) return false;
  if (context.isMain && context.detachMainBackground === true) return false;
  return true;
}

/**
 * Evaluate the full v2 activation gate (parallel contract 2.3 / convergence design 8.4):
 *   1. Public placements negotiated `ui_placements_timeline_v2`
 *   2. `layout.timeline.adopted === true`
 *   3. Target session's history Manager supports `fold_classes`
 *   4. Surface is within main conversation or direction session scope (not full log or drawer)
 *   5. A valid resolved bucket exists in `effective_timeline` for this form factor
 *
 * Returns `undefined` when any condition is unmet so callers stay on the legacy `fold_background` path.
 */
export function resolveHarmonyTimelineReadPolicy(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  historySupportsFoldClasses: boolean,
  scope: TimelineScopeContext,
): HarmonyTimelineReadPolicy | undefined {
  if (!read || read.timelineV2 !== true || read.layout.timeline?.adopted !== true) return undefined;
  if (!historySupportsFoldClasses) return undefined;
  if (!isTimelineEligibleConversation(scope)) return undefined;
  const bucket = effectiveTimelineForFormFactor(read.effectiveTimeline, formFactor);
  if (!bucket) return undefined;
  const policy = resolveTimelinePolicy(bucket);
  if (!policy || !policy.valid) return undefined;
  return {
    bucket,
    policy,
    foldClasses: timelineFoldClasses(bucket),
    key: timelinePolicyFingerprint(bucket, read.layout.owner, read.entryPresentation === true),
  };
}

/**
 * Build the fold query fragment for list reads (`latest` and `before_seq` older pages).
 * Incremental `after_seq` reads and `from_seq..through_seq` range expansions must never call this.
 */
export function transcriptFoldQueryParams(
  backgroundFoldEnabled: boolean,
  timeline?: TranscriptTimelineQuery,
): string {
  const meta = timeline?.timelineMeta === true ? '&timeline_meta=1' : '';
  if (timeline && timeline.foldClasses !== undefined) {
    return meta + (timeline.foldClasses.length > 0 ? '&fold_classes=' + timeline.foldClasses : '');
  }
  return meta + (backgroundFoldEnabled ? '&fold_background=1' : '');
}

/** Stable equality key for detecting when a transcript's fold/timeline query changed. */
export function transcriptFoldModeKey(
  backgroundFoldEnabled: boolean,
  timeline?: TranscriptTimelineQuery,
): string {
  if (timeline && timeline.foldClasses !== undefined) {
    return 'timeline:' + (timeline.policyKey ?? timeline.foldClasses) + ':' + (timeline.timelineMeta === true ? '1' : '0');
  }
  return 'legacy:' + (backgroundFoldEnabled ? '1' : '0') + ':' + (timeline?.timelineMeta === true ? '1' : '0');
}

function validAnchor(value: Object | undefined | null): boolean {
  const anchor = asRecord(value);
  if (!anchor || !nonEmptyString(anchor['source_kind']) || !VALID_SOURCE_KINDS.has(anchor['source_kind'])) return false;
  for (const key of ['seq', 'through_seq', 'boundary_ordinal', 'source_rank']) {
    if (anchor[key] !== undefined && !finiteNumber(anchor[key])) return false;
  }
  for (const key of ['item_id', 'event_id', 'at']) {
    if (anchor[key] !== undefined && !nonEmptyString(anchor[key])) return false;
  }
  return finiteNumber(anchor['seq']) || finiteNumber(anchor['through_seq']) ||
    finiteNumber(anchor['boundary_ordinal']) || nonEmptyString(anchor['item_id']) || nonEmptyString(anchor['event_id']);
}

function metadataOf<T>(input: TimelineProjectionInput<T>): Object | undefined {
  if (input.meta !== undefined) return input.meta;
  if (input.timeline !== undefined) return input.timeline;
  if (input.timeline_entry !== undefined) return input.timeline_entry;
  const itemRecord = asRecord(input.item as Object | undefined);
  if (!itemRecord) return undefined;
  return itemRecord['timeline'] ?? itemRecord['timeline_entry'];
}

/**
 * Validate a single entry's timeline wire metadata. Failed, pending, unconfirmed, owner-locked,
 * protected, incomplete, or unknown entries always resolve to `outside`.
 */
export function assessTimelineEntry(
  meta: Object | undefined,
  policy: ResolvedTimelinePolicy | undefined,
): TimelineAssessment {
  const raw = asRecord(meta);
  if (!raw) return { disposition: 'outside', reason: 'missing_metadata' };
  const id = raw['id'];
  const rawClass = raw['class_id'];
  const rawEligibility = raw['eligibility'];
  if (!nonEmptyString(id) || !nonEmptyString(rawClass) || !nonEmptyString(rawEligibility) || raw['anchor'] === undefined) {
    return { disposition: 'outside', reason: 'incomplete_metadata' };
  }
  if (rawClass === 'protected') return { disposition: 'outside', reason: 'protected_class', classId: 'protected' };
  if (rawClass === 'unknown') return { disposition: 'outside', reason: 'unknown_class', classId: 'unknown' };
  const parsedClass = parseUIPlacementTimelineClassID(rawClass);
  if (typeof parsedClass !== 'string') return { disposition: 'outside', reason: 'unknown_class' };
  if (rawEligibility === 'locked_outside') return { disposition: 'outside', reason: 'locked_outside', classId: parsedClass };
  if (rawEligibility !== 'movable') return { disposition: 'outside', reason: 'unknown_eligibility', classId: parsedClass };
  if (raw['lock_reason'] !== undefined) return { disposition: 'outside', reason: 'inconsistent_lock', classId: parsedClass };
  if (!validAnchor(raw['anchor'])) return { disposition: 'outside', reason: 'incomplete_metadata', classId: parsedClass };
  if (!policy || !policy.valid) return { disposition: 'outside', reason: 'invalid_policy', classId: parsedClass };
  const position = policy.positions.get(parsedClass);
  if (!position) return { disposition: 'outside', reason: 'no_policy', classId: parsedClass };
  if (position === 'invalid') return { disposition: 'outside', reason: 'invalid_policy', classId: parsedClass };
  if (position === 'outside') return { disposition: 'outside', reason: 'position_outside', classId: parsedClass };
  return { disposition: 'inside', reason: 'movable', classId: parsedClass };
}

function itemIsFailVisible(item: TranscriptItem, guard: TimelineTranscriptGuard): boolean {
  if (isTerminalFailVisibleNotice(item) || isTerminalAssistantText(item)) return true;
  if (hasOwnerSource([item])) return true;
  const results = guard.results ?? new Map<string, TranscriptItem>();
  return roundSignal([item], results, guard.active) === 'owner';
}

function inputKey<T>(input: TimelineProjectionInput<T>, index: number): string {
  return input.key ?? input.id ?? input.item?.id ?? ('timeline-row-' + String(index));
}

/**
 * Deterministically project chronological entries under an adopted timeline bucket.
 * - Without a valid bucket, returns `mode: 'legacy'` and leaves every entry ungrouped.
 * - With a valid bucket, failed, pending, unconfirmed, running-tail, protected, boundary, and
 *   unknown entries always stay visible outside groups and split adjacent groups.
 */
export function projectTimeline<T = Object>(
  inputs: readonly TimelineProjectionInput<T>[],
  bucket?: UIPlacementTimelineBucket,
  guard?: TimelineTranscriptGuard,
): TimelineProjection<T> {
  const policy = resolveTimelinePolicy(bucket);
  const entries: TimelineProjectedEntry<T>[] = [];
  const groups: TimelineGroup<T>[] = [];
  const outside: TimelineProjectedEntry<T>[] = [];
  const rows: TimelineRow<T>[] = [];
  let current: TimelineGroup<T> | undefined;
  let breakAfter = false;

  const transcriptItems: TranscriptItem[] = [];
  for (const input of inputs) {
    if (input.item) transcriptItems.push(input.item);
  }
  const effectiveGuard: TimelineTranscriptGuard = {
    running: guard?.running,
    active: guard?.active,
    results: guard?.results ?? (transcriptItems.length > 0 ? buildResultMap(transcriptItems) : undefined),
  };

  const flush = (): void => {
    if (current) {
      groups.push(current);
      rows.push(current);
      current = undefined;
    }
  };

  for (let index = 0; index < inputs.length; index++) {
    const input = inputs[index];
    const key = inputKey(input, index);
    if (!policy) {
      const entry: TimelineProjectedEntry<T> = {
        key, input, index, disposition: 'legacy', reason: 'legacy',
      };
      entries.push(entry);
      rows.push({ kind: 'entry', entry });
      continue;
    }
    if (input.breakBefore || breakAfter) flush();
    breakAfter = input.breakAfter === true;

    let assessment: TimelineAssessment;
    if (input.boundary) {
      assessment = { disposition: 'outside', reason: 'boundary' };
    } else if (effectiveGuard.running === true && index === inputs.length - 1) {
      assessment = { disposition: 'outside', reason: 'live_tail' };
    } else if (input.item && itemIsFailVisible(input.item, effectiveGuard)) {
      assessment = { disposition: 'outside', reason: 'fail_visible_item' };
    } else {
      assessment = assessTimelineEntry(metadataOf(input), policy);
    }

    const entry: TimelineProjectedEntry<T> = {
      key, input, index,
      disposition: assessment.disposition,
      reason: assessment.reason,
      classId: assessment.classId,
    };
    entries.push(entry);
    if (entry.disposition !== 'inside') {
      flush();
      outside.push(entry);
      rows.push({ kind: 'entry', entry });
      if (breakAfter) flush();
      continue;
    }

    const movableClass = entry.classId as UIPlacementTimelineClassID;
    const joins = current !== undefined && (
      policy.grouping === 'adjacent' ||
      (policy.grouping === 'same_class' && current.classId === movableClass)
    );
    if (!joins) {
      flush();
      current = {
        kind: 'group',
        key: 'timeline-group-' + String(index) + '-' + key,
        entries: [],
        classId: movableClass,
        disclosure: policy.disclosure,
        grouping: policy.grouping,
        style: policy.style,
      };
    }
    current!.entries.push(entry);
    if (policy.grouping === 'single' || input.breakAfter) flush();
  }
  flush();
  return { mode: policy ? 'timeline' : 'legacy', rows, entries, groups, outside };
}
