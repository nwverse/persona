// The Messages page's one list (docs/extensions/lark-migration.md "Personal Agents in Messages"): the Feishu chats,
// the personal Agents (lib/agents.ts), and optionally the active coding Agents (lib/store.ts) side by side, the latest
// message/activity first, as Feishu's own app lists its bots and chats together. Pure logic; Messages.tsx draws it.
//
// The Feishu list is paged by the gateway and keeps the gateway's own order; Agents are put in between it by their
// activity time without moving any Feishu row. While Feishu has a next page, an Agent older than the oldest Feishu chat
// loaded waits: a later page may hold chats newer than it, and an Agent shown at the bottom now would jump up past them.
// With no next page (or while searching what is loaded) every Agent that matches is shown.
import { matchesQuery, type AgentSession } from "../../lib/agents";
import { resolveCodingAgentAvatar, resolveHostingEngine } from "../../lib/coding-agent-avatar";
import { sessionPreview, sessionTitle } from "../../lib/format";
import { agentKey as codingPinKey } from "../../lib/pins";
import type { Session } from "../../lib/types";
import { filterConversations, type LarkConversation } from "./lark-chats";

/** Which conversations the page lists: all, only Feishu's, only the personal Agents, or only coding Agents. */
export type FeedFilter = "all" | "lark" | "agents" | "coding";
export const FEED_FILTERS: readonly FeedFilter[] = ["all", "lark", "agents", "coding"];

export type FeedItem =
  | { kind: "lark"; key: string; at: number; chat: LarkConversation }
  | { kind: "agent"; key: string; at: number; session: AgentSession }
  | { kind: "coding"; key: string; at: number; session: Session };

/** A row's key in the list and in `data-chat`: a Feishu chat's id as it is, Agents under their own prefixes. */
export const agentKey = (id: string) => `agent:${id}`;
export const codingKey = (mid: string, sid: string) => `coding:${mid}/${sid}`;
export const codingSessionKey = (s: Pick<Session, "machine_id" | "session_id">) => codingPinKey(s);

/** The opened conversation in `/messages/<feed id>`, `/messages/agent/<session id>`, or `/messages/coding/<mid>/<sid>`:
 * distinct segment counts and prefixes ensure Feishu chat ids, personal Agents, and coding Agents never collide. */
export type MessagesTarget =
  | { kind: "lark"; id: string }
  | { kind: "agent"; id: string }
  | { kind: "coding"; mid: string; sid: string };

export function messagesTarget(path: readonly string[]): MessagesTarget | undefined {
  if (path[0] === "coding" && path[1] && path[2] && path.length === 3) {
    return { kind: "coding", mid: path[1], sid: path[2] };
  }
  if (path[0] === "agent" && path[1] && path.length === 2) return { kind: "agent", id: path[1] };
  if (path[0] && path.length === 1) return { kind: "lark", id: path[0] };
  return undefined;
}

export const targetKey = (t: MessagesTarget | undefined) => (
  !t ? undefined
    : t.kind === "agent" ? agentKey(t.id)
      : t.kind === "coding" ? codingKey(t.mid, t.sid)
        : t.id
);

/** A Feishu chat's time (ms); 0 when it has none that parses. */
export function larkTime(c: Pick<LarkConversation, "updated_at">): number {
  const ms = Date.parse(c.updated_at);
  return Number.isFinite(ms) && ms > 0 ? ms : 0;
}

/** A coding Agent's latest activity time (ms); 0 when it has none that parses. */
export function codingTime(s: Pick<Session, "updated_at" | "started_at">): number {
  const raw = s.updated_at || s.started_at || "";
  if (!raw) return 0;
  const ms = Date.parse(raw);
  return Number.isFinite(ms) && ms > 0 ? ms : 0;
}

const agentTime = (s: Pick<AgentSession, "rankTimeMs">) => (s.rankTimeMs > 0 ? s.rankTimeMs : 0);
const larkItem = (chat: LarkConversation): FeedItem => ({ kind: "lark", key: chat.id, at: larkTime(chat), chat });
const agentItem = (session: AgentSession): FeedItem => ({ kind: "agent", key: agentKey(session.id), at: agentTime(session), session });
const codingItem = (session: Session): FeedItem => ({
  kind: "coding",
  key: codingKey(session.machine_id, session.session_id),
  at: codingTime(session),
  session,
});

/** Non-archived, top-level coding Agent sessions eligible for the Messages mixed feed. */
export function eligibleCodingSessions(sessions: readonly Session[]): Session[] {
  return sessions.filter((s) =>
    !s.assistant
    && !s.archived
    && !s.deleted
    && !s.is_subagent
    && !s.folded_under
    && !s.hidden_by_directory,
  );
}

/** Whether a coding Agent matches a search query by title, path, preview, model, agent, engine, or machine name. */
export function matchesCodingQuery(
  s: Session,
  query: string,
  meta?: { machine?: string; engine?: string },
): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  const avatar = resolveCodingAgentAvatar(s);
  const engine = meta?.engine ?? resolveHostingEngine(s)?.name ?? "";
  const hay = [
    sessionTitle(s),
    s.title,
    s.cwd,
    sessionPreview(s),
    s.last_text,
    s.activity,
    s.agent,
    s.agent_label,
    s.model,
    avatar.label,
    engine,
    meta?.machine,
    s.machine_id,
  ];
  return hay.some((v) => typeof v === "string" && v.toLowerCase().includes(q));
}

/** Non-Lark items newest first (ties by key, so the order holds across refreshes). */
function newestMixed(agents: readonly AgentSession[], coding: readonly Session[]): FeedItem[] {
  const all: FeedItem[] = [
    ...agents.map(agentItem),
    ...coding.map(codingItem),
  ];
  return all.sort((a, b) => b.at - a.at || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
}

/** `lark` in its own order with `agents` and `coding` put in: each goes before the first Feishu chat older than it. */
export function interleave(
  lark: readonly LarkConversation[],
  agents: readonly AgentSession[],
  coding: readonly Session[] = [],
): FeedItem[] {
  const rest = newestMixed(agents, coding);
  const out: FeedItem[] = [];
  let i = 0;
  for (const c of lark) {
    const at = larkTime(c);
    while (i < rest.length && rest[i]!.at > at) out.push(rest[i++]!);
    out.push(larkItem(c));
  }
  while (i < rest.length) out.push(rest[i++]!);
  return out;
}

/** The oldest time among the loaded Feishu chats: Agents older than it wait for the next page. */
export function pageBoundary(lark: readonly LarkConversation[]): number {
  let min = Number.POSITIVE_INFINITY;
  for (const c of lark) min = Math.min(min, larkTime(c));
  return min;
}

export interface FeedInput {
  /** Feishu's pinned chats and the rest of its loaded rows (arrangeConversations). */
  larkPinned: readonly LarkConversation[];
  larkRows: readonly LarkConversation[];
  /** Whether Feishu has another page after the loaded ones. */
  larkMore: boolean;
  agents: readonly AgentSession[];
  /** The ids of the pinned Agents (AgentPrefs.pins), in the user's order. */
  agentPins: readonly string[];
  /** Whether personal Agents are listed at all (the AI assistants mix switch). */
  mix: boolean;
  /** Active coding Agent sessions from the hub store. */
  coding?: readonly Session[];
  /** Pinned coding Agent keys (`machine_id/session_id`, from `store.pins.sessions`). */
  codingPins?: readonly string[];
  /** Whether coding Agents are listed in Messages (off by default). */
  codingMix?: boolean;
  /** Optional machine/engine display metadata for coding Agent search matching. */
  codingMeta?: (s: Session) => { machine?: string; engine?: string };
  filter: FeedFilter;
  query: string;
}

export interface Feed {
  pinned: FeedItem[];
  rows: FeedItem[];
  /** Whether more Feishu pages are to be read for this view (none while only Agents are listed or a search is on). */
  pagesLarkMore: boolean;
}

/** The page's shelf of pinned conversations and its list, mixed by the latest message/activity. */
export function arrangeFeed(x: FeedInput): Feed {
  const codingMix = Boolean(x.codingMix);
  const showLark = (x.filter !== "agents" || !x.mix) && (x.filter !== "coding" || !codingMix);
  const showAgents = x.mix && x.filter !== "lark" && x.filter !== "coding";
  const showCoding = codingMix && x.filter !== "lark" && x.filter !== "agents";

  const pins = new Set(x.agentPins);
  const agents = showAgents ? x.agents : [];
  const pinnedAgents = x.agentPins.flatMap((id) => agents.find((s) => s.id === id) ?? []);
  const restAgents = agents.filter((s) => !pins.has(s.id));

  const codingPinList = x.codingPins ?? [];
  const codingPinSet = new Set(codingPinList);
  const coding = showCoding ? eligibleCodingSessions(x.coding ?? []) : [];
  const codingByKey = new Map(coding.map((s) => [codingSessionKey(s), s]));
  const pinnedCoding = codingPinList.flatMap((k) => codingByKey.get(k) ?? []);
  const restCoding = coding.filter((s) => !codingPinSet.has(codingSessionKey(s)));

  const larkPinned = showLark ? x.larkPinned : [];
  const larkRows = showLark ? x.larkRows : [];
  const q = x.query.trim();
  if (q) {
    // the search covers what is loaded of all enabled feeds, pinned ones too, every match shown
    const lark = filterConversations([...larkPinned, ...larkRows], q);
    const matchedAgents = agents.filter((s) => matchesQuery(s, q));
    const matchedCoding = coding.filter((s) => matchesCodingQuery(s, q, x.codingMeta?.(s)));
    return { pinned: [], rows: interleave(lark, matchedAgents, matchedCoding), pagesLarkMore: false };
  }
  const pinned = interleave(larkPinned, pinnedAgents, pinnedCoding);
  if (!showLark) return { pinned, rows: interleave([], restAgents, restCoding), pagesLarkMore: false };
  // the next page may hold newer chats than an older Agent: it waits (and an Agent with no time with it)
  const bound = x.larkMore ? pageBoundary(larkRows) : Number.NEGATIVE_INFINITY;
  const waiting = x.larkMore && !larkRows.length;
  const shownAgents = waiting ? [] : restAgents.filter((s) => agentTime(s) >= bound && (!x.larkMore || agentTime(s) > 0));
  const shownCoding = waiting ? [] : restCoding.filter((s) => codingTime(s) >= bound && (!x.larkMore || codingTime(s) > 0));
  return { pinned, rows: interleave(larkRows, shownAgents, shownCoding), pagesLarkMore: x.larkMore };
}

/** The second line of an Agent's row: its latest message, "Me: …" for the user's own. */
export function agentPreview(s: Pick<AgentSession, "previewText" | "previewIsMine">, mine: (text: string) => string): string {
  const text = s.previewText?.replace(/\s+/g, " ").trim() ?? "";
  if (!text) return "";
  return s.previewIsMine ? mine(text) : text;
}
