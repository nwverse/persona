// Local Layout History & anti-churn coalescing store for Settings v2 › Interface Layout (#28869 Phase 7-2).
// Loaded lazily inside the InterfaceLayoutPage chunk (never imported by startup/first-screen code).
// Persisted entries are partitioned per hub & sign-in via `scopedKey` (`feed-cache.ts`), so sign-out or
// switching accounts clears prior snapshots and never leaks history across accounts.
import { subscribeCredentialOwner } from "../../lib/api";
import { feedCacheScope, scopedKey } from "../../lib/feed-cache";
import type { OverviewEntry } from "../../lib/overview-cards";
import { chosen, readPrefs, type SidebarPrefs } from "../../lib/sidebar-pages";
import type { PrivatePlacements, PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementEdit } from "../../lib/ui-placements-edits";
import { projectUIPlacements, scopeLayers } from "../../lib/ui-placements-projection";
import {
  UIPLACEMENT_VISIBILITIES,
  uIPlacementID,
  uIPlacementRegionID,
  uIPlacementVariantID,
  type UIPlacementBucket,
  type UIPlacementConfirmation,
  type UIPlacementID,
  type UIPlacementRegionID,
  type UIPlacementScope,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  COMPOSER_SAVED_PROMPTS_REGION,
  savedPromptIDFromPlacementID,
} from "../chat/composer-saved-prompt-placements";

export const LAYOUT_HISTORY_COOLDOWN_MS = 10 * 60 * 1000;
export const LAYOUT_HISTORY_MAX_ENTRIES = 6;
export const LAYOUT_HISTORY_STORAGE_PREFIX = "uiLayoutHistory.v1:";

export type LayoutSnapshotReason =
  | "pre_edit"
  | "settled"
  | "before_restore"
  | "before_rollback";

export interface LayoutHistoryEntryOverride {
  id: string;
  visibility: UIPlacementVisibility;
}

export interface LayoutHistoryRegionState {
  region_id: string;
  entries?: LayoutHistoryEntryOverride[];
  order?: string[];
  limit?: number;
  variant?: string;
}

export interface LayoutHistoryPrivateState {
  managerId: string;
  override: LayoutHistoryRegionState | null;
}

export interface LayoutHistoryPayload {
  publicOverrides: LayoutHistoryRegionState[];
  privateSavedPrompts?: LayoutHistoryPrivateState;
  sidebarPrefs?: SidebarPrefs;
  overviewPrefs?: OverviewEntry[];
}

export interface LayoutHistorySummary {
  publicRegions: number;
  publicOverrides: number;
  hasPrivateOverrides: boolean;
  hasSidebarCustom: boolean;
  hasOverviewCustom: boolean;
  regionIds: string[];
}

export interface LayoutHistoryEntry {
  id: string;
  scope: string;
  createdAt: number;
  reason: LayoutSnapshotReason;
  fingerprint: string;
  payload: LayoutHistoryPayload;
  summary: LayoutHistorySummary;
}

export interface LayoutHistoryStoreOptions {
  storage?: Storage | null;
  now?: () => number;
  cooldownMs?: number;
  maxEntries?: number;
  /** Sign-in scope partitioner (defaults to `feedCacheScope` in browser mode; returns `null` when signed out). */
  signInScope?: () => string | null;
}

export interface LayoutHistoryStore {
  getEntries(scope: string): readonly LayoutHistoryEntry[];
  subscribe(listener: () => void): () => void;
  hasActiveSession(scope: string): boolean;
  recordEdit(
    scope: string,
    preEditPayload: LayoutHistoryPayload,
    postEditPayload?: LayoutHistoryPayload,
  ): { capturedBaseline: boolean };
  updatePending(scope: string, payload: LayoutHistoryPayload): void;
  sealSession(
    scope: string,
    latestPayload?: LayoutHistoryPayload,
    reason?: LayoutSnapshotReason,
  ): boolean;
  captureBeforeAction(
    scope: string,
    currentPayload: LayoutHistoryPayload,
    reason: "before_restore" | "before_rollback",
  ): boolean;
  removeEntry(scope: string, entryId: string): boolean;
  clearScope(scope: string): void;
  dispose(): void;
}

interface ActiveEditSession {
  scope: string;
  startedAt: number;
  lastEditAt: number;
  pendingPayload: LayoutHistoryPayload | null;
  pendingFingerprint: string | null;
  dirty: boolean;
  timer?: ReturnType<typeof setTimeout>;
}

const textEncoder = new TextEncoder();

function compareCodeUnits(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

function isVisibility(value: unknown): value is UIPlacementVisibility {
  return typeof value === "string" && (UIPLACEMENT_VISIBILITIES as readonly string[]).includes(value);
}

/** Deterministic 64-bit FNV-1a hex fingerprint for canonical content deduplication. */
export function fnv1a64Hex(input: string): string {
  let hash = 0xcbf29ce484222325n;
  for (const byte of textEncoder.encode(input)) {
    hash = BigInt.asUintN(64, (hash ^ BigInt(byte)) * 0x100000001b3n);
  }
  return hash.toString(16).padStart(16, "0");
}

function canonicalizeRegionState(raw: LayoutHistoryRegionState | null | undefined): LayoutHistoryRegionState | null {
  if (!raw || typeof raw.region_id !== "string" || !raw.region_id) return null;
  const entriesMap = new Map<string, UIPlacementVisibility>();
  for (const entry of raw.entries ?? []) {
    if (entry && typeof entry.id === "string" && entry.id && isVisibility(entry.visibility)) {
      entriesMap.set(entry.id, entry.visibility);
    }
  }
  const entries = [...entriesMap.entries()]
    .sort(([a], [b]) => compareCodeUnits(a, b))
    .map(([id, visibility]) => ({ id, visibility }));

  const orderSeen = new Set<string>();
  const order: string[] = [];
  for (const id of raw.order ?? []) {
    if (typeof id === "string" && id && !orderSeen.has(id)) {
      orderSeen.add(id);
      order.push(id);
    }
  }

  const limit = typeof raw.limit === "number" && Number.isFinite(raw.limit) ? raw.limit : undefined;
  const variant = typeof raw.variant === "string" && raw.variant.length > 0 ? raw.variant : undefined;

  if (!entries.length && !order.length && limit === undefined && variant === undefined) {
    return null;
  }

  const out: LayoutHistoryRegionState = { region_id: raw.region_id };
  if (entries.length) out.entries = entries;
  if (order.length) out.order = order;
  if (limit !== undefined) out.limit = limit;
  if (variant !== undefined) out.variant = variant;
  return out;
}

export function canonicalizeSidebarPrefs(prefs: SidebarPrefs | undefined): SidebarPrefs | undefined {
  if (!prefs) return undefined;
  const normalized = readPrefs(prefs);
  if (!chosen(normalized)) return undefined;

  const { order, shown, hidden, more, groups, assign, removed, ...other } = normalized;
  const out: SidebarPrefs = {
    order: [...order],
    shown: [...shown].sort(compareCodeUnits),
    hidden: [...hidden].sort(compareCodeUnits),
  };
  if (typeof more === "boolean") out.more = more;
  if (groups?.length) {
    out.groups = groups.map((g) => (g.title ? { id: g.id, title: g.title } : { id: g.id }));
  }
  if (assign && Object.keys(assign).length) {
    out.assign = Object.fromEntries(
      Object.entries(assign).sort(([a], [b]) => compareCodeUnits(a, b)),
    );
  }
  if (removed?.length) {
    out.removed = [...removed].sort(compareCodeUnits);
  }
  for (const key of Object.keys(other).sort(compareCodeUnits)) {
    (out as Record<string, unknown>)[key] = (other as Record<string, unknown>)[key];
  }
  return out;
}

export function canonicalizeOverviewPrefs(prefs: readonly OverviewEntry[] | undefined): OverviewEntry[] | undefined {
  if (!prefs?.length) return undefined;
  const out: OverviewEntry[] = [];
  for (const item of prefs) {
    if (!item || typeof item !== "object") continue;
    if ("section" in item && typeof item.section === "string" && item.section) {
      out.push(item.hidden ? { section: item.section, hidden: true } : { section: item.section });
    } else if (
      "extension" in item &&
      typeof item.extension === "string" &&
      item.extension &&
      typeof item.id === "string" &&
      item.id
    ) {
      out.push({
        extension: item.extension,
        id: item.id,
        ...(item.hidden ? { hidden: true } : {}),
        ...(item.span === "full" || item.span === "half" ? { span: item.span } : {}),
      });
    }
  }
  return out.length ? out : undefined;
}

export function canonicalizeLayoutPayload(payload: LayoutHistoryPayload): LayoutHistoryPayload {
  const byRegion = new Map<string, LayoutHistoryRegionState>();
  for (const region of payload.publicOverrides ?? []) {
    const clean = canonicalizeRegionState(region);
    if (clean) byRegion.set(clean.region_id, clean);
  }
  const publicOverrides = [...byRegion.values()].sort((a, b) => compareCodeUnits(a.region_id, b.region_id));

  const out: LayoutHistoryPayload = { publicOverrides };

  if (payload.privateSavedPrompts && payload.privateSavedPrompts.managerId) {
    const cleanPrivate = canonicalizeRegionState(payload.privateSavedPrompts.override);
    out.privateSavedPrompts = {
      managerId: payload.privateSavedPrompts.managerId,
      override: cleanPrivate,
    };
  }

  const sidebarPrefs = canonicalizeSidebarPrefs(payload.sidebarPrefs);
  if (sidebarPrefs) out.sidebarPrefs = sidebarPrefs;

  const overviewPrefs = canonicalizeOverviewPrefs(payload.overviewPrefs);
  if (overviewPrefs) out.overviewPrefs = overviewPrefs;

  return out;
}

/** Deterministic content hash ignoring volatile revisions, timestamps, and object key order. */
export function fingerprintLayoutPayload(payload: LayoutHistoryPayload): string {
  const canonical = canonicalizeLayoutPayload(payload);
  const hashable = {
    publicOverrides: canonical.publicOverrides,
    privateOverride: canonical.privateSavedPrompts?.override ?? null,
    privateManager: canonical.privateSavedPrompts?.override ? canonical.privateSavedPrompts.managerId : null,
    sidebarPrefs: canonical.sidebarPrefs ?? null,
    overviewPrefs: canonical.overviewPrefs ?? null,
  };
  return fnv1a64Hex(JSON.stringify(hashable));
}

function countRegionLeaves(region: LayoutHistoryRegionState): number {
  let count = region.entries?.length ?? 0;
  if (region.order?.length) count += 1;
  if (region.limit !== undefined) count += 1;
  if (region.variant !== undefined) count += 1;
  return count;
}

export function summarizeLayoutPayload(payload: LayoutHistoryPayload): LayoutHistorySummary {
  const canonical = canonicalizeLayoutPayload(payload);
  let publicOverrides = 0;
  const regionIds: string[] = [];
  for (const region of canonical.publicOverrides) {
    publicOverrides += countRegionLeaves(region);
    if (regionIds.length < 3) regionIds.push(region.region_id);
  }
  return {
    publicRegions: canonical.publicOverrides.length,
    publicOverrides,
    hasPrivateOverrides: Boolean(canonical.privateSavedPrompts?.override),
    hasSidebarCustom: Boolean(canonical.sidebarPrefs),
    hasOverviewCustom: Boolean(canonical.overviewPrefs?.length),
    regionIds,
  };
}

/** Extract all explicit override buckets strictly at `scope` from a layout's overrides sheet. */
export function extractScopeOverrides(
  overrides: readonly UIPlacementBucket[] | undefined,
  scope: UIPlacementScope,
): LayoutHistoryRegionState[] {
  if (!overrides?.length) return [];
  const merged = new Map<string, LayoutHistoryRegionState>();
  for (const bucket of overrides) {
    if (bucket.scope !== scope) continue;
    const prev = merged.get(bucket.region_id);
    const entryMap = new Map<string, UIPlacementVisibility>(
      (prev?.entries ?? []).map((e) => [e.id, e.visibility]),
    );
    for (const entry of bucket.entries ?? []) {
      if (entry.visibility && isVisibility(entry.visibility)) {
        entryMap.set(entry.id, entry.visibility);
      }
    }
    const next: LayoutHistoryRegionState = {
      region_id: bucket.region_id,
      ...(entryMap.size
        ? { entries: [...entryMap.entries()].map(([id, visibility]) => ({ id, visibility })) }
        : {}),
      ...(bucket.order?.length ? { order: [...bucket.order] } : prev?.order ? { order: prev.order } : {}),
      ...(bucket.limit !== undefined ? { limit: bucket.limit } : prev?.limit !== undefined ? { limit: prev.limit } : {}),
      ...(bucket.variant !== undefined ? { variant: bucket.variant } : prev?.variant !== undefined ? { variant: prev.variant } : {}),
    };
    const clean = canonicalizeRegionState(next);
    if (clean) merged.set(clean.region_id, clean);
  }
  return [...merged.values()].sort((a, b) => compareCodeUnits(a.region_id, b.region_id));
}

export function extractRegionOverride(
  overrides: readonly UIPlacementBucket[] | undefined,
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): LayoutHistoryRegionState | null {
  return extractScopeOverrides(overrides, scope).find((r) => r.region_id === regionId) ?? null;
}

/** Capture a clean canonical snapshot of the active scope's layout state. */
export function captureLayoutHistoryPayload(opts: {
  publicSnapshot: PublicPlacements | undefined;
  privateSnapshot: PrivatePlacements | undefined;
  scope: UIPlacementScope;
  managerId: string;
  sidebarPrefs: SidebarPrefs;
  overviewPrefs: readonly OverviewEntry[];
}): LayoutHistoryPayload {
  const publicOverrides = extractScopeOverrides(opts.publicSnapshot?.layout.overrides, opts.scope);
  const privateMatches =
    Boolean(opts.managerId) &&
    opts.privateSnapshot?.layout.owner.kind === "assistant_private" &&
    opts.privateSnapshot.layout.owner.manager_id === opts.managerId;

  return canonicalizeLayoutPayload({
    publicOverrides,
    ...(privateMatches
      ? {
          privateSavedPrompts: {
            managerId: opts.managerId,
            override: extractRegionOverride(
              opts.privateSnapshot!.layout.overrides,
              COMPOSER_SAVED_PROMPTS_REGION,
              opts.scope,
            ),
          },
        }
      : {}),
    sidebarPrefs: opts.sidebarPrefs,
    overviewPrefs: [...opts.overviewPrefs],
  });
}

// ── Atomic Rollback Operation Builders (single-writer compatible) ──

function activeEntriesAndVariantsAt(
  snapshot: PublicPlacements,
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): {
  activeEntries: Map<string, string[]>;
  allowedVariants: Set<string>;
} {
  const layers = new Set(scopeLayers(scope));
  const activeEntries = new Map<string, string[]>();
  const allowedVariants = new Set<string>();
  for (const bucket of snapshot.recommendation.baseline) {
    if (bucket.region_id !== regionId || !layers.has(bucket.scope)) continue;
    if (bucket.variant) allowedVariants.add(bucket.variant);
    for (const entry of bucket.entries ?? []) {
      if (entry.binding !== undefined) activeEntries.set(entry.id, entry.binding.hosts);
    }
  }
  for (const choice of snapshot.recommendation.variant_choices ?? []) {
    if (choice.region_id === regionId && layers.has(choice.scope)) {
      for (const variant of choice.variants) allowedVariants.add(variant);
    }
  }
  return { activeEntries, allowedVariants };
}

function buildAnchoredOrderMoves(
  regionId: UIPlacementRegionID,
  currentOrder: readonly UIPlacementID[],
  desiredOrder: readonly UIPlacementID[],
): UIPlacementEdit[] {
  if (desiredOrder.length < 2) return [];
  if (desiredOrder.every((id, i) => id === currentOrder[i])) return [];

  const working = [...currentOrder];
  const ops: UIPlacementEdit[] = [];
  for (let i = desiredOrder.length - 2; i >= 0; i--) {
    const id = desiredOrder[i]!;
    const before_id = desiredOrder[i + 1]!;
    const idx = working.indexOf(id);
    if (idx < 0 || !working.includes(before_id)) continue;
    if (working[idx + 1] === before_id) continue;
    working.splice(idx, 1);
    working.splice(working.indexOf(before_id), 0, id);
    ops.push({ op: "move_before", target: { region_id: regionId, id }, before_id });
  }
  return ops;
}

/**
 * Compute an atomic single-writer PATCH batch transitioning `current`'s overrides at `scope`
 * to match `targetOverrides` (only touching active entries/variants recognized by the server).
 */
export function buildRollbackOps(
  current: PublicPlacements,
  scope: UIPlacementScope,
  targetOverrides: readonly LayoutHistoryRegionState[],
  allowedRegionIds?: ReadonlySet<string>,
): UIPlacementEdit[] {
  const currentList = extractScopeOverrides(current.layout.overrides, scope);
  const currentByRegion = new Map(currentList.map((r) => [r.region_id, r]));
  const targetByRegion = new Map(
    targetOverrides
      .map((r) => canonicalizeRegionState(r))
      .filter((r): r is LayoutHistoryRegionState => r !== null)
      .map((r) => [r.region_id, r]),
  );

  const projectedByRegion = new Map(
    projectUIPlacements(current.layout, current.recommendation, scope).map((b) => [b.region_id as string, b]),
  );

  const allRegions = [...new Set([...currentByRegion.keys(), ...targetByRegion.keys()])].sort(compareCodeUnits);
  const adoptConfirmations: { target: { region_id: UIPlacementRegionID; id: UIPlacementID }; leaf: "binding" }[] = [];
  const ops: UIPlacementEdit[] = [];

  for (const rawRegionId of allRegions) {
    if (allowedRegionIds && !allowedRegionIds.has(rawRegionId)) continue;
    const regionId = uIPlacementRegionID(rawRegionId);
    const cur = currentByRegion.get(rawRegionId);
    const tgt = targetByRegion.get(rawRegionId);
    const { activeEntries, allowedVariants } = activeEntriesAndVariantsAt(current, regionId, scope);
    if (activeEntries.size === 0 && allowedVariants.size === 0) continue;

    const projected = projectedByRegion.get(rawRegionId);
    const liveIds = new Set<string>(
      (projected?.entries ?? []).filter((e) => e.binding?.hosts.includes("web")).map((e) => e.id),
    );
    const adoptedInBatch = new Set<string>();

    // 1. Visibility overrides
    const curVis = new Map<string, UIPlacementVisibility>((cur?.entries ?? []).map((e) => [e.id, e.visibility]));
    const tgtVis = new Map<string, UIPlacementVisibility>((tgt?.entries ?? []).map((e) => [e.id, e.visibility]));

    for (const [entryId, desiredVis] of tgtVis) {
      const hosts = activeEntries.get(entryId);
      if (!hosts) continue;
      if (curVis.get(entryId) === desiredVis && liveIds.has(entryId)) continue;
      if (!liveIds.has(entryId)) {
        if (!hosts.includes("web")) continue;
        adoptConfirmations.push({
          target: { region_id: regionId, id: uIPlacementID(entryId) },
          leaf: "binding",
        });
        adoptedInBatch.add(entryId);
      }
      ops.push({
        op: "set_visibility",
        target: { region_id: regionId, id: uIPlacementID(entryId) },
        visibility: desiredVis,
      });
    }

    for (const entryId of curVis.keys()) {
      if (tgtVis.has(entryId)) continue;
      if (!activeEntries.has(entryId)) continue;
      ops.push({
        op: "clear_override",
        target: { region_id: regionId, id: uIPlacementID(entryId) },
        leaf: "visibility",
      });
    }

    // 2. Order overrides
    const currentLiveOrder: UIPlacementID[] = [
      ...(projected?.entries ?? []).filter((e) => e.binding?.hosts.includes("web")).map((e) => e.id),
      ...[...adoptedInBatch].map((id) => uIPlacementID(id)),
    ];
    const liveOrderSet = new Set<string>(currentLiveOrder);

    if (tgt?.order?.length) {
      const targetOrderLive = tgt.order.filter((id) => liveOrderSet.has(id)).map((id) => uIPlacementID(id));
      if (targetOrderLive.length >= 2) {
        const targetSet = new Set<string>(targetOrderLive);
        const currentOrderForTarget = currentLiveOrder.filter((id) => targetSet.has(id));
        ops.push(...buildAnchoredOrderMoves(regionId, currentOrderForTarget, targetOrderLive));
      }
    } else if (cur?.order?.length) {
      for (const entryId of cur.order) {
        if (!activeEntries.has(entryId)) continue;
        ops.push({
          op: "clear_override",
          target: { region_id: regionId, id: uIPlacementID(entryId) },
          leaf: "order",
        });
      }
    }

    // 3. Limit overrides
    if (tgt?.limit !== undefined) {
      if (cur?.limit !== tgt.limit) {
        ops.push({ op: "set_limit", target: { region_id: regionId }, limit: tgt.limit });
      }
    } else if (cur?.limit !== undefined) {
      ops.push({ op: "clear_override", target: { region_id: regionId }, leaf: "limit" });
    }

    // 4. Variant overrides
    if (tgt?.variant !== undefined) {
      if (allowedVariants.has(tgt.variant) && cur?.variant !== tgt.variant) {
        ops.push({
          op: "set_variant",
          target: { region_id: regionId },
          variant: uIPlacementVariantID(tgt.variant),
        });
      }
    } else if (cur?.variant !== undefined && allowedVariants.has(cur.variant)) {
      ops.push({ op: "clear_override", target: { region_id: regionId }, leaf: "variant" });
    }
  }

  if (adoptConfirmations.length > 0) {
    const adoptOp: UIPlacementEdit = {
      op: "adopt_recommendation",
      revision: current.layout.revision,
      recommendation_digest: current.recommendation.digest,
      confirmed: adoptConfirmations as readonly (Omit<UIPlacementConfirmation, "target"> & {
        target: { region_id: UIPlacementRegionID; id?: UIPlacementID };
      })[],
    };
    return [adoptOp, ...ops];
  }

  return ops;
}

/** Build atomic rollback operations strictly for the active assistant's private saved prompts region. */
export function buildPrivateRollbackOps(
  current: PrivatePlacements,
  scope: UIPlacementScope,
  targetOverride: LayoutHistoryRegionState | null,
): UIPlacementEdit[] {
  const sanitizedTarget = targetOverride
    ? canonicalizeRegionState({
        ...targetOverride,
        region_id: COMPOSER_SAVED_PROMPTS_REGION,
        entries: targetOverride.entries?.filter((e) => savedPromptIDFromPlacementID(e.id) !== null),
        order: targetOverride.order?.filter((id) => savedPromptIDFromPlacementID(id) !== null),
      })
    : null;
  return buildRollbackOps(
    current,
    scope,
    sanitizedTarget ? [sanitizedTarget] : [],
    new Set([COMPOSER_SAVED_PROMPTS_REGION as string]),
  );
}

// ── Per-Scope localStorage Store with 10-Minute Anti-Churn Coalescing ──

const VALID_REASONS = new Set<LayoutSnapshotReason>([
  "pre_edit",
  "settled",
  "before_restore",
  "before_rollback",
]);

function parseStoredEntries(raw: string | null, scope: string, maxEntries: number): LayoutHistoryEntry[] {
  if (!raw) return [];
  try {
    const parsed = JSON.parse(raw) as unknown;
    const list = Array.isArray(parsed)
      ? parsed
      : parsed && typeof parsed === "object" && Array.isArray((parsed as { entries?: unknown }).entries)
        ? (parsed as { entries: unknown[] }).entries
        : [];
    const out: LayoutHistoryEntry[] = [];
    for (const item of list) {
      if (!item || typeof item !== "object") continue;
      const obj = item as Record<string, unknown>;
      if (typeof obj.id !== "string" || !obj.id) continue;
      if (typeof obj.createdAt !== "number" || !Number.isFinite(obj.createdAt)) continue;
      if (!VALID_REASONS.has(obj.reason as LayoutSnapshotReason)) continue;
      if (!obj.payload || typeof obj.payload !== "object") continue;
      const payload = canonicalizeLayoutPayload(obj.payload as LayoutHistoryPayload);
      const fingerprint = fingerprintLayoutPayload(payload);
      out.push({
        id: obj.id,
        scope,
        createdAt: obj.createdAt,
        reason: obj.reason as LayoutSnapshotReason,
        fingerprint,
        payload,
        summary: summarizeLayoutPayload(payload),
      });
      if (out.length >= maxEntries) break;
    }
    return out;
  } catch {
    return [];
  }
}

function defaultStorage(): Storage | null {
  try {
    return typeof window !== "undefined" ? window.localStorage : null;
  } catch {
    return null;
  }
}

const EMPTY_ENTRIES: readonly LayoutHistoryEntry[] = [];

export function createLayoutHistoryStore(options?: LayoutHistoryStoreOptions): LayoutHistoryStore {
  const browserDefault = options?.storage === undefined && options?.signInScope === undefined;
  const getStorage = () => (options?.storage !== undefined ? options.storage : defaultStorage());
  const now = options?.now ?? (() => Date.now());
  const cooldownMs = options?.cooldownMs ?? LAYOUT_HISTORY_COOLDOWN_MS;
  const maxEntries = Math.max(1, options?.maxEntries ?? LAYOUT_HISTORY_MAX_ENTRIES);
  const authScoped = browserDefault || options?.signInScope !== undefined;
  const readAuthScope = (): string | null => {
    if (options?.signInScope) return options.signInScope();
    if (browserDefault) return feedCacheScope();
    return "__isolated__";
  };

  const listeners = new Set<() => void>();
  const cache = new Map<string, { key: string | null; raw: string | null; entries: readonly LayoutHistoryEntry[] }>();
  const volatile = new Map<string, readonly LayoutHistoryEntry[]>();
  const sessions = new Map<string, ActiveEditSession>();
  let activeAuthScope = readAuthScope();
  let seq = 0;

  const notify = () => {
    listeners.forEach((l) => l());
  };

  function cancelAllSessions() {
    for (const session of sessions.values()) {
      if (session.timer !== undefined) clearTimeout(session.timer);
    }
    sessions.clear();
  }

  function syncAuthScope(): string | null {
    const currentAuth = readAuthScope();
    if (currentAuth !== activeAuthScope) {
      activeAuthScope = currentAuth;
      cancelAllSessions();
      volatile.clear();
      cache.clear();
    }
    return currentAuth;
  }

  function storageKey(scope: string, authScope: string | null): string | null {
    const name = `${LAYOUT_HISTORY_STORAGE_PREFIX}${scope}`;
    if (!authScoped) return name;
    if (!authScope) return null;
    if (browserDefault) return scopedKey(authScope, name);
    return `${authScope}:${name}`;
  }

  function loadScope(scope: string): readonly LayoutHistoryEntry[] {
    const authScope = syncAuthScope();
    if (authScoped && !authScope) return EMPTY_ENTRIES;
    const volatileEntries = volatile.get(scope);
    if (volatileEntries) return volatileEntries;
    const storage = getStorage();
    const key = storageKey(scope, authScope);
    if (!key) return EMPTY_ENTRIES;
    let raw: string | null = null;
    if (storage) {
      try {
        raw = storage.getItem(key);
      } catch {
        raw = null;
      }
    }
    const existing = cache.get(scope);
    if (existing && existing.key === key && existing.raw === raw) return existing.entries;
    const entries = parseStoredEntries(raw, scope, maxEntries);
    cache.set(scope, { key, raw, entries });
    return entries;
  }

  function persistScope(scope: string, next: readonly LayoutHistoryEntry[]) {
    const authScope = syncAuthScope();
    if (authScoped && !authScope) return;
    const key = storageKey(scope, authScope);
    if (!key) return;
    const capped = next.slice(0, maxEntries);
    const storage = getStorage();
    if (!storage) {
      volatile.set(scope, capped);
      cache.delete(scope);
      notify();
      return;
    }
    const serialized = capped.length === 0 ? null : JSON.stringify({ version: 1, entries: capped });
    try {
      if (serialized === null) {
        storage.removeItem(key);
      } else {
        storage.setItem(key, serialized);
      }
      volatile.delete(scope);
      cache.set(scope, { key, raw: serialized, entries: capped });
    } catch {
      // Quota exceeded or storage blocked: attempt trimming older entries down to 1; otherwise stay in-memory safely.
      let saved = false;
      for (let len = capped.length - 1; len >= 1 && !saved; len--) {
        const trimmed = capped.slice(0, len);
        const trimmedRaw = JSON.stringify({ version: 1, entries: trimmed });
        try {
          storage.setItem(key, trimmedRaw);
          volatile.delete(scope);
          cache.set(scope, { key, raw: trimmedRaw, entries: trimmed });
          saved = true;
        } catch {
          // Continue trimming or fall back to in-memory cache.
        }
      }
      if (!saved) {
        volatile.set(scope, capped);
        cache.delete(scope);
      }
    }
    notify();
  }

  function commitSnapshot(
    scope: string,
    payload: LayoutHistoryPayload,
    reason: LayoutSnapshotReason,
    timestamp: number,
  ): boolean {
    const authScope = syncAuthScope();
    if (authScoped && !authScope) return false;
    const canonical = canonicalizeLayoutPayload(payload);
    const fp = fingerprintLayoutPayload(canonical);
    const current = loadScope(scope);
    if (current[0]?.fingerprint === fp) {
      return false;
    }
    seq += 1;
    const entry: LayoutHistoryEntry = {
      id: `lh-${timestamp.toString(36)}-${seq.toString(36)}`,
      scope,
      createdAt: timestamp,
      reason,
      fingerprint: fp,
      payload: canonical,
      summary: summarizeLayoutPayload(canonical),
    };
    persistScope(scope, [entry, ...current]);
    return true;
  }

  function cancelSession(scope: string): ActiveEditSession | undefined {
    const session = sessions.get(scope);
    if (!session) return undefined;
    if (session.timer !== undefined) clearTimeout(session.timer);
    sessions.delete(scope);
    return session;
  }

  function scheduleCooldown(scope: string) {
    const session = sessions.get(scope);
    if (!session) return;
    if (session.timer !== undefined) clearTimeout(session.timer);
    session.timer = setTimeout(() => {
      syncAuthScope();
      const active = sessions.get(scope);
      if (!active || active !== session) return;
      const elapsed = now() - active.lastEditAt;
      if (elapsed >= cooldownMs) {
        sealSession(scope, undefined, "settled");
      } else {
        scheduleCooldown(scope);
      }
    }, cooldownMs);
  }

  function sealSession(
    scope: string,
    latestPayload?: LayoutHistoryPayload,
    reason: LayoutSnapshotReason = "settled",
  ): boolean {
    const authScope = syncAuthScope();
    if (authScoped && !authScope) return false;
    const session = cancelSession(scope);
    if (!session?.dirty) return false;
    const target = latestPayload ?? session.pendingPayload;
    if (!target) return false;
    return commitSnapshot(scope, target, reason, now());
  }

  function recordEdit(
    scope: string,
    preEditPayload: LayoutHistoryPayload,
    postEditPayload?: LayoutHistoryPayload,
  ): { capturedBaseline: boolean } {
    const authScope = syncAuthScope();
    if (authScoped && !authScope) return { capturedBaseline: false };
    const t = now();
    let session = sessions.get(scope);

    // If an existing session has already cooled down (>= cooldownMs since last edit), seal it first.
    if (session && session.dirty && t - session.lastEditAt >= cooldownMs) {
      const expired = cancelSession(scope)!;
      if (expired.pendingPayload) {
        commitSnapshot(scope, expired.pendingPayload, "settled", expired.lastEditAt);
      }
      session = undefined;
    }

    const postCanonical = postEditPayload ? canonicalizeLayoutPayload(postEditPayload) : null;
    const postFp = postCanonical ? fingerprintLayoutPayload(postCanonical) : null;

    if (!session) {
      const capturedBaseline = commitSnapshot(scope, preEditPayload, "pre_edit", t);
      const created: ActiveEditSession = {
        scope,
        startedAt: t,
        lastEditAt: t,
        pendingPayload: postCanonical,
        pendingFingerprint: postFp,
        dirty: true,
      };
      sessions.set(scope, created);
      scheduleCooldown(scope);
      return { capturedBaseline };
    }

    session.lastEditAt = t;
    session.dirty = true;
    if (postCanonical && postFp) {
      session.pendingPayload = postCanonical;
      session.pendingFingerprint = postFp;
    }
    scheduleCooldown(scope);
    return { capturedBaseline: false };
  }

  function updatePending(scope: string, payload: LayoutHistoryPayload) {
    const authScope = syncAuthScope();
    if (authScoped && !authScope) return;
    const session = sessions.get(scope);
    if (!session?.dirty) return;
    const canonical = canonicalizeLayoutPayload(payload);
    const fp = fingerprintLayoutPayload(canonical);
    if (session.pendingFingerprint === fp) return;
    session.pendingPayload = canonical;
    session.pendingFingerprint = fp;
  }

  function captureBeforeAction(
    scope: string,
    currentPayload: LayoutHistoryPayload,
    reason: "before_restore" | "before_rollback",
  ): boolean {
    const authScope = syncAuthScope();
    if (authScoped && !authScope) return false;
    cancelSession(scope);
    return commitSnapshot(scope, currentPayload, reason, now());
  }

  function removeEntry(scope: string, entryId: string): boolean {
    const authScope = syncAuthScope();
    if (authScoped && !authScope) return false;
    const current = loadScope(scope);
    const next = current.filter((entry) => entry.id !== entryId);
    if (next.length === current.length) return false;
    persistScope(scope, next);
    return true;
  }

  function clearScope(scope: string) {
    const authScope = syncAuthScope();
    cancelSession(scope);
    volatile.delete(scope);
    if (authScoped && !authScope) return;
    const current = loadScope(scope);
    const key = storageKey(scope, authScope);
    if (current.length === 0) {
      const storage = getStorage();
      if (storage && key) {
        try {
          storage.removeItem(key);
        } catch {
          // Ignore storage removal errors.
        }
      }
      cache.set(scope, { key, raw: null, entries: EMPTY_ENTRIES });
      return;
    }
    persistScope(scope, []);
  }

  const onStorage = (e: StorageEvent) => {
    if (
      e.key === null ||
      e.key === "persona.token" ||
      e.key === "persona.tokenId" ||
      e.key.includes(`:${LAYOUT_HISTORY_STORAGE_PREFIX}`) ||
      e.key.startsWith(LAYOUT_HISTORY_STORAGE_PREFIX)
    ) {
      syncAuthScope();
      volatile.clear();
      cache.clear();
      notify();
    }
  };

  let unsubscribeCredential: (() => void) | undefined;
  if (browserDefault && typeof window !== "undefined") {
    window.addEventListener("storage", onStorage);
    unsubscribeCredential = subscribeCredentialOwner(() => {
      activeAuthScope = readAuthScope();
      cancelAllSessions();
      volatile.clear();
      cache.clear();
      notify();
    });
  }

  function dispose() {
    cancelAllSessions();
    volatile.clear();
    cache.clear();
    if (browserDefault && typeof window !== "undefined") {
      window.removeEventListener("storage", onStorage);
    }
    unsubscribeCredential?.();
    unsubscribeCredential = undefined;
  }

  return {
    getEntries: loadScope,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    hasActiveSession: (scope: string) => {
      syncAuthScope();
      return Boolean(sessions.get(scope)?.dirty);
    },
    recordEdit,
    updatePending,
    sealSession,
    captureBeforeAction,
    removeEntry,
    clearScope,
    dispose,
  };
}

export const layoutHistoryStore = createLayoutHistoryStore();
