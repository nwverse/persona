// A bot among the personal Agents (a row with `bot`, lib/agents.ts): the page its row opens, and the line that says what
// matters now. Both are the hub's own answer put into words; nothing here works out a state or a count.
import { t } from "../i18n";
import { personalAgentDraftKey, type AgentSession, type AgentSourceStatus } from "./agents";
import { sessionRowKey } from "./child-sessions";
import { conversationKeyDeleted } from "./conversation-deleted";
import { sendLinkText, storedPageDraft, storePageDraft } from "./drafts";
import type { Route } from "./router";
import { phaseName, stateName } from "./state-labels";
import type { Session } from "./types";

/** Where a personal Agent's row leads. A bot whose chat the hub names: that chat on its computer, the ordinary Agent chat
 *  with its questions, approvals, Stop and pictures. Everything else, a bot whose chat no list has included: its own
 *  conversation page. */
export function agentRoute({ id, bot }: Pick<AgentSession, "id" | "bot">): Route {
  return bot?.machineId && bot.sessionId ? { name: "session", mid: bot.machineId, sid: bot.sessionId } : { name: "agents", id };
}

/** Whether the open page is this row's (`activeKey`, lib/persona-nav.ts sidebarActiveKey): its conversation page, or the
 *  chat its row opens. */
export function agentRowOpen(s: Pick<AgentSession, "id" | "bot">, activeKey: string): boolean {
  const to = agentRoute(s);
  return activeKey === `a:${s.id}` || (to.name === "session" && activeKey === sessionRowKey(to.mid, to.sid));
}

/** Words typed and left on a bot's conversation page go along to the chat that opens in its place, under what waits in
 *  that chat's own box; that page is not coming back to show them. A chat deleted here keeps no words: they wait for the
 *  bot's next one. */
export function takeDraftAlong(id: string, to: Route) {
  if (to.name !== "session") return;
  const chat = `${to.mid}/${to.sid}`;
  const words = storedPageDraft(personalAgentDraftKey(id));
  if (!words.trim() || conversationKeyDeleted(chat)) return;
  sendLinkText(chat, words);
  storePageDraft(personalAgentDraftKey(id), "");
}

export type BotState = "needs_you" | "working" | "paused" | "unavailable" | "idle";

/** A bot's state in the words of the agents' states; one whose computer is out of reach is offline like it. */
export function botStateName(state: BotState): string {
  return state === "unavailable" ? t("sidebar.offline") : state === "idle" ? phaseName(state) : stateName(state);
}

/** The line under a bot's name: the question it asks, else that it needs you, works, is paused or cannot be reached; at
 *  rest its newest words, and before it has said anything what it is for. A state this page does not know reads as at
 *  rest. */
export function botLine(s: Pick<AgentSession, "bot" | "previewText">): { state: BotState; text: string } {
  const bot = s.bot;
  switch (bot?.status) {
    case "needs_you":
      return { state: bot.status, text: bot.ask?.trim() || botStateName(bot.status) };
    case "working":
    case "paused":
    case "unavailable":
      return { state: bot.status, text: botStateName(bot.status) };
    default:
      return { state: "idle", text: s.previewText?.trim() || bot?.purpose?.trim() || "" };
  }
}

const EMPTY_KEYS: ReadonlySet<string> = new Set();

/** Whether personal-Agent sources are configured and enabled so the sidebar's Bots section can be shown. */
export function botSourcesReady(sources: readonly AgentSourceStatus[] | null | undefined): boolean {
  return Boolean(sources?.length)
    && !sources.some((s) => !s.enabled || ["missing", "disabled", "no_accounts"].includes(s.setup ?? "") || s.accounts?.length === 0);
}

/** Chat row keys (`s:<mid>/<sid>`) represented by `rows` (excluding `going`). */
export function botRowKeys(
  rows: readonly Pick<AgentSession, "id" | "bot">[],
  going?: ReadonlySet<string>,
): ReadonlySet<string> {
  let keys: Set<string> | undefined;
  let anyRow = false;
  for (const r of rows) {
    if (going?.has(r.id)) continue;
    anyRow = true;
    const mid = r.bot?.machineId;
    const sid = r.bot?.sessionId;
    if (mid && sid) {
      keys ??= new Set();
      keys.add(sessionRowKey(mid, sid));
    }
  }
  return anyRow && keys ? keys : EMPTY_KEYS;
}

export interface ListedBotHomesInput {
  layoutShown: boolean;
  loaded: boolean;
  sources: readonly AgentSourceStatus[] | null | undefined;
  rows: readonly Pick<AgentSession, "id" | "bot">[];
  going?: ReadonlySet<string>;
}

/** Pure rule for which bot Home Chat keys currently have a row in the shown Bots section (#42034). */
export function listedBotHomeKeys({ layoutShown, loaded, sources, rows, going }: ListedBotHomesInput): ReadonlySet<string> {
  if (!layoutShown || !loaded || !botSourcesReady(sources)) return EMPTY_KEYS;
  return botRowKeys(rows, going);
}

/** Whether `s` is a bot Home Chat already represented in the shown Bots section (#42034). */
export function isOmittedBotHome(
  s: Pick<Session, "machine_id" | "session_id" | "bot">,
  botHomeKeys: ReadonlySet<string>,
): boolean {
  return Boolean(s.bot?.home) && botHomeKeys.size > 0 && botHomeKeys.has(sessionRowKey(s.machine_id, s.session_id));
}

/** Omit bot Home Chats represented in the shown Bots section, keeping the original array when nothing changes (#42034). */
export function omitListedBotHomes<S extends Pick<Session, "machine_id" | "session_id" | "bot">>(
  sessions: readonly S[],
  botHomeKeys: ReadonlySet<string>,
): readonly S[] {
  if (!botHomeKeys.size) return sessions;
  let out: S[] | undefined;
  for (let i = 0; i < sessions.length; i++) {
    const s = sessions[i]!;
    if (isOmittedBotHome(s, botHomeKeys)) out ??= sessions.slice(0, i);
    else if (out) out.push(s);
  }
  return out ?? sessions;
}

// Active local search/filter in the sidebar's Bots section so omitted bot Home Chats stay strictly in sync with drawn rows.
export interface PersonalAgentsFilterState {
  query: string;
  ids: ReadonlySet<string> | null;
}

let personalFilter: PersonalAgentsFilterState = { query: "", ids: null };
const filterListeners = new Set<() => void>();
const notifyFilter = () => filterListeners.forEach((l) => l());

export function getPersonalAgentsFilter(): PersonalAgentsFilterState {
  return personalFilter;
}

export function subscribePersonalAgentsFilter(listener: () => void): () => void {
  filterListeners.add(listener);
  return () => { filterListeners.delete(listener); };
}

export function setPersonalAgentsQuery(query: string) {
  if (personalFilter.query === query) return;
  personalFilter = { ...personalFilter, query };
  notifyFilter();
}

export function setPersonalAgentsFilteredIds(ids: ReadonlySet<string> | null) {
  if (personalFilter.ids === ids) return;
  if (personalFilter.ids && ids && personalFilter.ids.size === ids.size) {
    let same = true;
    for (const id of ids) if (!personalFilter.ids.has(id)) { same = false; break; }
    if (same) return;
  }
  personalFilter = { ...personalFilter, ids };
  notifyFilter();
}

export function resetPersonalAgentsFilter() {
  if (!personalFilter.query && personalFilter.ids === null) return;
  personalFilter = { query: "", ids: null };
  notifyFilter();
}
