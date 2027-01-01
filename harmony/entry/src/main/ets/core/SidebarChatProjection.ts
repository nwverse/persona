import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';

const sidebar = new BackgroundProjection();

export function bindSidebarChatsCore(worker: ProjectionWorker | undefined): void {
  sidebar.bind(worker);
}

export function clearSidebarChatsCore(): void {
  sidebar.clear();
}

/** Only the order of already eligible Recent rows is shared. An empty state is not an absent state in
 * Rust, and a blank origin can still name a scheduled run locally. Neither goes across this boundary:
 * the caller resolves history before sorting and applies its own running/attention budget afterwards. */
export function coreSidebarOrder<T>(rows: readonly T[], order: readonly string[], idOf: (row: T) => string,
  activityOf: (row: T) => number | undefined): T[] | undefined {
  if (!sidebar.enabled || rows.length < 2 || rows.length > 128 || order.length > 128) return undefined;
  const position = new Map<string, number>();
  const times: number[] = [];
  const conversations: Record<string, Object>[] = [];
  for (let i = 0; i < rows.length; i++) {
    const id = idOf(rows[i]);
    if (!id || id.length > 128 || id.trim() !== id || position.has(id)) return undefined;
    const time = activityOf(rows[i]);
    if (time === undefined || (time !== Number.NEGATIVE_INFINITY &&
      (!Number.isFinite(time) || time < 0 || time > 253402300799999))) return undefined;
    position.set(id, i);
    times.push(time);
    const row: Record<string, Object> = { 'machine_id': 'local', 'session_id': id, 'state': 'idle' };
    if (Number.isFinite(time)) row['updated_at'] = new Date(Math.floor(time)).toISOString();
    conversations.push(row);
  }
  const rank = new Map<string, number>();
  const manual: string[] = [];
  for (const id of order) {
    if (id.length > 128) return undefined;
    if (position.has(id) && !rank.has(id)) {
      rank.set(id, manual.length);
      manual.push(id);
    }
  }
  const assistant: Record<string, Object> = { 'machine_id': 'local', 'conversation_order': manual };
  const input: Record<string, Object> = { 'assistant': assistant, 'conversations': conversations, 'recent_limit': 0 };
  const raw = sidebar.read(JSON.stringify(input));
  if (!raw) return undefined;
  try {
    const result = JSON.parse(raw) as Record<string, Object>;
    for (const key of ['directions', 'pinned', 'groups', 'waiting']) {
      const section = result[key];
      if (!Array.isArray(section) || section.length !== 0) return undefined;
    }
    const ids = result['recent'] as string[];
    if (!Array.isArray(ids) || ids.length !== rows.length) return undefined;
    const ordered: T[] = [];
    let lastRank = -1;
    let lastTime = 0;
    let lastId = '';
    for (const id of ids) {
      const index = position.get(id);
      if (index === undefined) return undefined;
      position.delete(id);
      // Rust breaks ties at milliseconds and compares UTF-8. Reject a permutation that violates
      // HarmonyOS's sub-millisecond activity or UTF-16 tie order, even when every ID is present.
      const currentRank = rank.get(id) ?? manual.length;
      const time = times[index];
      if (currentRank < lastRank || (currentRank === lastRank &&
        (time > lastTime || (time === lastTime && id <= lastId)))) return undefined;
      ordered.push(rows[index]);
      lastRank = currentRank;
      lastTime = time;
      lastId = id;
    }
    return ordered;
  } catch (_) {
    return undefined;
  }
}
