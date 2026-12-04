// Direction session filings (#11391, #11515, #11516, #22441): filing a session under a direction
// (`PUT /api/v1/assistant/sessions/{mid}/{sid}/direction`) and reading one direction in a single call
// (`GET /api/v1/assistant/directions/{id}`), gated behind the hub's `direction_sessions` feature.
import { useSyncExternalStore } from "react";
import { api, ApiError, enc, onCredentialChange } from "./api";
import { isBackgroundSupervisor } from "./background-supervisor";
import { conversationPage } from "./conversation-page";
import {
  directionTreeNow,
  leaderDirections,
  normalizeFiledSession,
  taskAgents,
  type DirectionFiledSession,
  type DirectionTree,
} from "./direction-tree";
import { sessionTitle } from "./format";
import type { Route } from "./router";
import { getState, hubHas, onHubEvent, useStore } from "./store";
import type { AgentState, AssistantInfo, Session } from "./types";
import type { Todo } from "./todos";

export const DIRECTION_SESSIONS_FEATURE = "direction_sessions";

/** Codes that `PUT .../direction` and `GET .../directions/{id}` answer 404 with as refusals, not missing routes. */
const NOT_FOUND_CODES = new Set(["session_not_found", "machine_not_found", "direction_not_found"]);

/** Where a filing write puts a session: a direction id, `""` for on its own, or `null` to remove its book entry. */
export type DirectionFilingTarget = string | null;

export interface DirectionFilingAnswer {
  direction: string | null;
  previous: string | null;
  changed: boolean;
}

export interface DirectionDetailRead {
  id: string;
  name: string;
  ended_at?: string;
  sessions: DirectionFiledSession[];
  sessions_unavailable: boolean;
}

/** True when a 404 or 405 means an older manager does not serve the direction-session routes (not a domain refusal). */
export function isDirectionSessionsRouteMissing(error: unknown): boolean {
  if (!(error instanceof ApiError)) return false;
  if (error.status !== 404 && error.status !== 405) return false;
  return !NOT_FOUND_CODES.has(error.code ?? "");
}

// ── Route-missing fallback until next hello / credential change ─────────────

let routesMissing = false;
const availabilityListeners = new Set<() => void>();
let unwatchHello: (() => void) | null = null;
let unwatchCredential: (() => void) | null = null;

function notifyAvailability() {
  availabilityListeners.forEach((l) => l());
}

export function subscribeDirectionSessionsAvailability(listener: () => void): () => void {
  availabilityListeners.add(listener);
  return () => {
    availabilityListeners.delete(listener);
  };
}

export function isDirectionSessionsMissing(): boolean {
  return routesMissing;
}

/** Hides direction-session entries until the next hub `hello` or sign-in change after a missing-route 404/405. */
export function markDirectionSessionsMissing(): void {
  if (!unwatchHello) unwatchHello = onHubEvent("hello", () => clearDirectionSessionsMissing());
  if (!unwatchCredential) unwatchCredential = onCredentialChange(() => clearDirectionSessionsMissing());
  if (routesMissing) return;
  routesMissing = true;
  notifyAvailability();
}

export function clearDirectionSessionsMissing(): void {
  if (!routesMissing) return;
  routesMissing = false;
  notifyAvailability();
}

/** Test / logout helper: clears missing-route state and detaches hub/credential watchers. */
export function resetDirectionSessions(): void {
  unwatchHello?.();
  unwatchHello = null;
  unwatchCredential?.();
  unwatchCredential = null;
  const changed = routesMissing;
  routesMissing = false;
  filedChangeListeners.clear();
  if (changed) notifyAvailability();
}

/** Whether the hub supports `direction_sessions` and the routes have not answered missing since the last hello. */
export function directionSessionsOn(features: readonly string[] = getState().features): boolean {
  return !routesMissing && hubHas(features as string[], DIRECTION_SESSIONS_FEATURE);
}

/** Reactive feature gate; pass `controlledFeatures` in controlled components/tests to skip the global store. */
export function useDirectionSessionsOn(controlledFeatures?: readonly string[]): boolean {
  const missing = useSyncExternalStore(
    subscribeDirectionSessionsAvailability,
    isDirectionSessionsMissing,
    isDirectionSessionsMissing,
  );
  const storeFeatures = useStore((s) => (controlledFeatures === undefined ? s.features : EMPTY_FEATURES));
  const features = controlledFeatures ?? storeFeatures;
  return !missing && hubHas(features as string[], DIRECTION_SESSIONS_FEATURE);
}

const EMPTY_FEATURES: readonly string[] = [];

// ── Filing change notifications (for open DirectionDetail views) ────────────

type FiledChangeListener = (directionIds: readonly (string | null)[]) => void;
const filedChangeListeners = new Set<FiledChangeListener>();

export function subscribeDirectionFiledChanges(listener: FiledChangeListener): () => void {
  filedChangeListeners.add(listener);
  return () => {
    filedChangeListeners.delete(listener);
  };
}

export function notifyDirectionFiledChanges(directionIds: readonly (string | null)[]): void {
  filedChangeListeners.forEach((l) => l(directionIds));
}

// ── REST API ────────────────────────────────────────────────────────────────

/** Files a session under a direction id, sets it on its own (`""`), or removes its book entry (`null`, keeping the
 *  `direction` key explicit because an omitted key means `""` to the hub). */
export async function fileSessionToDirection(
  machineId: string,
  sessionId: string,
  direction: DirectionFilingTarget,
  opts: { signal?: AbortSignal; headers?: HeadersInit } = {},
): Promise<DirectionFilingAnswer> {
  const path = `/assistant/sessions/${enc(machineId)}/${enc(sessionId)}/direction`;
  try {
    const res = await api<Record<string, unknown>>(path, {
      method: "PUT",
      json: { direction },
      signal: opts.signal,
      headers: opts.headers,
    });
    return {
      direction: typeof res?.direction === "string" ? res.direction : null,
      previous: typeof res?.previous === "string" ? res.previous : null,
      changed: res?.changed === true,
    };
  } catch (err) {
    if (isDirectionSessionsRouteMissing(err)) markDirectionSessionsMissing();
    throw err;
  }
}

/** Reads one direction's detail (`GET /api/v1/assistant/directions/{id}`), including quiet/offline/unlisted sessions. */
export async function readDirectionDetail(
  id: string,
  opts: { signal?: AbortSignal; headers?: HeadersInit } = {},
): Promise<DirectionDetailRead> {
  const path = `/assistant/directions/${enc(id)}`;
  try {
    const res = await api<Record<string, unknown>>(path, {
      dedupe: false,
      signal: opts.signal,
      headers: opts.headers,
    });
    const rawSessions = Array.isArray(res?.sessions) ? res.sessions : [];
    const sessions = orderFiledSessions(
      rawSessions.map(normalizeFiledSession).filter((s): s is DirectionFiledSession => s !== undefined),
    );
    return {
      id: typeof res?.id === "string" && res.id ? res.id : id,
      name: typeof res?.name === "string" ? res.name : "",
      ...(typeof res?.ended_at === "string" && res.ended_at ? { ended_at: res.ended_at } : {}),
      sessions,
      sessions_unavailable: res?.sessions_unavailable === true,
    };
  } catch (err) {
    if (isDirectionSessionsRouteMissing(err)) markDirectionSessionsMissing();
    throw err;
  }
}

// ── Ordering, standing, title, and navigation helpers (aligned with iOS #11516) ──

function stateRank(state: string): number {
  if (state === "needs_you") return 0;
  if (state === "working") return 1;
  return 2;
}

function parsedTime(iso?: string): number {
  if (!iso) return Number.NEGATIVE_INFINITY;
  const ms = Date.parse(iso);
  return Number.isFinite(ms) ? ms : Number.NEGATIVE_INFINITY;
}

/** Orders filed sessions: needs_you first, then working, then the rest; newest `at` first within each; id tiebreak. */
export function orderFiledSessions(sessions: readonly DirectionFiledSession[]): DirectionFiledSession[] {
  return [...sessions].sort((a, b) => {
    const ra = stateRank(a.state);
    const rb = stateRank(b.state);
    if (ra !== rb) return ra - rb;
    const ta = parsedTime(a.at);
    const tb = parsedTime(b.at);
    if (ta !== tb) return tb - ta;
    const ka = `${a.machine_id}/${a.session_id}`;
    const kb = `${b.machine_id}/${b.session_id}`;
    return ka < kb ? -1 : ka > kb ? 1 : 0;
  });
}

const OWN_STATES = new Set<AgentState>(["needs_you", "working", "idle", "unread", "offline", "unknown"]);

export type FiledSessionStanding =
  | { kind: "state"; state: AgentState; dot: AgentState }
  | { kind: "computer_offline"; dot: "offline" }
  | { kind: "list_unknown"; dot: "unknown" }
  | { kind: "not_listed"; dot: "unknown"; at?: string }
  | { kind: "computer_removed"; dot: "offline" }
  | { kind: "unknown_standing"; dot: "unknown" };

/** Resolves where a filed session stands, matching iOS `DirectionPageLogic.standing`. */
export function filedSessionStanding(
  session: Pick<DirectionFiledSession, "state" | "at">,
  liveState?: AgentState,
): FiledSessionStanding {
  switch (session.state) {
    case "computer_offline":
      return { kind: "computer_offline", dot: "offline" };
    case "list_unknown":
      return { kind: "list_unknown", dot: "unknown" };
    case "not_listed":
      return { kind: "not_listed", dot: "unknown", at: session.at };
    case "computer_removed":
      return { kind: "computer_removed", dot: "offline" };
    default:
      if (OWN_STATES.has(session.state as AgentState)) {
        const state = liveState ?? (session.state as AgentState);
        return { kind: "state", state, dot: state };
      }
      return { kind: "unknown_standing", dot: "unknown" };
  }
}

/** Prefers the live session's current title, falling back to the filed title, then `fallback`. */
export function filedSessionTitle(
  session: Pick<DirectionFiledSession, "title">,
  live?: Session,
  fallback = "Agent",
): string {
  if (live?.title && live.title !== "Claude Code") return live.title;
  if (session.title) return session.title;
  if (live) {
    const derived = sessionTitle(live);
    if (derived) return derived;
  }
  return fallback;
}

/** Navigation target for a filed session: `/persona/<sid>` for a Persona conversation, `/s/<mid>/<sid>` otherwise. */
export function filedSessionRoute(
  session: Pick<DirectionFiledSession, "machine_id" | "session_id">,
  live?: Session,
  conversations?: readonly Session[],
): Route {
  if (live?.assistant) {
    return conversationPage(live.session_id, live.machine_id, live.manager);
  }
  const conv = conversations?.find((c) => c.session_id === session.session_id);
  if (conv) {
    return conversationPage(conv.session_id, conv.machine_id, conv.manager);
  }
  return { name: "session", mid: session.machine_id, sid: session.session_id };
}

/** Finds the direction id currently listing this session in the live tree, if any. */
export function findFiledDirectionId(
  machineId: string,
  sessionId: string,
  tree: DirectionTree | null | undefined = directionTreeNow(),
): string | undefined {
  for (const d of leaderDirections(tree)) {
    if (d.sessions?.some((s) => s.machine_id === machineId && s.session_id === sessionId)) return d.id;
  }
  return undefined;
}

// ── Eligibility for "Move to direction…" (aligned with iOS `DirectionFilings.offers`) ──

export interface FileEligibilityFacts {
  features?: readonly string[];
  tree?: DirectionTree | null;
  assistant?: AssistantInfo | null;
  todos?: readonly Todo[];
  sessionsByKey?: ReadonlyMap<string, Session>;
}

function isOpenSupervisedTodo(td: Todo): boolean {
  if (td.done_at || td.cancelled_at || td.done_by === "cancelled") return false;
  return Boolean(td.supervision?.supervisor);
}

function collectTaskFollowers(tree: DirectionTree | null | undefined, todos: readonly Todo[] | undefined): Set<string> {
  const out = new Set<string>();
  if (tree) {
    // Only leader directions' tasks are guaranteed to have a supervisor; an owner's own to-do under the secretary
    // group without a supervisor may still be filed (#11516), while supervised secretary tasks are caught via `todos`.
    for (const d of leaderDirections(tree)) {
      for (const td of d.tasks ?? []) {
        for (const a of taskAgents(td)) {
          out.add(`${a.machine_id}/${a.session_id}`);
        }
      }
    }
  }
  if (todos) {
    for (const td of todos) {
      if (!isOpenSupervisedTodo(td)) continue;
      for (const a of td.agents ?? []) {
        if (!a.released_at && !a.dismissed_at) {
          out.add(`${a.machine_id}/${a.session_id}`);
        }
      }
    }
  }
  return out;
}

function followsSupervisedTask(
  machineId: string,
  sessionId: string,
  session: Session,
  followers: Set<string>,
  sessionsByKey?: ReadonlyMap<string, Session>,
): boolean {
  if (followers.size === 0) return false;
  let sid = sessionId;
  for (let depth = 0; depth < 8; depth++) {
    const key = `${machineId}/${sid}`;
    if (followers.has(key)) return true;
    const current = depth === 0 ? session : sessionsByKey?.get(key);
    let parent = current?.parent_session_id;
    if (!parent) {
      const at = sid.indexOf("@");
      if (at > 0) parent = sid.slice(0, at);
    }
    if (!parent || parent === sid) return false;
    sid = parent;
  }
  return false;
}

/** True when "Move to direction…" should be offered for `session` (matching iOS `DirectionFilings.offers`). */
export function canFileSessionToDirection(session: Session, facts: FileEligibilityFacts = {}): boolean {
  const st = getState();
  const features = facts.features ?? st.features;
  if (!directionSessionsOn(features)) return false;
  if (!session.machine_id || !session.session_id) return false;
  const tree = facts.tree !== undefined ? facts.tree : directionTreeNow();
  const leaders = leaderDirections(tree);
  if (leaders.length === 0) return false;

  const assistant = facts.assistant !== undefined ? facts.assistant : st.assistant;
  if (assistant?.main && session.session_id === assistant.main) return false;
  if (isBackgroundSupervisor(assistant, session.session_id)) return false;

  const leaderIds = new Set<string>(leaders.map((d) => d.id));
  for (const id of assistant?.leaders ?? []) leaderIds.add(id);
  if (leaderIds.has(session.session_id)) return false;

  const todos = facts.todos ?? st.todos;
  if (session.todo) {
    const linked = todos.find((td) => td.id === session.todo?.id);
    if (linked && isOpenSupervisedTodo(linked)) return false;
  }

  const followers = collectTaskFollowers(tree, todos);
  if (followsSupervisedTask(session.machine_id, session.session_id, session, followers, facts.sessionsByKey)) {
    return false;
  }
  return true;
}
