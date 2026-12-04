/**
 * Central zero-overhead registry for already-exported `libpersona_core_ohos.so` NAPI projections.
 *
 * Production binds native symbols once in `EntryAbility.onCreate()` via `platform/NativeCore.ets`.
 * Node host tests can bind either the real `host_replay` binary or leave hooks unbound to verify
 * 100% parity with pure-TS fallbacks.
 */

export interface CoreProjectionHooks {
  coreProjectSort?: (input: string) => string;
  coreProjectAgentViews?: (input: string) => string;
  coreProjectAnswer?: (input: string) => string;
  coreDisplayAnswer?: (label: string) => string;
  coreProjectStreamChunks?: (input: string) => string;
  coreProjectStreamRepair?: (input: string) => string;
  coreProjectPlainOpenFence?: (input: string) => string;
  coreProjectViewedImages?: (input: string) => string;
  coreProjectRecents?: (input: string) => string;
  coreProjectTaskIndex?: (input: string) => string;
  coreProjectTurns?: (input: string) => string;
}

export type CoreProjectionHookName = keyof CoreProjectionHooks;

export interface CoreStreamChunks {
  done: string[];
  tail: string;
}

export type CoreStreamRepairEnd = 'text' | 'code' | 'table' | 'math';

export interface CoreStreamRepair {
  repaired: string;
  end: CoreStreamRepairEnd;
}

export interface CoreDisplayAnswer {
  text: string;
  recommended: boolean;
}

export interface CoreAnswerOption {
  label: string;
}

export interface CoreAnswerQuestion {
  question: string;
  multi_select?: boolean;
  options?: CoreAnswerOption[];
}

export interface CoreAnswerInteraction {
  kind: string;
  questions: CoreAnswerQuestion[];
}

export interface CoreAnswerOperation {
  action: 'pick_option' | 'advance' | 'submit';
  page: number;
  picks: Record<string, string[]>;
  other: Record<string, string>;
  sending: boolean;
  option_index?: number;
}

export interface CoreAnswerInput {
  interaction: CoreAnswerInteraction;
  operation: CoreAnswerOperation;
}

export interface CoreAnswerResolution {
  answers: Record<string, string>;
}

export interface CoreAnswerTransition {
  allowed: boolean;
  page: number;
  picks: Record<string, string[]>;
  other: Record<string, string>;
  resolution: CoreAnswerResolution | null;
}

export interface CoreRecentSetup {
  machine: string;
  cwd: string;
  launcher: string;
  model: string;
  agent_type: string;
  mode: string;
  effort: string;
  at: string;
}

export interface CoreRecentMachine {
  id: string;
  online: boolean;
}

export interface CoreRecentSetupCard {
  index: number;
  online: boolean;
}

export interface CoreViewedLine {
  id: string;
  image_ids: string[];
  is_input: boolean;
  type: string;
}

export interface CoreTurnFrozen {
  seq: number;
  part: number;
}

export interface CoreTurnProjection {
  id: string;
  user_ids: string[];
  process_ids: string[];
  answer_id: string | null;
  trailing_ids: string[];
  wake_ids: string[];
  has_pending_wake: boolean;
  tail_ids: string[];
  ordered_ids: string[];
  tool_count: number;
  thought_count: number;
  interim_count: number;
  start: string | null;
  end: string | null;
}

export interface CoreTaskIndexProjection {
  started: string[];
  calls: Record<string, string>;
  descriptions: Record<string, string>;
  started_at: Record<string, string>;
  statuses: Record<string, (string | null)[]>;
}

export type CoreProjectionConsumer = (hooks: Readonly<CoreProjectionHooks>) => void;

const MAX_DISPLAY_ANSWER_CACHE: number = 128;
const displayAnswerCache: Map<string, CoreDisplayAnswer> = new Map<string, CoreDisplayAnswer>();
const consumers: Set<CoreProjectionConsumer> = new Set<CoreProjectionConsumer>();
const cacheClearers: Set<() => void> = new Set<() => void>();

let activeHooks: CoreProjectionHooks = {};

function cloneHooks(source: CoreProjectionHooks): CoreProjectionHooks {
  const next: CoreProjectionHooks = {};
  if (source.coreProjectSort) next.coreProjectSort = source.coreProjectSort;
  if (source.coreProjectAgentViews) next.coreProjectAgentViews = source.coreProjectAgentViews;
  if (source.coreProjectAnswer) next.coreProjectAnswer = source.coreProjectAnswer;
  if (source.coreDisplayAnswer) next.coreDisplayAnswer = source.coreDisplayAnswer;
  if (source.coreProjectStreamChunks) next.coreProjectStreamChunks = source.coreProjectStreamChunks;
  if (source.coreProjectStreamRepair) next.coreProjectStreamRepair = source.coreProjectStreamRepair;
  if (source.coreProjectPlainOpenFence) next.coreProjectPlainOpenFence = source.coreProjectPlainOpenFence;
  if (source.coreProjectViewedImages) next.coreProjectViewedImages = source.coreProjectViewedImages;
  if (source.coreProjectRecents) next.coreProjectRecents = source.coreProjectRecents;
  if (source.coreProjectTaskIndex) next.coreProjectTaskIndex = source.coreProjectTaskIndex;
  if (source.coreProjectTurns) next.coreProjectTurns = source.coreProjectTurns;
  return next;
}

function notifyConsumers(): void {
  const snapshot = getCoreProjections();
  consumers.forEach((consumer: CoreProjectionConsumer): void => {
    try {
      consumer(snapshot);
    } catch (_) {}
  });
}

/**
 * Registers native projection hooks into the central bridge and propagates them
 * to all attached module consumers.
 */
export function registerCoreProjections(hooks: CoreProjectionHooks): void {
  const merged = cloneHooks(activeHooks);
  if (hooks.coreProjectSort) merged.coreProjectSort = hooks.coreProjectSort;
  if (hooks.coreProjectAgentViews) merged.coreProjectAgentViews = hooks.coreProjectAgentViews;
  if (hooks.coreProjectAnswer) merged.coreProjectAnswer = hooks.coreProjectAnswer;
  if (hooks.coreDisplayAnswer) merged.coreDisplayAnswer = hooks.coreDisplayAnswer;
  if (hooks.coreProjectStreamChunks) merged.coreProjectStreamChunks = hooks.coreProjectStreamChunks;
  if (hooks.coreProjectStreamRepair) merged.coreProjectStreamRepair = hooks.coreProjectStreamRepair;
  if (hooks.coreProjectPlainOpenFence) merged.coreProjectPlainOpenFence = hooks.coreProjectPlainOpenFence;
  if (hooks.coreProjectViewedImages) merged.coreProjectViewedImages = hooks.coreProjectViewedImages;
  if (hooks.coreProjectRecents) merged.coreProjectRecents = hooks.coreProjectRecents;
  if (hooks.coreProjectTaskIndex) merged.coreProjectTaskIndex = hooks.coreProjectTaskIndex;
  if (hooks.coreProjectTurns) merged.coreProjectTurns = hooks.coreProjectTurns;
  activeHooks = merged;
  displayAnswerCache.clear();
  notifyConsumers();
}

/** Resets all registered native hooks so callers revert cleanly to pure-TS fallbacks. */
export function resetCoreProjections(): void {
  activeHooks = {};
  clearCoreProjectionCaches();
  notifyConsumers();
}

export function getCoreProjections(): Readonly<CoreProjectionHooks> {
  return activeHooks;
}

export function hasCoreProjection(name: CoreProjectionHookName): boolean {
  return activeHooks[name] !== undefined;
}

/** Subscribes a module binder to hook registration/reset changes; returns an unsubscribe callback. */
export function attachCoreProjectionTarget(consumer: CoreProjectionConsumer): () => void {
  consumers.add(consumer);
  try {
    consumer(activeHooks);
  } catch (_) {}
  return (): void => {
    consumers.delete(consumer);
  };
}

/** Registers a disposable cache clearer invoked on memory pressure (`clearCoreProjectionCaches`). */
export function registerCoreProjectionCacheClearer(clearer: () => void): () => void {
  cacheClearers.add(clearer);
  return (): void => {
    cacheClearers.delete(clearer);
  };
}

/** Clears disposable projection memoization caches across all registered modules. */
export function clearCoreProjectionCaches(): void {
  displayAnswerCache.clear();
  cacheClearers.forEach((clearer: () => void): void => {
    try {
      clearer();
    } catch (_) {}
  });
}

/**
 * Unwraps the `core_project_recents` payload from either:
 * - `libpersona_core_ohos.so` NAPI (`Result<Projection, String>` serialized as `{"Ok": ...}` / `{"Err": ...}`), or
 * - `host_replay` / unwrapped JSON (`{"after": ...}`, `{"shown": ...}`, `{"cards": ...}`, `{"model": ...}`).
 */
export function unwrapCoreRecentsPayload(raw: string): Record<string, Object> | undefined {
  if (!raw) return undefined;
  let parsed: Object;
  try {
    parsed = JSON.parse(raw) as Object;
  } catch (_) {
    return undefined;
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return undefined;
  const record = parsed as Record<string, Object>;
  if (Object.prototype.hasOwnProperty.call(record, 'Err')) return undefined;
  if (Object.prototype.hasOwnProperty.call(record, 'Ok')) {
    const inner = record['Ok'];
    if (!inner || typeof inner !== 'object' || Array.isArray(inner)) return undefined;
    return inner as Record<string, Object>;
  }
  return record;
}

export function invokeCoreStreamChunks(text: string): CoreStreamChunks | undefined {
  const fn = activeHooks.coreProjectStreamChunks;
  if (!fn) return undefined;
  try {
    const parsed = JSON.parse(fn(JSON.stringify({ text }))) as Record<string, Object>;
    if (!parsed || !Array.isArray(parsed['done']) || typeof parsed['tail'] !== 'string') return undefined;
    return {
      done: (parsed['done'] as Object[]).map((chunk: Object): string => String(chunk)),
      tail: parsed['tail'] as string
    };
  } catch (_) {
    return undefined;
  }
}

export function invokeCoreStreamRepair(text: string): CoreStreamRepair | undefined {
  const fn = activeHooks.coreProjectStreamRepair;
  if (!fn) return undefined;
  try {
    const parsed = JSON.parse(fn(JSON.stringify({ text }))) as Record<string, Object>;
    const repaired = parsed?.['repaired'];
    const end = parsed?.['end'];
    if (typeof repaired !== 'string' || (end !== 'text' && end !== 'code' && end !== 'table' && end !== 'math')) {
      return undefined;
    }
    return { repaired, end: end as CoreStreamRepairEnd };
  } catch (_) {
    return undefined;
  }
}

export function invokeCorePlainOpenFence(text: string, drawn: readonly string[]): string | undefined {
  const fn = activeHooks.coreProjectPlainOpenFence;
  if (!fn) return undefined;
  try {
    const parsed = JSON.parse(fn(JSON.stringify({ text, drawn: Array.from(drawn) }))) as Record<string, Object>;
    return typeof parsed?.['text'] === 'string' ? (parsed['text'] as string) : undefined;
  } catch (_) {
    return undefined;
  }
}

export function invokeCoreDisplayAnswer(label: string): CoreDisplayAnswer | undefined {
  const fn = activeHooks.coreDisplayAnswer;
  if (!fn) return undefined;
  const cached = displayAnswerCache.get(label);
  if (cached !== undefined) {
    return { text: cached.text, recommended: cached.recommended };
  }
  try {
    const parsed = JSON.parse(fn(label)) as Record<string, Object>;
    if (typeof parsed?.['text'] !== 'string' || typeof parsed?.['recommended'] !== 'boolean') return undefined;
    const entry: CoreDisplayAnswer = {
      text: parsed['text'] as string,
      recommended: parsed['recommended'] as boolean
    };
    if (displayAnswerCache.size >= MAX_DISPLAY_ANSWER_CACHE) {
      const oldest = displayAnswerCache.keys().next().value;
      if (oldest !== undefined) displayAnswerCache.delete(oldest);
    }
    displayAnswerCache.set(label, entry);
    return { text: entry.text, recommended: entry.recommended };
  } catch (_) {
    return undefined;
  }
}

export function invokeCoreAnswer(input: CoreAnswerInput): CoreAnswerTransition | undefined {
  const fn = activeHooks.coreProjectAnswer;
  if (!fn) return undefined;
  try {
    const parsed = JSON.parse(fn(JSON.stringify(input))) as Record<string, Object>;
    if (!parsed || typeof parsed['allowed'] !== 'boolean' || typeof parsed['page'] !== 'number') return undefined;
    return parsed as Object as CoreAnswerTransition;
  } catch (_) {
    return undefined;
  }
}

export function invokeCoreRecents(domain: string, operation: string, input: Object): Record<string, Object> | undefined {
  const fn = activeHooks.coreProjectRecents;
  if (!fn) return undefined;
  try {
    return unwrapCoreRecentsPayload(fn(JSON.stringify({ domain, operation, input })));
  } catch (_) {
    return undefined;
  }
}

export function invokeCoreViewedImages(items: readonly Object[], lineId?: string): CoreViewedLine | null | undefined {
  const fn = activeHooks.coreProjectViewedImages;
  if (!fn) return undefined;
  try {
    const payload: Record<string, Object> = { items: Array.from(items) };
    if (lineId !== undefined) payload['line_id'] = lineId;
    const raw = fn(JSON.stringify(payload));
    if (!raw || raw === 'null') return null;
    const parsed = JSON.parse(raw) as Object | null;
    if (parsed === null) return null;
    if (typeof parsed !== 'object' || Array.isArray(parsed)) return undefined;
    const record = parsed as Record<string, Object>;
    if (typeof record['id'] !== 'string' || !Array.isArray(record['image_ids']) || record['type'] !== 'viewed') {
      return undefined;
    }
    return {
      id: record['id'] as string,
      image_ids: (record['image_ids'] as Object[]).map((v: Object): string => String(v)),
      is_input: record['is_input'] === true,
      type: 'viewed'
    };
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    if (message.includes('no viewed line')) return null;
    return undefined;
  }
}

export function invokeCoreTurns(items: readonly Object[], frozen?: CoreTurnFrozen): CoreTurnProjection[] | undefined {
  const fn = activeHooks.coreProjectTurns;
  if (!fn) return undefined;
  try {
    const payload: Record<string, Object> = { items: Array.from(items) };
    if (frozen !== undefined) payload['frozen'] = { seq: frozen.seq, part: frozen.part };
    const parsed = JSON.parse(fn(JSON.stringify(payload))) as Object;
    if (!Array.isArray(parsed)) return undefined;
    return parsed as CoreTurnProjection[];
  } catch (_) {
    return undefined;
  }
}

export function invokeCoreTaskIndex(items: readonly Object[]): CoreTaskIndexProjection | undefined {
  const fn = activeHooks.coreProjectTaskIndex;
  if (!fn) return undefined;
  try {
    const parsed = JSON.parse(fn(JSON.stringify({ items: Array.from(items) }))) as Record<string, Object>;
    if (!parsed || !Array.isArray(parsed['started'])) return undefined;
    return parsed as Object as CoreTaskIndexProjection;
  } catch (_) {
    return undefined;
  }
}
