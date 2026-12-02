// Pinned tag groups for the web left sidebar: reuses the hub's `conversation_tag_filters` preference as an ordered
// list of collapsible groups. When unset (null/undefined) or empty, no tag groups appear and the sidebar stays unchanged.
import { activityOf, backgroundWaiting } from "./format";
import type { FoldedCounts } from "./folded-counts";
import type { Session } from "./types";

export interface ConversationTagGroup<T extends Pick<Session, "tags"> = Session> {
  tag: string;
  items: T[];
}

/** Exact user-pinned tag names in saved order; null/undefined (automatic mode) or [] produces no sidebar groups. */
export function pinnedConversationTags(filters: readonly string[] | null | undefined): string[] {
  if (!Array.isArray(filters) || filters.length === 0) return [];
  const out: string[] = [];
  for (const raw of filters) {
    const tag = raw.trim();
    if (tag && !out.includes(tag)) out.push(tag);
  }
  return out;
}

/**
 * Partitions conversations into pinned tag groups (in saved tag order) and ungrouped leftovers while preserving
 * input order (custom `conversation_order` or activity time). A conversation carrying multiple pinned tags joins
 * only the first matching pinned group in pinned order so no conversation ever renders twice in the sidebar.
 */
export function groupConversationsByPinnedTags<T extends Pick<Session, "tags">>(
  conversations: readonly T[],
  pinnedFilters: readonly string[] | null | undefined,
): { groups: ConversationTagGroup<T>[]; ungrouped: T[] } {
  const tags = pinnedConversationTags(pinnedFilters);
  if (tags.length === 0) return { groups: [], ungrouped: conversations.slice() };
  const groups: ConversationTagGroup<T>[] = tags.map((tag) => ({ tag, items: [] }));
  const indexByTag = new Map(tags.map((tag, i) => [tag, i]));
  const ungrouped: T[] = [];
  for (const conv of conversations) {
    let best = tags.length;
    for (const raw of conv.tags ?? []) {
      const idx = indexByTag.get(raw.trim());
      if (idx !== undefined && idx < best) best = idx;
    }
    if (best < tags.length) groups[best].items.push(conv);
    else ungrouped.push(conv);
  }
  return { groups, ungrouped };
}

/** Distinct in-use conversation tags sorted for quick-pin suggestions in the sidebar editor. */
export function availableConversationTags(conversations: readonly Pick<Session, "tags">[]): string[] {
  const seen = new Set<string>();
  for (const conv of conversations) {
    for (const raw of conv.tags ?? []) {
      const tag = raw.trim();
      if (tag) seen.add(tag);
    }
  }
  return [...seen].sort((a, b) => a.localeCompare(b));
}

/** Adds or removes a tag from the ordered pinned tag list without duplicates. */
export function togglePinnedTag(tags: readonly string[], tag: string): string[] {
  const trimmed = tag.trim();
  if (!trimmed) return tags.slice();
  return tags.includes(trimmed) ? tags.filter((x) => x !== trimmed) : [...tags, trimmed];
}

/** Moves an entry in an ordered pinned tag list by one step (-1 earlier, +1 later). */
export function movePinnedTag(tags: readonly string[], tag: string, delta: -1 | 1): string[] {
  const index = tags.indexOf(tag);
  const target = index + delta;
  if (index < 0 || target < 0 || target >= tags.length) return tags.slice();
  const next = tags.slice();
  [next[index], next[target]] = [next[target], next[index]];
  return next;
}

/** Collision-free browser-local fold key for a pinned tag group (`fold:tag-group:<encoded-tag>`). */
export function tagGroupFoldKey(tag: string): string {
  return `tag-group:${encodeURIComponent(tag)}`;
}

/** Folded heading state tally for a pinned tag group, matching the sidebar's priority order. */
export function tagGroupFoldedCounts(
  items: readonly Session[],
  counts: ReadonlyMap<string, { needs_you: number; running?: boolean }>,
  isUnread: (s: Session) => boolean,
): FoldedCounts {
  const result: FoldedCounts = { needs_you: 0, working: 0, bg_waiting: 0, unread: 0 };
  for (const s of items) {
    const st = activityOf(s);
    const dc = counts.get(s.session_id);
    if (st === "needs_you" || (dc?.needs_you ?? 0) > 0) result.needs_you++;
    else if (backgroundWaiting(s)) result.bg_waiting++;
    else if (st === "working" || dc?.running) result.working++;
    else if (isUnread(s)) result.unread++;
  }
  return result;
}
