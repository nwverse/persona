// Rewinding a Persona conversation to any point (docs/protocol/protocol.md "Rewinding to any point"): the rule for which points can
// be chosen (spec/fixtures/rewind-edit/rewind_points.json), the list of turns, and the two calls. Editing keeps its own rule
// (rewind-edit.ts). Loaded with the dialog, off the first screen.
import { t } from "../i18n";
import { api, ApiError, sessionPath } from "./api";
import { injectedOf } from "./injected";
import { sourceOf } from "./message-source";
import { rewindFailure, type RewindResult } from "./rewind";
import { evaluateRewindEdit, type RewindEditItemInput, type RewindEditSessionInput } from "./rewind-edit";
import { isUserInput, parseUserText } from "./turns";
import type { Item, ItemsPage } from "./types";

export type RewindPointBlock =
  | "archived" | "read_only" | "guest" | "unsupported" | "not_yours" | "retired_segment" | "before_compact"
  | "switching" | "offline" | "needs_you" | "working" | "queued";

export interface RewindPointInput {
  viewer_role: string;
  session: RewindEditSessionInput & { can_fork?: boolean };
  item: RewindEditItemInput;
}

export interface RewindPoint {
  can_rewind: boolean;
  /** A turn is running: the rewind stops it first. */
  needs_stop: boolean;
  block_reason: RewindPointBlock | null;
  /** What the row offers instead of a rewind that cannot be done. */
  alternative: "branch" | null;
  /** The message is the owner's: its words go back into the composer. */
  restores_text: boolean;
}

const refused = (block_reason: RewindPointBlock, alternative: RewindPoint["alternative"] = null): RewindPoint =>
  ({ can_rewind: false, needs_stop: false, block_reason, alternative, restores_text: false });

/** Whether an item can be rewound to. With capabilities.rewind_any_point nobody's turn is refused for who started it, and a
 *  running turn or waiting messages are no reason either; without it (older servers and computers, other engines) only what
 *  evaluateRewindEdit allows is offered, so nothing is that would then fail. */
export function evaluateRewindPoint(input: RewindPointInput): RewindPoint {
  const { session, item } = input;
  const own = evaluateRewindEdit(input);
  const mine = own.block_reason !== "non_user_item";
  if (!session.capabilities?.rewind_any_point) {
    if (own.can_rewind) return { can_rewind: true, needs_stop: false, block_reason: null, alternative: null, restores_text: !item.image_only };
    if (!mine) return refused("not_yours");
    const reason = own.block_reason;
    if (reason === null || reason === "non_user_item" || reason === "image_only" || reason === "images_unsupported") return refused("unsupported");
    return refused(reason, reason === "before_compact" && session.can_fork ? "branch" : null);
  }
  if (session.archived) return refused("archived");
  if (input.viewer_role !== "full" || session.read_only || session.capabilities.send === false) return refused("read_only");
  if (session.guest) return refused("guest");
  if (session.is_subagent || session.session_id.includes("@") || session.capabilities.rewind !== true) return refused("unsupported");
  if (item.retired_segment) return refused("retired_segment");
  if (item.before_compact) return refused("before_compact", session.can_fork ? "branch" : null);
  if (session.switching) return refused("switching");
  const running = session.state === "working" || session.state === "needs_you" || (session.pending_interactions ?? 0) > 0 || Boolean(session.starting);
  return { can_rewind: true, needs_stop: running, block_reason: null, alternative: null, restores_text: mine && item.kind === "text" && Boolean(item.text?.trim()) };
}

export type RewindTurnSource = "you" | "supervision" | "conversation" | "scheduled" | "background" | "other";

export interface RewindTurn {
  /** The first item of the turn: what the rewind names. */
  id: string;
  seq: number;
  ts?: string;
  source: RewindTurnSource;
  /** One line; "" for a picture or a file alone. */
  preview: string;
  /** The owner's words as the composer takes them; "" for a turn they did not start. */
  text: string;
  item: RewindEditItemInput;
  /** The last reply before the turn: where "Branch to new chat from here" branches. */
  replyBefore?: string;
}

const entryOf = (it: Item) => it.id.split("#")[0];
const oneLine = (s: string) => s.replace(/\s+/g, " ").trim();

const SOURCES: Record<string, RewindTurnSource> = {
  supervision: "supervision", conversation: "conversation", side_conversation: "conversation",
  patrol: "scheduled", followup: "scheduled", scheduled_task: "scheduled",
};

/** The turns of the loaded items, oldest first, whoever started them: a message or a picture that went in as input, or a
 *  background task's notice that woke Persona. A message taken in midway or taken back starts none. */
export function rewindTurns(items: readonly Item[]): RewindTurn[] {
  const out: RewindTurn[] = [];
  const at = new Map<string, RewindTurn>();
  let reply: string | undefined;
  for (const it of items) {
    if (it.role === "assistant" && it.kind === "text" && it.id.includes("#") && !it.id.startsWith("line")) reply = it.id;
    const input = isUserInput(it);
    if (!(input || it.wake) || it.queued || it.withdrawn) continue;
    const injected = injectedOf(it);
    const source = sourceOf(it, injected);
    const parsed = input && it.kind === "text" ? parseUserText(it.text ?? "") : undefined;
    const words = parsed?.text ?? "";
    const seen = at.get(entryOf(it));
    const kind: RewindTurnSource = it.wake ? "background" : it.from ? "conversation" : source ? SOURCES[source.kind] ?? "other" : injected ? "other" : "you";
    const preview = oneLine(kind === "you" || kind === "conversation" ? words : injected?.title || injected?.line || source?.title || words || it.text || "").slice(0, 200);
    if (seen) {
      // the blocks of one message: a picture before its words, a snapshot before the request
      if (!seen.preview && preview) Object.assign(seen, { preview, id: input && it.kind === "text" ? it.id : seen.id });
      if (seen.source === "you" && kind !== "you") Object.assign(seen, { source: kind, text: "", item: inputOf(it, Boolean(injected), source?.kind) });
      else if (seen.source === "you" && words) Object.assign(seen, { text: seen.text ? `${seen.text}\n${words}` : words, item: { ...seen.item, kind: "text", text: words, image_only: false } });
      continue;
    }
    const turn: RewindTurn = {
      id: it.id, seq: it.seq, ts: it.ts, source: kind, preview, text: kind === "you" ? words : "",
      item: inputOf(it, Boolean(injected), source?.kind), replyBefore: reply,
    };
    at.set(entryOf(it), turn);
    out.push(turn);
  }
  return out;
}

function inputOf(it: Item, injected: boolean, sourceKind?: string): RewindEditItemInput {
  return {
    id: it.id, role: it.role, kind: it.kind, text: it.text, image_only: it.kind === "image", wake: it.wake, from: it.from, injected,
    source_kind: sourceKind, before_compact: it.before_compact, retired_segment: it.retired_segment,
  };
}

const PAGE = "turns=20&fold_work=1&lazy_images=1";

/** One page of the conversation, newest first when `before` is not given. No background folding: the turns it folds are listed. */
export function readRewindTurns(mid: string, sid: string, before: number | undefined, signal: AbortSignal): Promise<ItemsPage> {
  return api<ItemsPage>(`${sessionPath(mid, sid)}/items?${PAGE}${before === undefined ? "" : `&before_seq=${before}`}`, { signal });
}

export interface RewindPreview {
  target_item_id: string;
  /** The cut starts earlier than the point asked for. */
  moved?: boolean;
  mid_turn?: boolean;
  turns: number;
  first_message?: boolean;
  supervision?: number;
  relayed?: number;
  working?: boolean;
  waiting?: number;
}

/** What a rewind to an item would do. `restore: "preview"` is a value older hubs refuse, so they never take it for a rewind. */
export function previewRewind(mid: string, sid: string, itemId: string, signal?: AbortSignal): Promise<RewindPreview> {
  return api<RewindPreview>(`${sessionPath(mid, sid)}/rewind`, { method: "POST", json: { target_item_id: itemId, restore: "preview" }, signal });
}

/** Rewinds to before an item named by its exact id. Rejects with the reason in the error's message. */
export async function rewindToPoint(mid: string, sid: string, itemId: string, opts: { stop: boolean; history?: string }): Promise<RewindResult> {
  try {
    return await api<RewindResult>(`${sessionPath(mid, sid)}/rewind`, {
      method: "POST",
      json: { target_item_id: itemId, restore: "conversation", reason: "rewind", ...(opts.stop ? { stop: true } : {}), ...(opts.history ? { expected_history: opts.history } : {}) },
    });
  } catch (e) {
    throw new Error(rewindPointFailure(e));
  }
}

export function rewindPointFailure(e: unknown): string {
  if (e instanceof ApiError && (e.code === "rewind_mismatch" || e.code === "rewind_busy")) return t("chat-rewind-list.error_changed");
  if (e instanceof ApiError && e.code === "rewind_before_compact") return t("chat-rewind-list.blocked_before_compact");
  if (e instanceof ApiError && e.code === "rewind_retired_segment") return t("chat-rewind-list.blocked_retired");
  return rewindFailure(e);
}
