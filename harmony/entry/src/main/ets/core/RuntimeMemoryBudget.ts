/**
 * Pure TypeScript tiered memory budgets, adaptive list cachedCount resolver, and bounded LRU map
 * for HarmonyOS 7 (API 26) runtime performance & multi-pane memory governance.
 * Zero ArkUI dependencies so Node host tests execute directly.
 */

import type { VisualMorphKind } from './VisualMorphMatrix';

export type MemoryPressureTier = 'normal' | 'moderate' | 'low' | 'critical';

export type ListCacheRole =
  | 'transcript'
  | 'agents'
  | 'todos'
  | 'core_tasks'
  | 'background_activity'
  | 'inspector';

export const DEFAULT_RENDER_CACHE_MAX_BYTES: number = 48 * 1024 * 1024;
export const DEFAULT_RENDER_RAW_BYTES_MAX_ENTRIES: number = 96;
export const DEFAULT_RENDER_RAW_BYTES_MAX_BYTES: number = 16 * 1024 * 1024;
export const DEFAULT_MARKDOWN_DOC_MAX_ENTRIES: number = 32;
export const DEFAULT_MARKDOWN_DOC_MAX_CHARS: number = 128 * 1024;
export const MESSAGE_METADATA_CACHE_LIMIT: number = 1024;
export const COMPUTER_STATUS_CACHE_LIMIT: number = 64;
export const EXPANDED_ATTACHMENTS_CACHE_LIMIT: number = 128;
export const CODE_BLOCK_CACHE_LIMIT: number = 64;

export interface RuntimeMemoryPlan {
  readonly tier: MemoryPressureTier;
  readonly activePaneCount: number;
  readonly renderCacheTargetBytes: number;
  readonly renderRawBytesMaxEntries: number;
  readonly renderRawBytesMaxBytes: number;
  readonly markdownDocMaxEntries: number;
  readonly markdownDocMaxChars: number;
  readonly expandedAttachmentsMaxEntries: number;
  readonly clearComputerStatusCache: boolean;
  readonly pruneStaleComputerStatus: boolean;
  readonly pruneInactiveMessageMetadata: boolean;
  readonly clearImagePreviews: boolean;
  readonly clearRenderFailures: boolean;
  readonly evictNativeFiles: boolean;
  readonly evictNativeModules: boolean;
}

export function resolveActivePaneCountForMorph(morph: VisualMorphKind): number {
  if (morph === 'tri_fold') return 3;
  if (morph === 'dual_unfolded' || morph === 'hover_flex') return 2;
  return 1;
}

export function clampActivePaneCount(activePaneCount: number): number {
  return Number.isFinite(activePaneCount) ? Math.max(1, Math.min(3, Math.floor(activePaneCount))) : 1;
}

export function resolveMemoryPressureTier(level: number): MemoryPressureTier {
  if (!Number.isFinite(level)) return 'moderate';
  if (level >= 2) return 'critical';
  if (level >= 1) return 'low';
  if (level >= 0) return 'moderate';
  return 'normal';
}

export function planMemoryTrim(
  level: number,
  activePaneCount: number = 1,
  chatVisible: boolean = true
): RuntimeMemoryPlan {
  const tier = resolveMemoryPressureTier(level);
  const panes = clampActivePaneCount(activePaneCount);
  const triPane = panes >= 3;
  if (tier === 'critical') {
    return {
      tier,
      activePaneCount: panes,
      renderCacheTargetBytes: 0,
      renderRawBytesMaxEntries: 0,
      renderRawBytesMaxBytes: 0,
      markdownDocMaxEntries: 0,
      markdownDocMaxChars: 0,
      expandedAttachmentsMaxEntries: chatVisible ? 16 : 0,
      clearComputerStatusCache: true,
      pruneStaleComputerStatus: true,
      pruneInactiveMessageMetadata: true,
      clearImagePreviews: !chatVisible,
      clearRenderFailures: true,
      evictNativeFiles: true,
      evictNativeModules: true
    };
  }
  if (tier === 'low') {
    return {
      tier,
      activePaneCount: panes,
      renderCacheTargetBytes: (triPane ? 8 : 12) * 1024 * 1024,
      renderRawBytesMaxEntries: triPane ? 8 : 16,
      renderRawBytesMaxBytes: (triPane ? 2 : 4) * 1024 * 1024,
      markdownDocMaxEntries: 8,
      markdownDocMaxChars: 32 * 1024,
      expandedAttachmentsMaxEntries: 32,
      clearComputerStatusCache: true,
      pruneStaleComputerStatus: true,
      pruneInactiveMessageMetadata: true,
      clearImagePreviews: !chatVisible,
      clearRenderFailures: false,
      evictNativeFiles: true,
      evictNativeModules: false
    };
  }
  if (tier === 'moderate') {
    return {
      tier,
      activePaneCount: panes,
      renderCacheTargetBytes: (triPane ? 16 : 24) * 1024 * 1024,
      renderRawBytesMaxEntries: triPane ? 32 : 48,
      renderRawBytesMaxBytes: (triPane ? 6 : 8) * 1024 * 1024,
      markdownDocMaxEntries: 16,
      markdownDocMaxChars: 64 * 1024,
      expandedAttachmentsMaxEntries: 64,
      clearComputerStatusCache: false,
      pruneStaleComputerStatus: true,
      pruneInactiveMessageMetadata: false,
      clearImagePreviews: false,
      clearRenderFailures: false,
      evictNativeFiles: false,
      evictNativeModules: false
    };
  }
  return {
    tier: 'normal',
    activePaneCount: panes,
    renderCacheTargetBytes: (triPane ? 32 : 48) * 1024 * 1024,
    renderRawBytesMaxEntries: triPane ? 64 : 96,
    renderRawBytesMaxBytes: (triPane ? 12 : 16) * 1024 * 1024,
    markdownDocMaxEntries: DEFAULT_MARKDOWN_DOC_MAX_ENTRIES,
    markdownDocMaxChars: DEFAULT_MARKDOWN_DOC_MAX_CHARS,
    expandedAttachmentsMaxEntries: EXPANDED_ATTACHMENTS_CACHE_LIMIT,
    clearComputerStatusCache: false,
    pruneStaleComputerStatus: false,
    pruneInactiveMessageMetadata: false,
    clearImagePreviews: false,
    clearRenderFailures: false,
    evictNativeFiles: false,
    evictNativeModules: false
  };
}

export function resolveListCachedCount(
  role: ListCacheRole,
  activePaneCount: number = 1,
  pressureTier: MemoryPressureTier = 'normal'
): number {
  const panes = clampActivePaneCount(activePaneCount);
  const idx = panes - 1;
  let base = 5;
  if (role === 'transcript') {
    base = idx === 2 ? 4 : 6;
  } else if (role === 'inspector') {
    base = idx === 0 ? 4 : (idx === 1 ? 3 : 2);
  } else {
    base = idx === 0 ? 5 : (idx === 1 ? 4 : 3);
  }
  if (pressureTier === 'critical') return 1;
  if (pressureTier === 'low') return Math.max(1, Math.floor(base / 2));
  if (pressureTier === 'moderate') return Math.max(2, Math.floor((base * 3) / 4));
  return base;
}

export class BoundedLruMap<K, V> {
  private readonly store: Map<K, V> = new Map<K, V>();
  private readonly maxEntries: number;
  private readonly onEvict?: (key: K, value: V) => void;
  private evictedTotal: number = 0;

  constructor(maxEntries: number, onEvict?: (key: K, value: V) => void) {
    this.maxEntries = Number.isFinite(maxEntries) ? Math.max(0, Math.floor(maxEntries)) : 0;
    this.onEvict = onEvict;
  }

  get size(): number {
    return this.store.size;
  }

  get capacity(): number {
    return this.maxEntries;
  }

  get evictedCount(): number {
    return this.evictedTotal;
  }

  get(key: K): V | undefined {
    const hit = this.store.get(key);
    if (hit === undefined && !this.store.has(key)) return undefined;
    this.store.delete(key);
    this.store.set(key, hit as V);
    return hit;
  }

  peek(key: K): V | undefined {
    return this.store.get(key);
  }

  has(key: K): boolean {
    return this.store.has(key);
  }

  set(key: K, value: V): void {
    if (this.maxEntries === 0) {
      if (this.store.has(key)) {
        this.store.delete(key);
      }
      return;
    }
    if (this.store.has(key)) {
      this.store.delete(key);
      this.store.set(key, value);
      return;
    }
    while (this.store.size >= this.maxEntries) {
      const oldest = this.store.keys().next();
      if (oldest.done) break;
      const oldKey = oldest.value as K;
      const oldValue = this.store.get(oldKey) as V;
      this.store.delete(oldKey);
      this.evictedTotal++;
      if (this.onEvict) {
        try { this.onEvict(oldKey, oldValue); } catch (_) {}
      }
    }
    this.store.set(key, value);
  }

  delete(key: K): boolean {
    return this.store.delete(key);
  }

  clear(): number {
    const removed = this.store.size;
    if (removed === 0) return 0;
    if (this.onEvict) {
      const snapshot = Array.from(this.store.entries());
      this.store.clear();
      for (let i = 0; i < snapshot.length; i++) {
        this.evictedTotal++;
        try { this.onEvict(snapshot[i][0], snapshot[i][1]); } catch (_) {}
      }
      return removed;
    }
    this.store.clear();
    return removed;
  }

  trimToCapacity(targetMax: number): number {
    const clamped = Number.isFinite(targetMax) ? Math.max(0, Math.floor(targetMax)) : 0;
    if (clamped === 0) return this.clear();
    let evicted = 0;
    while (this.store.size > clamped) {
      const oldest = this.store.keys().next();
      if (oldest.done) break;
      const oldKey = oldest.value as K;
      const oldValue = this.store.get(oldKey) as V;
      this.store.delete(oldKey);
      this.evictedTotal++;
      evicted++;
      if (this.onEvict) {
        try { this.onEvict(oldKey, oldValue); } catch (_) {}
      }
    }
    return evicted;
  }

  pruneNotIn(keepKeys: ReadonlySet<K>): number {
    const toRemove: K[] = [];
    this.store.forEach((_value: V, key: K): void => {
      if (!keepKeys.has(key)) toRemove.push(key);
    });
    for (let i = 0; i < toRemove.length; i++) {
      const key = toRemove[i];
      const value = this.store.get(key) as V;
      this.store.delete(key);
      this.evictedTotal++;
      if (this.onEvict) {
        try { this.onEvict(key, value); } catch (_) {}
      }
    }
    return toRemove.length;
  }

  pruneWhere(predicate: (value: V, key: K) => boolean): number {
    const toRemove: K[] = [];
    this.store.forEach((value: V, key: K): void => {
      if (predicate(value, key)) toRemove.push(key);
    });
    for (let i = 0; i < toRemove.length; i++) {
      const key = toRemove[i];
      const value = this.store.get(key) as V;
      this.store.delete(key);
      this.evictedTotal++;
      if (this.onEvict) {
        try { this.onEvict(key, value); } catch (_) {}
      }
    }
    return toRemove.length;
  }

  keys(): IterableIterator<K> {
    return this.store.keys();
  }

  values(): IterableIterator<V> {
    return this.store.values();
  }
}
