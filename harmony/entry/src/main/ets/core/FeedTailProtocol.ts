/**
 * Negotiated `feed_tail` & `plans=ref` conversation feed protocol helpers.
 * Pure TypeScript with zero ArkUI imports so host tests and ArkTS models share one implementation.
 *
 * Wire contracts (`docs/protocol/protocol.md`, commits `0ffddcf005` & `c9c8904213`):
 * - Managers supporting tail reads advertise capability/roster flag `feed_tail: true`.
 * - `?tail=N` (1..500), `?older_cursor=...`, and `?pending_cursor=...` are mutually exclusive with
 *   `paginate`, `cursor`, `since`, and `before_clear=1`.
 * - `&plans=ref` hoists full `TaskPlan` bodies for same-conversation plan items into `plans[ref]`
 *   while leaving `body.plan` present as fallback for deleted or cross-conversation plans.
 */

import { sha256Hex } from './DraftSha256.ts';
export { ConversationCausality } from './ConversationTimeline.ts';
export { ConversationFeedWindow, FeedPageOrder, conversationFeedWindow, forgetConversationFeed, mergeFeedRows } from './ConversationFeedWindow.ts';
import { compareFeedTimes, wireClearFloor, validFeedTime } from './ConversationClear.ts';

/** Manager-authored routed text, not the localized button caption. Keep the full UTC round; Date truncates nanoseconds. */
export function decisionRelayEchoId(todo: string, askedAt: string, session: string, relayText: string): string {
  return 'task-decision:' + todo + ':' + askedAt + ':' + session + ':' + sha256Hex(relayText);
}

export const FEED_TAIL_FEATURE: string = 'feed_tail';
export const MAIN_FEED_TAIL_LIMIT: number = 40;
export const DEFAULT_FEED_TAIL_LIMIT: number = 200;
export const MIN_FEED_TAIL_LIMIT: number = 1;
export const MAX_FEED_TAIL_LIMIT: number = 500;
export const PLANS_REF_VALUE: string = 'ref';

export interface FeedPathOptions {
  readonly tail?: number;
  readonly olderCursor?: string;
  readonly pendingCursor?: string;
  readonly beforeClear?: boolean;
  readonly plansRef?: boolean;
  readonly timelineMeta?: boolean;
}

export interface PagedFeedSnapshot {
  readonly clearFloorSeq?: number;
  readonly clearFloorAt: string;
  readonly items: Record<string, Object>[];
  readonly pendingItems: Record<string, Object>[];
  readonly hydratedItems: Record<string, Object>[];
  readonly hydratedPendingItems: Record<string, Object>[];
  readonly plans: Record<string, Record<string, Object>>;
  readonly timelineEntries: Record<string, Object>[];
  readonly hasMore: boolean;
  readonly nextCursor: string;
  readonly olderCursor: string;
  readonly pendingCursor: string;
  readonly watermark: string;
  readonly pendingPlanIds: string[];
  readonly hasPendingPlanIds: boolean;
  readonly usedTailLane: boolean;
}

export interface TailReadState {
  readonly tailSupported: boolean;
  readonly olderCursor: string;
  readonly pendingCursor: string;
  readonly watermark: string;
  readonly pendingComplete: boolean;
  readonly planIndex: Record<string, Record<string, Object>>;
}

function encodeSegment(value: string): string {
  return encodeURIComponent(value);
}

function asRecord(value: Object | undefined): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function copyRecord(source: Record<string, Object>): Record<string, Object> {
  const copy: Record<string, Object> = {};
  const keys = Object.keys(source);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    copy[key] = source[key];
  }
  return copy;
}

function asString(value: Object | undefined): string {
  return typeof value === 'string' ? value : '';
}

/** Clamps a requested `tail` count to the server-enforced `[1, 500]` range. */
export function clampFeedTailLimit(tail: number): number {
  if (!Number.isFinite(tail)) return DEFAULT_FEED_TAIL_LIMIT;
  const whole = Math.floor(tail);
  if (whole < MIN_FEED_TAIL_LIMIT) return MIN_FEED_TAIL_LIMIT;
  if (whole > MAX_FEED_TAIL_LIMIT) return MAX_FEED_TAIL_LIMIT;
  return whole;
}

/** Detects whether a manager roster entry advertises negotiated `feed_tail` support. */
export function supportsFeedTail(managerInfo?: Record<string, Object> | undefined): boolean {
  if (!managerInfo) return false;
  if (managerInfo['feed_tail'] === true) return true;
  const rawCaps = managerInfo['capabilities'];
  if (Array.isArray(rawCaps)) {
    for (let i = 0; i < rawCaps.length; i++) {
      if (rawCaps[i] === FEED_TAIL_FEATURE) return true;
    }
  }
  return false;
}

/**
 * Builds a conversation feed path cleanly handling both legacy `?paginate=1` reads
 * and negotiated `?tail=N` / `?older_cursor=` / `?pending_cursor=` / `&plans=ref` reads.
 */
export function buildConversationFeedPath(
  conversation: string,
  manager: string,
  cursor: string = '',
  since: string = '',
  options?: FeedPathOptions
): string {
  const base = '/api/v1/assistant/conversations/' + encodeSegment(conversation) + '/feed?';
  const pendingCursor = (options?.pendingCursor || '').trim();
  const olderCursor = (options?.olderCursor || '').trim();
  const hasTailCount = options?.tail !== undefined && Number.isFinite(options.tail) && options.tail > 0;
  const plansSuffix = options?.plansRef ? '&plans=' + PLANS_REF_VALUE : '';
  const timelineMetaSuffix = options?.timelineMeta ? '&timeline_meta=1' : '';
  const managerSuffix = manager ? '&manager=' + encodeSegment(manager) : '';

  if (pendingCursor) {
    return base + 'pending_cursor=' + encodeSegment(pendingCursor) + managerSuffix + plansSuffix + timelineMetaSuffix;
  }
  if (olderCursor) {
    return base + 'older_cursor=' + encodeSegment(olderCursor) + managerSuffix + plansSuffix + timelineMetaSuffix;
  }
  if (hasTailCount) {
    const clamped = clampFeedTailLimit(options!.tail!);
    return base + 'tail=' + String(clamped) + managerSuffix + plansSuffix + timelineMetaSuffix;
  }

  let path = base + 'paginate=1' + managerSuffix;
  if (cursor) path += '&cursor=' + encodeSegment(cursor);
  else if (since) path += '&since=' + encodeSegment(since);
  if (options?.beforeClear) path += '&before_clear=1';
  if (plansSuffix) path += plansSuffix;
  if (timelineMetaSuffix) path += timelineMetaSuffix;
  return path;
}

/** Extracts `plans` index map from a feed payload, omitting malformed entries. */
export function extractFeedPlansIndex(raw: Record<string, Object> | undefined): Record<string, Record<string, Object>> {
  const out: Record<string, Record<string, Object>> = {};
  const plansObj = raw ? asRecord(raw['plans']) : undefined;
  if (!plansObj) return out;
  const keys = Object.keys(plansObj);
  for (let i = 0; i < keys.length; i++) {
    const id = keys[i];
    const plan = asRecord(plansObj[id]);
    if (plan) out[id] = plan;
  }
  return out;
}

/**
 * Resolves the authoritative `TaskPlan` for a feed item, preserving cross-conversation and
 * deleted-plan embedded fallbacks while preferring fresher same-conversation `plans[ref]` entries.
 */
export function resolveFeedItemPlan(
  item: Record<string, Object>,
  planIndex: Record<string, Record<string, Object>>,
  conversation: string = ''
): Record<string, Object> | undefined {
  const body = asRecord(item['body']);
  const embedded = body ? asRecord(body['plan']) : undefined;
  const ref = asString(item['ref']).trim();
  const indexed = ref ? asRecord(planIndex[ref]) : undefined;
  const itemConversation = (conversation || asString(item['conversation']) || (embedded ? asString(embedded['conversation']) : '')).trim();
  const indexedConversation = indexed ? asString(indexed['conversation']).trim() : '';
  const sameConversation = !itemConversation || !indexedConversation || indexedConversation === itemConversation;

  if (embedded && indexed) {
    if (!sameConversation) return embedded;
    const cmp = compareFeedTimes(indexed['updated_at'], embedded['updated_at']);
    if (cmp > 0) return indexed;
    if (cmp === 0 && asString(indexed['state']) && asString(indexed['state']) !== asString(embedded['state'])) {
      return indexed;
    }
    return embedded;
  }
  if (embedded) return embedded;
  if (indexed && sameConversation) return indexed;
  return undefined;
}

/**
 * Hydrates `item.body.plan` from `plans[ref]` for `kind === 'plan'` items when missing or superseded,
 * leaving non-plan items and all sibling `body` fields untouched.
 */
export function hydrateFeedItemWithPlans(
  item: Record<string, Object>,
  planIndex: Record<string, Record<string, Object>>,
  conversation: string = ''
): Record<string, Object> {
  if (asString(item['kind']) !== 'plan') return item;
  const resolved = resolveFeedItemPlan(item, planIndex, conversation);
  if (!resolved) return item;
  const body = asRecord(item['body']);
  const existing = body ? asRecord(body['plan']) : undefined;
  if (existing === resolved) return item;
  const nextBody = body ? copyRecord(body) : {};
  nextBody['plan'] = resolved;
  const nextItem = copyRecord(item);
  nextItem['body'] = nextBody;
  return nextItem;
}

/** Hydrates all items in a feed page using `planIndex`. */
export function hydrateFeedItemsWithPlans(
  items: readonly Record<string, Object>[],
  planIndex: Record<string, Record<string, Object>>,
  conversation: string = ''
): Record<string, Object>[] {
  const out: Record<string, Object>[] = [];
  for (let i = 0; i < items.length; i++) {
    out.push(hydrateFeedItemWithPlans(items[i], planIndex, conversation));
  }
  return out;
}

/** Parses legacy or negotiated `feed_tail` / `plans=ref` feed payloads into a typed snapshot. */
export function parsePagedFeedSnapshot(
  raw: Record<string, Object> | undefined,
  conversation: string = ''
): PagedFeedSnapshot {
  const source: Record<string, Object> = raw || {};
  const rawItems = source['items'];
  const items: Record<string, Object>[] = [];
  if (Array.isArray(rawItems)) {
    for (let i = 0; i < rawItems.length; i++) {
      const rec = asRecord(rawItems[i] as Object);
      if (rec) items.push(rec);
    }
  }
  const rawPendingItems = source['pending_items'];
  const hasPendingItemsField = Array.isArray(rawPendingItems);
  const pendingItems: Record<string, Object>[] = [];
  if (hasPendingItemsField) {
    const arr = rawPendingItems as Object[];
    for (let i = 0; i < arr.length; i++) {
      const rec = asRecord(arr[i] as Object);
      if (rec) pendingItems.push(rec);
    }
  }
  const plans = extractFeedPlansIndex(source);
  const hydratedTimeline = hydrateFeedItemsWithPlans(items, plans, conversation);
  const hydratedPendingItems = hydrateFeedItemsWithPlans(pendingItems, plans, conversation);
  const hydratedItems: Record<string, Object>[] = [];
  const seenIds = new Set<string>();
  for (let i = 0; i < hydratedTimeline.length; i++) {
    const entry = hydratedTimeline[i];
    const id = asString(entry['id']).trim();
    if (id) seenIds.add(id);
    hydratedItems.push(entry);
  }
  for (let i = 0; i < hydratedPendingItems.length; i++) {
    const entry = hydratedPendingItems[i];
    const id = asString(entry['id']).trim();
    if (id && seenIds.has(id)) continue;
    if (id) seenIds.add(id);
    hydratedItems.push(entry);
  }
  const olderCursor = asString(source['older_cursor']).trim();
  const pendingCursor = asString(source['pending_cursor']).trim();
  const watermark = asString(source['watermark']).trim();
  const nextCursor = asString(source['next_cursor']).trim();
  const hasMore = source['has_more'] === true;

  const rawPendingPlanIds = source['pending_plan_ids'];
  const hasPendingPlanIds = Array.isArray(rawPendingPlanIds);
  const pendingPlanIds: string[] = [];
  if (hasPendingPlanIds) {
    const arr = rawPendingPlanIds as Object[];
    for (let i = 0; i < arr.length; i++) {
      const id = asString(arr[i]).trim();
      if (id && !pendingPlanIds.includes(id)) pendingPlanIds.push(id);
    }
  }

  const rawTimelineEntries = source['timeline_entries'];
  const timelineEntries: Record<string, Object>[] = [];
  if (Array.isArray(rawTimelineEntries)) {
    const arr = rawTimelineEntries as Object[];
    for (let i = 0; i < arr.length; i++) {
      const rec = asRecord(arr[i]);
      if (rec) timelineEntries.push(rec);
    }
  }

  return {
    clearFloorSeq: wireClearFloor(source),
    clearFloorAt: validFeedTime(source['clear_floor_at']),
    items,
    pendingItems,
    hydratedItems,
    hydratedPendingItems,
    plans,
    timelineEntries,
    hasMore,
    nextCursor,
    olderCursor,
    pendingCursor,
    watermark,
    pendingPlanIds,
    hasPendingPlanIds,
    usedTailLane: Boolean(hasPendingItemsField || olderCursor || pendingCursor || watermark || Object.keys(plans).length > 0)
  };
}

/** Creates initial cursor/watermark/plan state for opening a conversation feed. */
export function createInitialTailReadState(tailSupported: boolean): TailReadState {
  return {
    tailSupported,
    olderCursor: '',
    pendingCursor: '',
    watermark: '',
    pendingComplete: !tailSupported,
    planIndex: {}
  };
}

function mergePlanIndex(
  existing: Record<string, Record<string, Object>>,
  incoming: Record<string, Record<string, Object>>
): Record<string, Record<string, Object>> {
  const next = copyRecord(existing as Record<string, Object>) as Record<string, Record<string, Object>>;
  const keys = Object.keys(incoming);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    const prev = next[key];
    const inc = incoming[key];
    if (prev && compareFeedTimes(inc['updated_at'], prev['updated_at']) < 0) {
      continue;
    }
    next[key] = inc;
  }
  return next;
}

export type TailPageLane = 'initial' | 'pending' | 'older' | 'since';

/**
 * Advances tail/pending/watermark state cleanly without overwriting unrelated cursors:
 * - `initial` tail updates `olderCursor`, `pendingCursor`, and `watermark`
 * - `pending` updates `pendingCursor` only
 * - `older` updates `olderCursor` only
 * - `since` advances `watermark` only after `nextCursor` drains so capped delta reads never skip items
 */
export function advanceTailReadState(
  state: TailReadState,
  snapshot: PagedFeedSnapshot,
  lane: TailPageLane
): TailReadState {
  const planIndex = mergePlanIndex(state.planIndex, snapshot.plans);
  let olderCursor = state.olderCursor;
  let pendingCursor = state.pendingCursor;
  let watermark = state.watermark;
  let pendingComplete = state.pendingComplete;

  if (lane === 'initial') {
    olderCursor = snapshot.olderCursor;
    pendingCursor = snapshot.pendingCursor;
    pendingComplete = pendingCursor === '';
    if (snapshot.watermark) watermark = snapshot.watermark;
  } else if (lane === 'pending') {
    pendingCursor = snapshot.pendingCursor;
    pendingComplete = pendingCursor === '';
  } else if (lane === 'older') {
    olderCursor = snapshot.olderCursor;
  } else if (lane === 'since') {
    if (!snapshot.nextCursor && snapshot.watermark) {
      watermark = snapshot.watermark;
    }
  }

  return {
    tailSupported: state.tailSupported,
    olderCursor,
    pendingCursor,
    watermark,
    pendingComplete,
    planIndex
  };
}

/**
 * Only allow pruning missing pending plans once `pending_cursor` has fully drained
 * and the hub explicitly reported `pending_plan_ids`.
 */
export function shouldPrunePendingPlans(state: TailReadState, snapshot: PagedFeedSnapshot): boolean {
  return state.pendingComplete && snapshot.hasPendingPlanIds;
}

/** Chooses the optimal next sync path (pending continuation -> watermark delta -> legacy `since`). */
export function buildNextFeedSyncPath(
  state: TailReadState,
  conversation: string,
  manager: string,
  legacySince: string = '',
  plansRef: boolean = true
): string {
  if (state.pendingCursor) {
    return buildConversationFeedPath(conversation, manager, '', '', {
      pendingCursor: state.pendingCursor,
      plansRef
    });
  }
  if (state.watermark) {
    return buildConversationFeedPath(conversation, manager, '', state.watermark, {
      plansRef
    });
  }
  return buildConversationFeedPath(conversation, manager, '', legacySince, {
    plansRef
  });
}

/** Legacy cursors use the exact wire instant; feed_tail watermarks bypass this fallback. */
export function latestFeedInstant(items: readonly Record<string, Object>[]): string {
  let newest = '';
  for (const item of items) {
    const body: Record<string, Object> = asRecord(item['body']) || {};
    for (const value of [item['at'], body['sent_at'], body['filed_at'], body['dismissed_at'], body['dismissal_updated_at']]) {
      if (typeof value === 'string' && compareFeedTimes(value, newest) > 0) newest = value;
    }
  }
  return newest;
}

/** Whether a manager roster entry or client default feature set advertises `assistant_timeline_v1`. */
export function supportsFeedTimelineMetaForManager(
  managerId: string,
  managers: readonly Object[] | undefined,
  rosterDefaultId: string | undefined,
  clientFeatures: readonly string[] | undefined
): boolean {
  if (Array.isArray(managers) && managers.length > 0) {
    for (let i = 0; i < managers.length; i++) {
      const row = managers[i] as Record<string, Object> | undefined;
      if (!row || typeof row !== 'object') continue;
      const dataFn = row['data'];
      const data = typeof dataFn === 'function' ? asRecord((dataFn as () => Object).call(row)) : asRecord(row);
      const rowId = asString(row['id']) || (data ? asString(data['id']) : '');
      if (rowId !== managerId) continue;
      if (data) {
        if (Object.prototype.hasOwnProperty.call(data, 'online') && data['online'] !== true) return false;
        if (Object.prototype.hasOwnProperty.call(data, 'assistant_timeline_v1')) {
          return data['assistant_timeline_v1'] === true;
        }
        const rawFeatures = data['features'];
        if (Array.isArray(rawFeatures)) {
          return (rawFeatures as Object[]).some((f: Object): boolean => f === 'assistant_timeline_v1');
        }
      }
      break;
    }
  }
  const defaultId = (rosterDefaultId || '').trim();
  const isDefault = !managerId || (defaultId !== '' && managerId === defaultId) ||
    ((!managers || managers.length === 0) && defaultId === '');
  return isDefault && Array.isArray(clientFeatures) && clientFeatures.includes('assistant_timeline_v1');
}

function feedTimelineEntryKey(entry: Record<string, Object>): string {
  const anchor = asRecord(entry['anchor']);
  return (anchor ? asString(anchor['item_id']) : '') || asString(entry['id']);
}

function sameFeedTimelineEntry(a: Record<string, Object>, b: Record<string, Object>): boolean {
  return asString(a['id']) === asString(b['id']) &&
    asString(a['class_id']) === asString(b['class_id']) &&
    asString(a['eligibility']) === asString(b['eligibility']) &&
    asString(a['lock_reason']) === asString(b['lock_reason']);
}

/**
 * Whether a feed `timeline_entries` record depends on live linked todo state (`audience`, `owner_requested`, or task
 * lifecycle), regardless of its current eligibility. Routine `supervision` routed receipts depend only on immutable
 * body facts, whereas `inbox_auto_forward`, `settled_dispatch`, and `active_task_card` can transition between locked
 * and movable as todo state changes.
 */
export function isTodoDependentFeedTimelineEntry(entry: Record<string, Object>): boolean {
  const anchor = asRecord(entry['anchor']);
  if (!anchor || asString(anchor['source_kind']) !== 'feed') return false;
  const classId = asString(entry['class_id']);
  return classId === 'inbox_auto_forward' || classId === 'settled_dispatch' || classId === 'active_task_card';
}

/** Whether a feed `timeline_entries` record is both todo-dependent and currently `movable`. */
export function isTodoDependentMovableFeedTimelineEntry(entry: Record<string, Object>): boolean {
  return isTodoDependentFeedTimelineEntry(entry) && asString(entry['eligibility']) === 'movable';
}

/**
 * Fails closed any cached movable todo-dependent feed `timeline_entries` (`inbox_auto_forward`, `settled_dispatch`,
 * `active_task_card`) by marking them `locked_outside` with `lock_reason: 'unknown'` until a fresh authoritative feed
 * projection replaces them, and reports `hasTodoDependent` even when entries are already locked so subsequent todo
 * edits still trigger reprojection (docs/SUPER_RULES.md rule 5).
 */
export function invalidateTodoDependentFeedTimelineEntries(
  entries: readonly Record<string, Object>[]
): { readonly entries: Record<string, Object>[]; readonly changed: boolean; readonly hasTodoDependent: boolean } {
  if (!entries.length) return { entries: entries.slice(), changed: false, hasTodoDependent: false };
  let changed = false;
  let hasTodoDependent = false;
  const next: Record<string, Object>[] = [];
  for (let i = 0; i < entries.length; i++) {
    const entry = entries[i];
    if (isTodoDependentFeedTimelineEntry(entry)) hasTodoDependent = true;
    if (isTodoDependentMovableFeedTimelineEntry(entry)) {
      changed = true;
      const locked = copyRecord(entry);
      locked['eligibility'] = 'locked_outside';
      locked['lock_reason'] = 'unknown';
      next.push(locked);
    } else {
      next.push(entry);
    }
  }
  return { entries: changed ? next : entries.slice(), changed, hasTodoDependent };
}

/** Drop feed `timeline_entries` whose anchor `item_id` is no longer retained in `items`. */
export function pruneFeedTimelineEntries(
  entries: readonly Record<string, Object>[],
  items: readonly Record<string, Object>[]
): Record<string, Object>[] {
  if (!entries.length) return entries.slice();
  const kept = new Set<string>();
  for (let i = 0; i < items.length; i++) {
    const id = asString(items[i]['id']);
    if (id) kept.add(id);
  }
  const filtered = entries.filter((entry: Record<string, Object>): boolean => {
    const anchor = asRecord(entry['anchor']);
    const itemId = anchor ? asString(anchor['item_id']) : '';
    return !itemId || kept.has(itemId);
  });
  return filtered.length === entries.length ? entries.slice() : filtered;
}

/** Collects anchored `item_id` strings from a batch of feed `timeline_entries` into `target`. */
export function collectTimelineEntryItemIds(
  entries: readonly Record<string, Object>[],
  target: Set<string>
): void {
  for (let i = 0; i < entries.length; i++) {
    const anchor = asRecord(entries[i]['anchor']);
    const itemId = anchor ? asString(anchor['item_id']) : '';
    if (itemId) target.add(itemId);
  }
}

/**
 * Converts stale todo-dependent feed `timeline_entries` whose anchor `item_id` was not covered by a fresh
 * head/tail reprojection into fail-closed `locked_outside` / `unknown` tombstones instead of deleting them,
 * so both adopted (`policy != null`) and legacy (`policy == null`) folding keep them fail-visible until their
 * older page is authoritatively re-read. Returns the uncovered item ids still awaiting reconciliation.
 */
export function tombstoneUncoveredTodoDependentFeedTimelineEntries(
  entries: readonly Record<string, Object>[],
  coveredItemIds: ReadonlySet<string>
): { readonly entries: Record<string, Object>[]; readonly changed: boolean; readonly uncoveredIds: string[] } {
  if (!entries.length) return { entries: entries.slice(), changed: false, uncoveredIds: [] };
  let changed = false;
  const uncoveredIds: string[] = [];
  const next: Record<string, Object>[] = [];
  for (let i = 0; i < entries.length; i++) {
    const entry = entries[i];
    if (!isTodoDependentFeedTimelineEntry(entry)) {
      next.push(entry);
      continue;
    }
    const anchor = asRecord(entry['anchor']);
    const itemId = anchor ? asString(anchor['item_id']) : '';
    if (!itemId || !coveredItemIds.has(itemId)) {
      if (itemId) uncoveredIds.push(itemId);
      if (asString(entry['eligibility']) !== 'locked_outside' || asString(entry['lock_reason']) !== 'unknown') {
        changed = true;
        const locked = copyRecord(entry);
        locked['eligibility'] = 'locked_outside';
        locked['lock_reason'] = 'unknown';
        next.push(locked);
      } else {
        next.push(entry);
      }
    } else {
      next.push(entry);
    }
  }
  return { entries: changed ? next : entries.slice(), changed, uncoveredIds };
}

/**
 * Reports whether any todo-dependent entry in `incoming` disagrees with an already-held entry for the same item id
 * (indicating a delayed/out-of-order live push for an existing item rather than a brand-new post-reconciliation item).
 */
export function conflictsWithHeldTodoDependentTimelineEntry(
  existing: readonly Record<string, Object>[],
  incoming: readonly Record<string, Object>[]
): boolean {
  if (!existing.length || !incoming.length) return false;
  const existingByKey = new Map<string, Record<string, Object>[]>();
  for (let i = 0; i < existing.length; i++) {
    const key = feedTimelineEntryKey(existing[i]);
    if (!key) continue;
    let list = existingByKey.get(key);
    if (!list) { list = []; existingByKey.set(key, list); }
    list.push(existing[i]);
  }
  for (let i = 0; i < incoming.length; i++) {
    const entry = incoming[i];
    if (!isTodoDependentFeedTimelineEntry(entry)) continue;
    const key = feedTimelineEntryKey(entry);
    const held = key ? existingByKey.get(key) : undefined;
    if (held && held.length > 0 && held.some((prev: Record<string, Object>): boolean => !sameFeedTimelineEntry(prev, entry))) {
      return true;
    }
  }
  return false;
}

/** Retains only uncovered ids still present in `items` and not yet refreshed in `refreshedIds`. */
export function pruneUncoveredTodoTimelineIds(
  uncovered: ReadonlySet<string>,
  items: readonly Record<string, Object>[],
  refreshedIds?: ReadonlySet<string>
): Set<string> {
  if (!uncovered.size) return new Set<string>();
  const kept = new Set<string>();
  for (let i = 0; i < items.length; i++) {
    const id = asString(items[i]['id']);
    if (id) kept.add(id);
  }
  const next = new Set<string>();
  uncovered.forEach((id: string): void => {
    if (kept.has(id) && !(refreshedIds && refreshedIds.has(id))) next.add(id);
  });
  return next;
}

/** Merge incoming feed `timeline_entries`, preserving intra-batch conflicts so callers fail closed. */
export function mergeFeedTimelineEntries(
  existing: readonly Record<string, Object>[],
  incoming: readonly Record<string, Object>[],
  items: readonly Record<string, Object>[],
  lockTodoDependentMovableIncoming: boolean = false
): Record<string, Object>[] {
  const usable = lockTodoDependentMovableIncoming
    ? invalidateTodoDependentFeedTimelineEntries(incoming).entries
    : incoming;
  if (!usable.length) return pruneFeedTimelineEntries(existing, items);
  const incomingByKey = new Map<string, Record<string, Object>[]>();
  for (let i = 0; i < usable.length; i++) {
    const entry = usable[i];
    const key = feedTimelineEntryKey(entry);
    if (!key) continue;
    let list = incomingByKey.get(key);
    if (!list) { list = []; incomingByKey.set(key, list); }
    if (!list.some((prev: Record<string, Object>): boolean => sameFeedTimelineEntry(prev, entry))) {
      list.push(entry);
    }
  }
  const byKey = new Map<string, Record<string, Object>[]>();
  for (let i = 0; i < existing.length; i++) {
    const entry = existing[i];
    const key = feedTimelineEntryKey(entry);
    if (!key) continue;
    let list = byKey.get(key);
    if (!list) { list = []; byKey.set(key, list); }
    list.push(entry);
  }
  incomingByKey.forEach((list: Record<string, Object>[], key: string): void => { byKey.set(key, list); });
  const merged: Record<string, Object>[] = [];
  byKey.forEach((list: Record<string, Object>[]): void => {
    for (let i = 0; i < list.length; i++) merged.push(list[i]);
  });
  return pruneFeedTimelineEntries(merged, items);
}
