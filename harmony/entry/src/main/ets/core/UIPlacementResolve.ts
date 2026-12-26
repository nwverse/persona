// Server-resolved UI placements consumer and bounded offline/legacy fallback merge (#42204, #28869).
//
// When the Hub advertises `ui_placements_resolved_v1` alongside `ui_placements_entry_presentation_v1`,
// GET /api/v1/navigation/placements?view=ui_placements_entry_presentation_v1&resolved=harmony returns
// server-computed `resolved` regions containing every entry (including unadopted released entries) in
// final display order with source and count_rule.
//
// When `resolved` is absent (older Hub, offline cache, or post-write instant preview before the
// authoritative reread finishes), `mergeReleasedWithEffective` is the single small fallback function
// that merges shipped released constants with `effective` (or projected layout) while keeping
// unadopted entries in their shipped slots and ignoring dormant unbound choices.

import {
  parseUIPlacementCountRule,
  parseUIPlacementResolvedSource,
  parseUIPlacementVisibility,
} from '../models/UIPlacementsWire';
import type {
  UIPlacementBucket,
  UIPlacementCountRule,
  UIPlacementEntry,
  UIPlacementID,
  UIPlacementIndent,
  UIPlacementRegionID,
  UIPlacementResolvedBucket,
  UIPlacementResolvedEntry,
  UIPlacementResolvedSource,
  UIPlacementSlotID,
  UIPlacementVariantID,
  UIPlacementVisibility,
} from '../models/UIPlacementsWire';
import type { UIPlacementRead } from './UIPlacementsLegacyCompat';

export interface HarmonyReleasedEntry {
  readonly id: UIPlacementID;
  readonly visibility: UIPlacementVisibility;
  readonly slot?: UIPlacementSlotID;
  readonly variant?: UIPlacementVariantID;
}

export interface HarmonyReleasedRegion {
  readonly regionId: UIPlacementRegionID;
  readonly mount?: string;
  readonly countRule: UIPlacementCountRule;
  readonly limit?: number;
  readonly entries: readonly HarmonyReleasedEntry[];
  readonly allowDynamicIds?: boolean;
}

export interface ApplyCountRuleOptions {
  readonly isAvailable?: (entry: UIPlacementResolvedEntry) => boolean;
  readonly protectedIds?: ReadonlySet<UIPlacementID>;
  readonly protectedCount?: number;
  readonly currentPageId?: UIPlacementID;
}

export interface AppliedResolvedRegion {
  readonly scope: string;
  readonly regionId: UIPlacementRegionID;
  readonly mount?: string;
  readonly countRule: UIPlacementCountRule;
  readonly limit?: number;
  readonly variant?: UIPlacementVariantID;
  readonly indent?: UIPlacementIndent;
  readonly fromServerResolved: boolean;
  readonly entries: readonly UIPlacementResolvedEntry[];
  readonly pinned: readonly UIPlacementResolvedEntry[];
  readonly more: readonly UIPlacementResolvedEntry[];
  readonly hidden: readonly UIPlacementResolvedEntry[];
}

function normalizeVisibility(raw: string | undefined): UIPlacementVisibility | undefined {
  if (!raw) return undefined;
  const parsed = parseUIPlacementVisibility(raw);
  return typeof parsed === 'string' ? parsed : undefined;
}

function normalizeCountRule(raw: string | undefined, fallback: UIPlacementCountRule): UIPlacementCountRule {
  if (!raw) return fallback;
  const parsed = parseUIPlacementCountRule(raw);
  return typeof parsed === 'string' ? parsed : fallback;
}

function normalizeSource(raw: string | undefined): UIPlacementResolvedSource {
  if (!raw) return 'adopted';
  const parsed = parseUIPlacementResolvedSource(raw);
  return typeof parsed === 'string' ? parsed : 'adopted';
}

function normalizeLimit(raw: number | undefined): number | undefined {
  return typeof raw === 'number' && Number.isInteger(raw) && raw >= 0 ? raw : undefined;
}

/** Find an exact server-resolved region for `harmony:<formFactor>`, `regionId`, and optional `mount`. */
export function findResolvedRegion(
  resolved: readonly UIPlacementResolvedBucket[] | undefined,
  scope: string,
  regionId: UIPlacementRegionID,
  mount?: string,
): UIPlacementResolvedBucket | undefined {
  if (!Array.isArray(resolved)) return undefined;
  return resolved.find((bucket: UIPlacementResolvedBucket) =>
    bucket?.scope === scope &&
    bucket.region_id === regionId &&
    (bucket.mount ?? undefined) === mount);
}

/**
 * Single small fallback merge function for offline / older-Hub / instant-preview states when
 * server `resolved` is absent.
 *
 * Keeps shipped released order as the base: adopted Harmony-bound entries permute only among the
 * slots they occupy, unadopted entries remain in their shipped slots with `source: 'released'`,
 * and dormant entries without a Harmony binding have no effect.
 */
export function mergeReleasedWithEffective(
  released: HarmonyReleasedRegion,
  scope: string,
  effectiveBucket: UIPlacementBucket | undefined,
  overriddenIds: ReadonlySet<UIPlacementID> = new Set<UIPlacementID>(),
): UIPlacementResolvedBucket {
  const releasedById = new Map<UIPlacementID, HarmonyReleasedEntry>();
  for (const item of released.entries) releasedById.set(item.id, item);

  const liveById = new Map<UIPlacementID, UIPlacementEntry>();
  const liveOrder: UIPlacementID[] = [];
  if (effectiveBucket && Array.isArray(effectiveBucket.entries)) {
    for (const entry of effectiveBucket.entries) {
      if (!entry || typeof entry.id !== 'string' || !entry.id) continue;
      // Dormant choices without an active Harmony binding never affect resolved output.
      if (!entry.binding?.hosts.includes('harmony')) continue;
      const vis = normalizeVisibility(entry.visibility);
      if (!vis) continue;
      if (!released.allowDynamicIds && !releasedById.has(entry.id)) continue;
      if (!liveById.has(entry.id)) liveOrder.push(entry.id);
      liveById.set(entry.id, { ...entry, visibility: vis });
    }
  }

  let finalIds: UIPlacementID[];
  if (released.allowDynamicIds) {
    finalIds = liveOrder;
  } else {
    let liveIdx = 0;
    finalIds = released.entries.map((item: HarmonyReleasedEntry): UIPlacementID =>
      liveById.has(item.id) ? liveOrder[liveIdx++] : item.id);
  }

  const entries: UIPlacementResolvedEntry[] = [];
  for (const id of finalIds) {
    const live = liveById.get(id);
    const shipped = releasedById.get(id);
    if (live && live.visibility) {
      const resolvedEntry: UIPlacementResolvedEntry = {
        id,
        visibility: live.visibility,
        source: overriddenIds.has(id) ? 'override' : 'adopted',
      };
      const slot = live.slot ?? shipped?.slot;
      const variant = live.variant ?? shipped?.variant;
      if (slot !== undefined) resolvedEntry.slot = slot;
      if (variant !== undefined) resolvedEntry.variant = variant;
      entries.push(resolvedEntry);
    } else if (shipped) {
      const resolvedEntry: UIPlacementResolvedEntry = {
        id: shipped.id,
        visibility: shipped.visibility,
        source: 'released',
      };
      if (shipped.slot !== undefined) resolvedEntry.slot = shipped.slot;
      if (shipped.variant !== undefined) resolvedEntry.variant = shipped.variant;
      entries.push(resolvedEntry);
    }
  }

  const result: UIPlacementResolvedBucket = {
    scope,
    region_id: released.regionId,
    count_rule: released.countRule,
    entries,
  };
  if (released.mount !== undefined) result.mount = released.mount;
  const limit = normalizeLimit(effectiveBucket?.limit) ?? normalizeLimit(released.limit);
  if (limit !== undefined) result.limit = limit;
  if (effectiveBucket?.variant !== undefined) result.variant = effectiveBucket.variant;
  if (effectiveBucket?.indent !== undefined) result.indent = effectiveBucket.indent;
  return result;
}

/**
 * Resolve a region by preferring server `resolved` when present and falling back to
 * `mergeReleasedWithEffective` when `resolved` is absent.
 */
export function resolveRegionWithFallback(
  read: UIPlacementRead | undefined,
  scope: string,
  released: HarmonyReleasedRegion,
  fallbackEffective?: UIPlacementBucket,
  overriddenIds?: ReadonlySet<UIPlacementID>,
): { bucket: UIPlacementResolvedBucket; fromServerResolved: boolean } {
  const serverBucket = findResolvedRegion(read?.resolved, scope, released.regionId, released.mount);
  if (serverBucket) {
    const releasedById = new Map<UIPlacementID, HarmonyReleasedEntry>();
    for (const item of released.entries) releasedById.set(item.id, item);
    const seen = new Set<UIPlacementID>();
    const entries: UIPlacementResolvedEntry[] = [];
    for (const raw of Array.isArray(serverBucket.entries) ? serverBucket.entries : []) {
      if (!raw || typeof raw.id !== 'string' || !raw.id || seen.has(raw.id)) continue;
      if (!released.allowDynamicIds && !releasedById.has(raw.id)) continue;
      const vis = normalizeVisibility(raw.visibility);
      if (!vis) continue;
      seen.add(raw.id);
      const shipped = releasedById.get(raw.id);
      const entry: UIPlacementResolvedEntry = {
        id: raw.id,
        visibility: vis,
        source: normalizeSource(raw.source),
      };
      const slot = raw.slot ?? shipped?.slot;
      const variant = raw.variant ?? shipped?.variant;
      if (slot !== undefined) entry.slot = slot;
      if (variant !== undefined) entry.variant = variant;
      entries.push(entry);
    }
    if (!released.allowDynamicIds) {
      for (const shipped of released.entries) {
        if (seen.has(shipped.id)) continue;
        const entry: UIPlacementResolvedEntry = {
          id: shipped.id,
          visibility: shipped.visibility,
          source: 'released',
        };
        if (shipped.slot !== undefined) entry.slot = shipped.slot;
        if (shipped.variant !== undefined) entry.variant = shipped.variant;
        entries.push(entry);
      }
    }
    const normalized: UIPlacementResolvedBucket = {
      scope: serverBucket.scope,
      region_id: serverBucket.region_id,
      count_rule: normalizeCountRule(serverBucket.count_rule, released.countRule),
      entries,
    };
    if (serverBucket.mount !== undefined) normalized.mount = serverBucket.mount;
    else if (released.mount !== undefined) normalized.mount = released.mount;
    const limit = normalizeLimit(serverBucket.limit) ?? normalizeLimit(released.limit);
    if (limit !== undefined) normalized.limit = limit;
    if (serverBucket.variant !== undefined) normalized.variant = serverBucket.variant;
    if (serverBucket.indent !== undefined) normalized.indent = serverBucket.indent;
    return { bucket: normalized, fromServerResolved: true };
  }

  const effectiveBucket = fallbackEffective ?? read?.effective?.find((bucket: UIPlacementBucket) =>
    bucket?.scope === scope && bucket.region_id === released.regionId);
  return {
    bucket: mergeReleasedWithEffective(released, scope, effectiveBucket, overriddenIds),
    fromServerResolved: false,
  };
}

/**
 * Apply runtime availability, protected guards, and the region's declared `count_rule`:
 * - `overflow`: cap visible pinned entries at `limit`; excess spills into `more`.
 * - `truncate`: cap visible pinned entries at `limit`; excess is omitted.
 * - `protected_total`: reserve `protectedCount` slots against `limit` (0 = unlimited) and keep `currentPageId`.
 * - `content` / `none`: keep all pinned/more controls intact; `limit` is passed through to the host.
 */
export function applyResolvedCountRule(
  bucket: UIPlacementResolvedBucket,
  fromServerResolved: boolean,
  options?: ApplyCountRuleOptions,
): AppliedResolvedRegion {
  const available: UIPlacementResolvedEntry[] = [];
  for (const entry of bucket.entries) {
    if (options?.isAvailable && !options.isAvailable(entry)) continue;
    if (options?.protectedIds?.has(entry.id) && entry.visibility === 'hidden') {
      available.push({ ...entry, visibility: 'pinned' });
    } else {
      available.push(entry);
    }
  }

  const rawPinned: UIPlacementResolvedEntry[] = [];
  const explicitMore: UIPlacementResolvedEntry[] = [];
  const hidden: UIPlacementResolvedEntry[] = [];
  for (const entry of available) {
    if (entry.visibility === 'pinned') rawPinned.push(entry);
    else if (entry.visibility === 'more') explicitMore.push(entry);
    else hidden.push(entry);
  }

  const limit = normalizeLimit(bucket.limit);
  let pinned: UIPlacementResolvedEntry[] = rawPinned;
  let spilled: UIPlacementResolvedEntry[] = [];

  if (limit !== undefined) {
    if (bucket.count_rule === 'overflow') {
      pinned = rawPinned.slice(0, limit);
      spilled = rawPinned.slice(limit).map((entry: UIPlacementResolvedEntry): UIPlacementResolvedEntry =>
        ({ ...entry, visibility: 'more' }));
    } else if (bucket.count_rule === 'truncate') {
      pinned = rawPinned.slice(0, limit);
    } else if (bucket.count_rule === 'protected_total' && limit > 0) {
      const reserved = Math.max(0, options?.protectedCount ?? 0);
      const optionalSlots = Math.max(0, limit - reserved);
      pinned = rawPinned.slice(0, optionalSlots);
      spilled = rawPinned.slice(optionalSlots).map((entry: UIPlacementResolvedEntry): UIPlacementResolvedEntry =>
        ({ ...entry, visibility: 'more' }));
      const currentId = options?.currentPageId;
      if (currentId && !pinned.some((entry: UIPlacementResolvedEntry) => entry.id === currentId)) {
        const currentIdx = spilled.findIndex((entry: UIPlacementResolvedEntry) => entry.id === currentId);
        if (currentIdx >= 0) {
          const promoted: UIPlacementResolvedEntry = { ...spilled[currentIdx], visibility: 'pinned' };
          spilled.splice(currentIdx, 1);
          if (pinned.length > 0 && optionalSlots > 0) {
            const demoted = pinned.pop()!;
            spilled.unshift({ ...demoted, visibility: 'more' });
          }
          pinned.push(promoted);
        }
      }
    }
  }

  return {
    scope: bucket.scope,
    regionId: bucket.region_id,
    mount: bucket.mount,
    countRule: bucket.count_rule,
    limit,
    variant: bucket.variant,
    indent: bucket.indent,
    fromServerResolved,
    entries: available,
    pinned,
    more: [...spilled, ...explicitMore],
    hidden,
  };
}
