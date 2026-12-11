// Panel-only helpers for the composer's lazy + / @ menu (ComposerPanel.tsx, AssistantComposerPanel.tsx).
// Kept separate from lib/mentions.ts so session/workspace matching and lib-mentions strings stay off the first screen.
import { t } from "../i18n";
import { listedKeys, rowKey } from "./child-sessions";
import { foldRows } from "./folded-rows";
import { isStoppedAgent, shortPath, stateOf } from "./format";
import { agentLabel, displayTitle, folderName } from "./mentions";
import { byTime } from "./times";
import type { Todo } from "./todos";
import type { Session } from "./types";
import type { Workspace } from "./workspace-board";

/** Default session limit when nothing is typed after @ (matching iOS MentionRows.sessions). */
export const EMPTY_SESSION_LIMIT = 8;
/** Upper bound on matching sessions shown for a typed @ filter; additional matches appear in the overflow hint. */
export const FILTER_SESSION_LIMIT = 20;

/** Case-, width-, and diacritic-insensitive search folding (matching iOS MentionRows.folded). */
export function foldSearch(value: string): string {
  return value.normalize("NFKD").replace(/\p{M}+/gu, "").normalize("NFKC").toLowerCase();
}

/** A path as typed after @: relative to the session's folder when inside it. */
export function relPath(path: string, cwd?: string): string {
  if (!cwd) return path;
  const base = cwd.replace(/\/+$/, "");
  return path.startsWith(`${base}/`) ? path.slice(base.length + 1) : path;
}

/** Where to list for a query with a slash in it: the folder part (relative to cwd, or absolute / ~) and the rest. */
export function browseTarget(query: string, cwd?: string): { dir: string; typed: string; filter: string } | null {
  const slash = query.lastIndexOf("/");
  if (slash < 0) return null;
  const typed = query.slice(0, slash + 1); // what stays typed in front of a picked name
  const filter = query.slice(slash + 1);
  const part = typed.replace(/\/+$/, "");
  let dir: string;
  if (typed.startsWith("/")) dir = part || "/";
  else if (typed.startsWith("~")) dir = part || "~";
  else if (cwd) dir = `${cwd.replace(/\/+$/, "")}/${part}`;
  else return null;
  return { dir, typed, filter };
}

/** Whether a name matches what is typed: anywhere in it, case- and width-insensitive; hidden files only when asked for. */
export function nameMatches(name: string, filter: string): boolean {
  const f = foldSearch(filter);
  if (name.startsWith(".") && !f.startsWith(".")) return false;
  return foldSearch(name).includes(f);
}

/** Ranks matches: names that start with the query first, then the rest, each keeping its order. */
export function byPrefix<T>(rows: T[], name: (t: T) => string, filter: string): T[] {
  const f = foldSearch(filter);
  if (!f) return rows;
  const head = rows.filter((r) => foldSearch(name(r)).startsWith(f));
  return [...head, ...rows.filter((r) => !foldSearch(name(r)).startsWith(f))];
}

/** The sessions this page holds, each once (#12983): the chats opened here as their complete rows (the store's
 *  `sessions`), then the Agents list's rows of the others (`sessionSummaries`), plus any task-bound rows held outside
 *  the current Agents window (`taskRows`). A paging hub pushes no `sessions` (docs/lessons/web.md), so an Agent nobody
 *  opened here is only in the list. Child sessions fold into their parent, as in every list (#5120). */
export function pageSessions(
  sessions: Record<string, Session[]>,
  listed: readonly Session[],
  extra: readonly Session[] = [],
): Session[] {
  const complete = Object.values(sessions).flat();
  const opened = listedKeys(complete);
  const rest: Session[] = [];
  for (const s of [...listed, ...extra]) {
    const key = rowKey(s.machine_id, s.session_id);
    if (opened.has(key)) continue;
    opened.add(key);
    rest.push(s);
  }
  return foldRows([...complete, ...rest]);
}

export interface MentionSessionOptions {
  /** Current conversation draft key ("mid/sid"), excluded from results and used to rank bound Agents first. */
  except?: string;
  /** Todos used to identify Agents bound to the current conversation and finished/closed tasks. */
  todos?: readonly Todo[];
  /** Human-readable machine label resolver (returns "" when unknown). */
  machineName?: (machineId: string) => string;
  /** Maximum number of sessions returned (defaults to EMPTY_SESSION_LIMIT when empty, FILTER_SESSION_LIMIT when filtering). */
  limit?: number;
}

export interface RankedMentionSessions {
  sessions: Session[];
  /** Bound active sessions (tier 0: needs_you, tier 1: working) shown at the top of a bare @ list. */
  lead: Session[];
  /** Mentionable sessions omitted from `sessions` (hidden finished/archived ones on empty query or items beyond `limit`). */
  remaining: number;
  /** Total mentionable sessions in the pool (or total matching sessions when filtering). */
  total: number;
}

/** Whether a session represents finished or archived work that stays hidden on empty @ until a filter matches it. */
export function isMentionSessionFinished(s: Session, closedTodoIds?: ReadonlySet<string>): boolean {
  if (s.archived || s.deleted) return true;
  const phase = stateOf(s);
  if (phase === "needs_you" || phase === "working" || s.starting) return false;
  if (s.status === "done" || s.work?.phase === "done") return true;
  if (s.todo?.id && closedTodoIds?.has(s.todo.id)) return true;
  if (s.completed_todo && !s.todo) return true;
  if (isStoppedAgent(s)) return true;
  return false;
}

function parseConversationKey(key: string | undefined): { mid: string; sid: string } {
  if (!key) return { mid: "", sid: "" };
  const slash = key.indexOf("/");
  if (slash <= 0) return { mid: "", sid: key };
  return { mid: key.slice(0, slash), sid: key.slice(slash + 1) };
}

function isTodoClosed(todo: Pick<Todo, "done_at" | "start_error" | "cancelled_at" | "done_by" | "supervision" | "view">): boolean {
  if (todo.view?.section === "done" || todo.view?.reason === "superseded" || todo.view?.line?.key === "superseded") return true;
  const cancelled = Boolean(todo.cancelled_at) || todo.done_by === "cancelled"
    || (todo.done_by === "review" && (todo.supervision?.state === "cancelled" || todo.supervision?.reviews?.at(-1)?.verdict === "cancelled"));
  return Boolean(todo.done_at) && (!todo.start_error || cancelled);
}

/**
 * Ranks and filters mentionable Agent sessions using the shared iOS/web rules:
 * - Empty query: bound to this conversation + needs owner, then bound + working, then recent active; finished/archived hidden.
 * - Non-empty query: case-, width-, and accent-insensitive match on title, machine, folder, and Agent/slot/task names
 *   (including finished/archived matches), active matches ahead of finished/archived, title prefix matches first, then relevance and recency.
 */
export function rankMentionSessions(
  all: readonly Session[],
  query: string,
  options: MentionSessionOptions = {},
): RankedMentionSessions {
  const { except, todos, machineName } = options;
  const { mid: selfMid, sid: selfSid } = parseConversationKey(except);
  const boundSessionKeys = new Set<string>();
  const boundTodoIds = new Set<string>();
  const closedTodoIds = new Set<string>();

  if (todos?.length) {
    for (const todo of todos) {
      const closed = isTodoClosed(todo);
      if (closed) closedTodoIds.add(todo.id);
      const bound = Boolean(
        selfSid && (
          todo.origin === selfSid
          || todo.conversation_id === selfSid
          || todo.direction_id === selfSid
          || todo.effective_direction_id === selfSid
          || todo.supervision?.supervisor === selfSid
        ),
      );
      if (!bound) continue;
      if (!closed) boundTodoIds.add(todo.id);
      for (const agent of todo.agents ?? []) {
        if (!agent.released_at && !agent.dismissed_at) {
          boundSessionKeys.add(rowKey(agent.machine_id, agent.session_id));
        }
      }
      if (todo.responsible?.kind === "session" && todo.responsible.machine_id && todo.responsible.session_id) {
        boundSessionKeys.add(rowKey(todo.responsible.machine_id, todo.responsible.session_id));
      }
    }
  }

  const isBound = (s: Session): boolean => {
    if (!selfSid) return false;
    if (boundSessionKeys.has(rowKey(s.machine_id, s.session_id))) return true;
    if (s.todo?.id && boundTodoIds.has(s.todo.id)) return true;
    if (s.parent_session_id === selfSid && (!s.parent_machine_id || !selfMid || s.parent_machine_id === selfMid)) return true;
    if (s.folded_under === selfSid && (!s.folded_under_machine_id || !selfMid || s.folded_under_machine_id === selfMid)) return true;
    if (s.parent_agent_id === selfSid && (!selfMid || s.machine_id === selfMid)) return true;
    if (s.root_session_id === selfSid) return true;
    if (s.origin_ref === selfSid) return true;
    return false;
  };

  const candidates = all.filter((s) => !s.assistant && !s.deleted && `${s.machine_id}/${s.session_id}` !== except);
  const q = foldSearch(query.trim());
  const limit = options.limit ?? (q ? FILTER_SESSION_LIMIT : EMPTY_SESSION_LIMIT);

  type Scored = {
    session: Session;
    finished: boolean;
    prefix: boolean;
    tier: number;
    title: string;
  };

  const score = (s: Session): Scored | null => {
    const title = displayTitle(s);
    const finished = isMentionSessionFinished(s, closedTodoIds);
    const phase = stateOf(s);
    const needsOwner = !finished && (phase === "needs_you" || (s.pending_interactions ?? 0) > 0);
    const working = !finished && !needsOwner && (phase === "working" || Boolean(s.starting));
    const bound = isBound(s);
    const tier = bound && needsOwner ? 0 : bound && working ? 1 : finished ? 3 : 2;

    if (!q) {
      if (finished) return null;
      return { session: s, finished, prefix: false, tier, title };
    }

    const machine = machineName?.(s.machine_id)?.trim() ?? "";
    const execMachine = s.execution_machine_id ? (machineName?.(s.execution_machine_id)?.trim() ?? "") : "";
    const folder = folderName(s.cwd);
    const agent = agentLabel(s);
    const titleFields = [
      title,
      s.title ?? "",
      s.todo?.title ?? "",
      s.completed_todo?.title ?? "",
    ];
    const allFields = [
      ...titleFields,
      s.slot_name ?? "",
      s.agent_name ?? "",
      machine,
      s.machine_id,
      execMachine,
      s.execution_machine_id ?? "",
      s.space_name ?? "",
      agent,
      folder,
      s.session_id,
    ];
    let matched = false;
    for (const field of allFields) {
      if (field && foldSearch(field).includes(q)) {
        matched = true;
        break;
      }
    }
    if (!matched) return null;
    // Match iOS MentionRows.taskRows: restrict the prefix boost to titles so a computer name prefix does not outrank title hits.
    const prefix = titleFields.some((field) => field && foldSearch(field).startsWith(q));
    return { session: s, finished, prefix, tier, title };
  };

  const scored: Scored[] = [];
  for (const s of candidates) {
    const entry = score(s);
    if (entry) scored.push(entry);
  }

  scored.sort((a, b) => {
    if (q) {
      const fin = (a.finished ? 1 : 0) - (b.finished ? 1 : 0);
      if (fin) return fin;
      const pre = (a.prefix ? 0 : 1) - (b.prefix ? 0 : 1);
      if (pre) return pre;
    }
    const tierDiff = a.tier - b.tier;
    if (tierDiff) return tierDiff;
    return byTime(b.session.updated_at, a.session.updated_at);
  });

  const shownEntries = scored.slice(0, limit);
  const shown = shownEntries.map((entry) => entry.session);
  const lead = q ? [] : shownEntries.filter((entry) => entry.tier <= 1).map((entry) => entry.session);
  const total = q ? scored.length : candidates.length;
  return { sessions: shown, lead, remaining: Math.max(0, total - shown.length), total };
}

/** Other agents' sessions, ranked for the @ picker, at most `limit` (PromptItems.sessions). */
export function otherSessions(
  all: Session[],
  except: string | undefined,
  query: string,
  limit = EMPTY_SESSION_LIMIT,
  options?: Omit<MentionSessionOptions, "except" | "limit">,
): Session[] {
  return rankMentionSessions(all, query, { ...options, except, limit }).sessions;
}

/** Secondary label for a session row: "computer · folder" (matching iOS TaskPlace.line), falling back to "runtime · folder" when no computer name is known. */
export function sessionDetail(s: Session, machineName?: (id: string) => string): string {
  const folder = folderName(s.cwd);
  const machine = machineName?.(s.machine_id)?.trim() ?? "";
  if (machine) {
    const second = folder && folder !== machine ? folder : (!folder ? agentLabel(s) : "");
    return [machine, second].filter(Boolean).join(" · ");
  }
  return [agentLabel(s), folder].filter(Boolean).join(" · ");
}

/** The quote for a picked session, sent as a <persona-context> before the message (PromptItems.quote). */
export function sessionQuote(s: Session): { title: string; url: string; text: string } {
  const lines = [t("lib-mentions.quote_session", { title: displayTitle(s), agent: agentLabel(s) }), t("lib-mentions.quote_cwd", { cwd: s.cwd })];
  const last = s.last_text?.trim();
  if (last) lines.push(t("lib-mentions.quote_last", { text: [...last].slice(0, 600).join("") }));
  return { title: displayTitle(s), url: `persona://session/${s.machine_id}/${s.session_id}`, text: lines.join("\n") };
}

/** Workspaces (GET /workspaces, docs/web/workspace-board.md) matching the query by title, folder or computer: ones whose
 * title starts with it first, then available before unavailable, each keeping the hub's order. One per computer and
 * folder (a host space and a session folder can name the same place); folderless host spaces can't be worked in. */
export function workspaceMatches(all: Workspace[], query: string, machineName: (id: string) => string, limit = 8): Workspace[] {
  const q = foldSearch(query);
  const seen = new Set<string>();
  const hits = all.filter((w) => {
    if (!w.cwd) return false;
    const key = `${w.machine_id}\n${w.cwd.replace(/\/+$/, "")}`;
    if (seen.has(key)) return false;
    seen.add(key);
    return !q || [workspaceTitle(w), w.cwd, machineName(w.machine_id), w.branch ?? ""].some((x) => foldSearch(x).includes(q));
  });
  const ranked = byPrefix(hits, workspaceTitle, q);
  return [...ranked.filter((w) => w.available !== false), ...ranked.filter((w) => w.available === false)].slice(0, limit);
}

/** A workspace's name: the host's title, else its folder's. */
export function workspaceTitle(w: Pick<Workspace, "title" | "cwd">): string {
  return w.title?.trim() || folderName(w.cwd) || w.cwd;
}

/** The @ menu's second line for a workspace: computer · folder (· branch). */
export function workspaceDetail(w: Workspace, machineName: (id: string) => string): string {
  return [machineName(w.machine_id), shortPath(w.cwd), w.branch].filter(Boolean).join(" · ");
}

/** The context for a picked workspace: `<persona-context kind="workspace" machine="…" cwd="…">`. The hub reads the two
 * attributes and adds what it knows about the place (docs/assistant/assistant.md "Workspace mentions"); the body is for people
 * and clients that show it as is. */
export function workspaceContext(w: Workspace, machineName: (id: string) => string): { title: string; url: string; text: string; attrs: Record<string, string> } {
  const title = workspaceTitle(w);
  const lines = [t("lib-mentions.workspace_title", { title }), t("lib-mentions.workspace_machine", { machine: machineName(w.machine_id) }), t("lib-mentions.quote_cwd", { cwd: w.cwd })];
  if (w.branch) lines.push(t("lib-mentions.workspace_branch", { branch: w.branch }));
  return { title, url: "", text: lines.join("\n"), attrs: { machine: w.machine_id, cwd: w.cwd, ...(w.branch ? { branch: w.branch } : {}) } };
}
