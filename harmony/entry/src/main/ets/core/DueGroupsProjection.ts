import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectDueGroupsOrFallback } from './CoreProjections.ts';
import type { DueBucketGroupInput, DueBucketItemMeta, DueBucketProjectionOutcome } from './TodoDueBuckets.ts';

const joined = new BackgroundProjection();
const fallback = new BackgroundProjection();
const waits = new BackgroundProjection(8);

export function bindDueGroupsCore(worker: ProjectionWorker | undefined): void {
  joined.bind(worker);
  fallback.bind(worker);
  waits.bind(worker);
}

export function clearDueGroupsCore(): void {
  joined.clear();
  fallback.clear();
  waits.clear();
}

// The native join recognizes exactly these three keys. A partial or newer catalog is a local read.
const keys: string[] = ['overdue', 'due_today', 'later'];

function safe(value: number): boolean {
  return Number.isSafeInteger(value) && !Object.is(value, -0);
}

// The workspace uses NaN for missing dates. Do not let JSON silently conflate null (zero in a
// subtraction) with NaN. Dates are irrelevant for a hub join and are never sent for that operation.
function metadata(items: readonly DueBucketItemMeta[], dates: boolean): Record<string, Object>[] | undefined {
  if (items.length > 256) return undefined;
  const rows: Record<string, Object>[] = [];
  let remaining = 16384;
  for (const item of items) {
    if (typeof item.id !== 'string' || typeof item.hasDue !== 'boolean' || typeof item.done !== 'boolean' ||
      typeof item.failedStart !== 'boolean' || (item.someday !== undefined && typeof item.someday !== 'boolean')) return undefined;
    remaining -= item.id.length;
    if (remaining < 0) return undefined;
    const row: Record<string, Object> = { 'id': item.id, 'hasDue': item.hasDue, 'done': item.done,
      'failedStart': item.failedStart, 'someday': item.someday === true };
    if (dates) {
      if (item.allDay !== undefined && typeof item.allDay !== 'boolean') return undefined;
      row['allDay'] = item.allDay === true;
      if (item.dueDayMs !== undefined && !Number.isNaN(item.dueDayMs)) {
        if (!safe(item.dueDayMs)) return undefined;
        row['dueDayMs'] = item.dueDayMs;
      }
      if (!Number.isNaN(item.dueAtMs)) {
        if (!safe(item.dueAtMs)) return undefined;
        row['dueAtMs'] = item.dueAtMs;
      }
      if (!Number.isNaN(item.dueEndMs)) {
        if (!safe(item.dueEndMs)) return undefined;
        row['dueEndMs'] = item.dueEndMs;
      }
    }
    rows.push(row);
  }
  return rows;
}

function read(cache: BackgroundProjection, input: string, pureTS: () => DueBucketProjectionOutcome): DueBucketProjectionOutcome {
  if (input.length > 65536) return pureTS();
  // Exact encoded equality at admission includes order, title keys, all IDs, both counts and the source
  // flag. Decode afresh so a caller cannot mutate the next reader's buckets.
  return projectDueGroupsOrFallback(input, (raw: string): DueBucketProjectionOutcome | undefined => {
    const reply = JSON.parse(raw) as DueBucketProjectionOutcome;
    if (reply.usedServerBuckets !== (cache === joined) || reply.undatedCount !== reply.undatedIds.length) return undefined;
    let index = 0;
    for (const bucket of reply.buckets) {
      if (!keys.includes(bucket.key) || bucket.titleKey !== 'todo_due_group_' + bucket.key || !bucket.ids.length ||
        !safe(bucket.displayCount) || bucket.displayCount < bucket.ids.length) return undefined;
      for (const id of bucket.ids) if (!id || id !== reply.bucketedIds[index++]) return undefined;
    }
    return index === reply.bucketedIds.length ? reply : undefined;
  }, (): DueBucketProjectionOutcome => {
    const local = pureTS();
    if (cache.canSubmit) cache.read(input, JSON.stringify(local));
    return local;
  }, cache);
}

export function projectedDueJoin(groups: readonly DueBucketGroupInput[], known: readonly string[],
  items: readonly DueBucketItemMeta[], narrowed: boolean, pureTS: () => DueBucketProjectionOutcome): DueBucketProjectionOutcome {
  if (!joined.enabled || groups.length > 32 || known.length !== keys.length || typeof narrowed !== 'boolean' ||
    !keys.every((key: string): boolean => known.includes(key))) return pureTS();
  const rows = metadata(items, false);
  if (!rows) return pureTS();
  const sections: Record<string, Object>[] = [];
  let remaining = 16384, count = 512;
  for (const group of groups) {
    count -= group.todoIds.length;
    if (count < 0 || typeof group.key !== 'string' || group.key.length > 128 || !safe(group.totalCount) ||
      !safe(group.visibleCount)) return pureTS();
    const ids: string[] = [];
    for (const id of group.todoIds) {
      if (typeof id !== 'string') return pureTS();
      remaining -= id.length;
      if (remaining < 0) return pureTS();
      ids.push(id);
    }
    sections.push({ 'key': group.key, 'total_count': group.totalCount, 'visible_count': group.visibleCount, 'todo_ids': ids });
  }
  const request: Record<string, Object> = { 'operation': 'join', 'groups': sections, 'items': rows, 'narrowed': narrowed };
  return read(joined, JSON.stringify(request), pureTS);
}

export function projectedDueFallback(items: readonly DueBucketItemMeta[], now: number, tomorrow: number,
  pureTS: () => DueBucketProjectionOutcome): DueBucketProjectionOutcome {
  if (!fallback.enabled || !safe(now) || !safe(tomorrow) || tomorrow <= now) return pureTS();
  const rows = metadata(items, true);
  if (!rows) return pureTS();
  const request: Record<string, Object> = { 'operation': 'fallback', 'items': rows, 'now_ms': now, 'tomorrow_ms': tomorrow };
  return read(fallback, JSON.stringify(request), pureTS);
}

export function projectedDueWait(boundary: number | undefined, now: number, tried: number,
  pureTS: () => number | undefined): number | undefined {
  if (!waits.enabled || (boundary !== undefined && !safe(boundary)) || !safe(now) || !safe(tried) ||
    tried < -2147483648 || tried > 2147483647) return pureTS();
  const request: Record<string, Object> = { 'operation': 'wait', 'now_ms': now, 'tried': tried };
  if (boundary !== undefined) request['boundary_ms'] = boundary;
  const input = JSON.stringify(request);
  // null is the native stop result. undefined in the decoder means a rejected reply, not a stop.
  const delay = projectDueGroupsOrFallback<number | null>(input, (raw: string): number | null | undefined => {
    if (raw === 'null') return null;
    const ms = JSON.parse(raw) as number;
    return safe(ms) && ms > 0 ? ms : undefined;
  }, (): number | null => {
    const local = pureTS() ?? null;
    if (waits.canSubmit) waits.read(input, JSON.stringify(local));
    return local;
  }, waits);
  return delay ?? undefined;
}
