// Filters and grouping belong to the lazy Inbox view. The shell needs the shared data and badge only.
import { t } from "../i18n";
import type { AgentMutes } from "./agent-groups";
import { homeKey } from "./folded-rows";
import { inboxLookupKey, interactionAsk, interactionMuted, interactionTitle, isDone, isLarkSource, type InboxFilter, type InboxItem, type InboxSections, type SectionKey } from "./inbox";
import { inFolderFilter } from "./inbox-folder-filter";
import { statusOf } from "./inbox-suggestion";
import { supervisorHeld } from "./supervisor-held";
import { byTime } from "./times";
import type { Interaction, Session } from "./types";

export const TIERS: { key: SectionKey; title: string }[] = [
  { key: "action", title: t("lib-inbox.tier_action") },
  { key: "working", title: t("lib-inbox.tier_working") },
  { key: "fyi", title: t("lib-inbox.tier_fyi") },
  { key: "noise", title: t("lib-inbox.tier_noise") },
];

const AT_ME = t("lib-inbox.kind_at_me");

/** The short tag next to the title. */
export function kindLabel(it: InboxItem): string | undefined {
  if (it.connector) return it.connector.label || undefined;
  switch (it.kind) {
    case "dm":
      return t("lib-inbox.kind_dm");
    case "mention":
      return it.lark?.at_all ? t("lib-inbox.kind_at_all") : AT_ME;
    case "bot":
      return t("lib-inbox.kind_bot");
    case "doc":
      return it.doc?.notice === "comment" || it.doc?.notice === "reply" ? t("lib-inbox.kind_comment") : AT_ME;
    case "moment":
      return it.moment?.notice?.startsWith("atIn") ? AT_ME : t("lib-inbox.moments");
    default:
      return undefined;
  }
}

function hasText(fields: (string | undefined)[], query: string): boolean {
  const q = query.trim().toLowerCase();
  return !q || fields.some((f) => f?.toLowerCase().includes(q));
}

export function matches(it: InboxItem, f: InboxFilter): boolean {
  const label = inboxSourceLabelFilter(f.source);
  if (label) {
    if (it.source_label !== label) return false;
  } else if (f.source === "feishu") {
    if (!isLarkSource(it)) return false;
  } else if (f.source && it.source !== f.source && it.account !== f.source && it.mail?.account_id !== f.source) return false;
  if (f.kind === "agent") return false; // only the waiting agents
  if (f.folder && !inFolderFilter(it, f.folder)) return false;
  if (f.kind) {
    const ok = it.kind === f.kind || (f.kind === "mention" && (it.kind === "doc" || (it.kind === "moment" && kindLabel(it) === AT_ME)));
    if (!ok) return false;
  }
  return hasText([it.title, it.sender, it.preview, it.summary, it.where], f.query);
}

export function inboxSourceLabelFilter(source: string): string {
  return source.startsWith("label:") ? source.slice("label:".length) : "";
}

const byUpdated = (a: InboxItem, b: InboxItem) => byTime(b.updated_at, a.updated_at) || a.id.localeCompare(b.id);
const byDoneAt = (a: InboxItem, b: InboxItem) => byTime(b.done_at, a.done_at) || a.id.localeCompare(b.id);

/** The open items by section (the hub's `status`, else the triage tier; newest first) and the done ones (most
 * recently done first). */
export function sections(items: InboxItem[], f: InboxFilter): InboxSections {
  const out: InboxSections = { tiers: { action: [], working: [], fyi: [], noise: [] }, done: [] };
  for (const it of items) {
    if (!matches(it, f)) continue;
    if (isDone(it)) out.done.push(it);
    else out.tiers[statusOf(it)].push(it);
  }
  for (const t of TIERS) out.tiers[t.key].sort(byUpdated);
  out.done.sort(byDoneAt);
  return out;
}

export function waitingAgents(interactions: Interaction[], sessions: Record<string, Session[]>, mutes: AgentMutes, f: InboxFilter): Interaction[] {
  if (f.source || f.folder || (f.kind && f.kind !== "agent")) return [];
  // a card a task's supervisor holds is not the user's yet (lib/supervisor-held.ts)
  const shown = interactions
    .filter((ix) => !ix.mirror_of && !supervisorHeld(ix) && !interactionMuted(ix, sessions, mutes) && hasText([ix.session_title, ix.summary, interactionTitle(ix), interactionAsk(ix)], f.query))
    .sort((a, b) => byTime(a.created_at, b.created_at) || a.id.localeCompare(b.id));
  return withChildCardsUnderParents(shown);
}

/** A child session's cards come with its parent's (#5120), where the parent's oldest card (or its first child card) is;
 *  the rest keep their order. The same list when no card is a child's. */
function withChildCardsUnderParents(cards: Interaction[]): Interaction[] {
  if (!cards.some((ix) => ix.folded_under)) return cards;
  const homes = new Set(cards.filter((ix) => ix.folded_under).map(homeKey));
  const group = (ix: Interaction) => (ix.session_id && homes.has(homeKey(ix)) ? homeKey(ix) : `card:${ix.id}`);
  const at = new Map<string, number>();
  for (const ix of cards) if (!at.has(group(ix))) at.set(group(ix), at.size);
  return [...cards].sort((a, b) => at.get(group(a))! - at.get(group(b))!);
}

/** Done as the list shows it: the list's done items, then the history's it doesn't have (the list's copy is newer). */
export function doneWithHistory(done: InboxItem[], history: InboxItem[], f: InboxFilter, items: InboxItem[]): InboxItem[] {
  if (!history.length) return done;
  const listedKeys = new Set(items.map(inboxLookupKey));
  const older = history.filter((it) => isDone(it) && matches(it, f) && !listedKeys.has(inboxLookupKey(it)));
  return older.length ? [...done, ...older].sort(byDoneAt) : done;
}
