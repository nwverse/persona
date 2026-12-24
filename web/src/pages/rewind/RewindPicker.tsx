// Choosing where a Persona conversation goes back to: the list of turns, newest first, and the confirmation that says what a rewind
// removes. "Rewind to here" and a refused turn open the confirmation, whose "Choose another turn" leads to the list. A chunk of its own.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { activityOf, when, whenExact } from "../../lib/format";
import { rewindBlockReasonText, turnsAfterMessage } from "../../lib/rewind-edit";
import { evaluateRewindPoint, previewRewind, rewindPointFailure, type RewindPoint, type RewindPointInput, type RewindPreview } from "../../lib/rewind-points";
import type { Item, Session } from "../../lib/types";
import { Button, Dialog, Spinner } from "../../ui/atoms";
import { readRewindTurns, rewindTurns, type RewindTurn } from "./turns";

export interface RewindRequest {
  itemId: string;
  /** The owner's words, for the composer; "" when the message is not theirs. */
  text: string;
  stop: boolean;
  anyPoint: boolean;
}

interface Point { id: string; turn?: RewindTurn }

function pointInput(session: Session, turn: RewindTurn): RewindPointInput {
  return {
    viewer_role: "full",
    session: {
      session_id: session.session_id, assistant: true, agent: session.agent, source_kind: session.source_kind ?? null,
      is_subagent: session.is_subagent, guest: session.guest, archived: session.archived, read_only: Boolean(session.read_only_reason),
      state: activityOf(session), starting: session.starting, pending_interactions: session.pending_interactions,
      has_queued_messages: (session.queued?.length ?? 0) > (session.queued_relayed ?? 0) || Boolean(session.undelivered?.some((m) => m.state === "waiting")),
      has_pending_input: session.pending_input, switching: session.switching, local_sending: session.compaction?.state === "running",
      capabilities: session.capabilities ?? null, driver: session.driver, can_fork: session.can_fork,
    },
    item: turn.item,
  };
}

function blockText(point: RewindPoint): string {
  switch (point.block_reason) {
    case null: return "";
    case "before_compact": return t("chat-rewind-list.blocked_before_compact");
    case "retired_segment": return t("chat-rewind-list.blocked_retired");
    case "not_yours": return t("chat-rewind-list.blocked_not_yours");
    case "switching": case "offline": case "needs_you": case "working": case "queued":
      return t("chat-rewind-list.blocked_state", { reason: rewindBlockReasonText(point.block_reason) });
    default: return t("rewind.unsupported");
  }
}

export default function RewindPicker({ mid, sid, session, speaker, start, liveItems, onRewind, onFork, onClose }: {
  mid: string;
  sid: string;
  session: Session;
  /** Persona's name in this chat. */
  speaker: string;
  /** Go straight to the confirmation of this item; without it, the list. */
  start?: string;
  liveItems: readonly Item[];
  onRewind: (request: RewindRequest) => Promise<void>;
  onFork?: (itemId: string) => void;
  onClose: () => void;
}) {
  const anyPoint = session.capabilities?.rewind_any_point === true;
  const [listed, setListed] = useState(!start); // the list was asked for: its pages are read from then on
  const list = useTurnPages(mid, sid, listed);
  // the list shows its own pages only: the chat behind it may hold more or fewer turns, and rows would come and go
  const items = listed ? list.items : liveItems;
  const turns = useMemo(() => rewindTurns(items), [items]);
  const [point, setPoint] = useState<Point | null>(start ? { id: start } : null);
  const [running, setRunning] = useState(false);
  const [failure, setFailure] = useState("");
  const [attempt, setAttempt] = useState(0);
  const confirm = usePreview(mid, sid, point?.id, anyPoint, attempt);
  const heading = point ? t("chat-rewind-list.confirm_title") : t("chat-rewind-list.title");
  const chosen = point && (point.turn ?? turnAt(turns, liveItems, point.id));
  const own = chosen && chosen.source === "you" && chosen.id.split("#")[0] === point.id.split("#")[0] ? chosen.text : "";
  const stop = Boolean(confirm.preview?.working);
  const ready = anyPoint ? Boolean(confirm.preview) : Boolean(point);
  const close = () => { if (!running) onClose(); };
  const run = () => {
    if (!point || running || !ready) return;
    setRunning(true);
    setFailure("");
    // the point the owner was shown, so what goes is exactly what the confirmation said
    void onRewind({ itemId: confirm.preview?.target_item_id || point.id, text: confirm.preview?.moved ? "" : own, stop, anyPoint })
      .then(onClose, (e: unknown) => { setFailure(e instanceof Error ? e.message : errorText(e)); setRunning(false); });
  };
  const failed = failure || confirm.error;
  // The button that led from one step to the other goes with its step, and the focus with it: keep it in the dialog, for the keys.
  const body = useRef<HTMLDivElement>(null);
  const step = Boolean(point);
  useEffect(() => {
    const el = body.current;
    if (el && !el.closest('[role="dialog"]')?.contains(document.activeElement)) el.focus();
  }, [step]);
  return (
    <Dialog open onClose={close} title={heading} width={520} footer={point ? (
      <>
        <Button tone="quiet" disabled={running} testId="rewind-choose" onClick={() => { setPoint(null); setFailure(""); setListed(true); }}>{t("chat-rewind-list.back")}</Button>
        {failed && anyPoint
          ? <Button tone="primary" onClick={() => { setFailure(""); setAttempt((n) => n + 1); }}>{t("chat-rewind-list.check_again")}</Button>
          : <Button tone="danger" busy={running} disabled={!ready} onClick={run} testId="rewind-confirm">{t(stop ? "chat-rewind-list.stop_and_rewind" : "chat-rewind-list.rewind")}</Button>}
      </>
    ) : undefined}>
      <div ref={body} tabIndex={-1} className="outline-none">{point
        ? <Confirmation point={point} chosen={chosen || undefined} items={items} liveItems={liveItems} turns={turns} preview={confirm.preview} loading={anyPoint && !confirm.preview && !failed} error={failed} anyPoint={anyPoint} speaker={speaker} />
        : <TurnList session={session} turns={turns} list={list} onPick={(turn) => setPoint({ id: turn.id, turn })} onFork={onFork && ((id) => { onClose(); onFork(id); })} />}</div>
    </Dialog>
  );
}

/** The turn an item belongs to: the last one that starts at it or before it. */
function turnAt(turns: readonly RewindTurn[], liveItems: readonly Item[], id: string): RewindTurn | undefined {
  const all = turns.length ? turns : rewindTurns(liveItems);
  const entry = id.split("#")[0];
  const exact = all.find((turn) => turn.id.split("#")[0] === entry);
  if (exact) return exact;
  const seq = liveItems.find((it) => it.id === id || it.id.split("#")[0] === entry)?.seq;
  return seq === undefined ? undefined : all.findLast((turn) => turn.seq <= seq);
}

function usePreview(mid: string, sid: string, itemId: string | undefined, enabled: boolean, attempt: number) {
  const [state, setState] = useState<{ key: string; preview?: RewindPreview; error?: string }>({ key: "" });
  const key = `${itemId ?? ""}/${attempt}`;
  useEffect(() => {
    if (!itemId || !enabled) return;
    const ctl = new AbortController();
    previewRewind(mid, sid, itemId, ctl.signal).then(
      (preview) => { if (!ctl.signal.aborted) setState({ key, preview }); },
      (e: unknown) => { if (!ctl.signal.aborted) setState({ key, error: rewindPointFailure(e) }); },
    );
    return () => ctl.abort();
  }, [mid, sid, itemId, enabled, key]);
  return state.key === key ? { preview: state.preview, error: state.error ?? "" } : { preview: undefined, error: "" };
}

interface TurnPages { items: Item[]; more: boolean; loading: boolean; error: string; loadOlder: () => void }

/** The conversation read page by page for the list, apart from the transcript behind it, which may fold or window its turns. */
function useTurnPages(mid: string, sid: string, enabled: boolean): TurnPages {
  const [state, setState] = useState<{ items: Item[]; before?: number; more: boolean; loading: boolean; error: string }>({ items: [], more: true, loading: false, error: "" });
  const ctl = useRef<AbortController | null>(null);
  const now = useRef(state);
  now.current = state;
  const loadOlder = useCallback(() => {
    const cur = now.current;
    if (!cur.more || ctl.current) return;
    const own = new AbortController();
    ctl.current = own;
    setState((s) => ({ ...s, loading: true, error: "" }));
    readRewindTurns(mid, sid, cur.before, own.signal).then((page) => {
      if (own.signal.aborted) return;
      ctl.current = null;
      const older = page.items ?? [];
      const known = new Set(cur.items.map((it) => it.id));
      const first = older[0]?.seq;
      // a page that moves the cursor nowhere ends the list rather than asking for itself again
      const moved = first !== undefined && (cur.before === undefined || first < cur.before);
      setState((s) => ({ items: [...older.filter((it) => !known.has(it.id)), ...s.items], before: moved ? first : s.before, more: Boolean(page.has_more) && moved, loading: false, error: "" }));
    }, (e: unknown) => {
      if (own.signal.aborted) return;
      ctl.current = null;
      setState((s) => ({ ...s, loading: false, error: errorText(e) }));
    });
  }, [mid, sid]);
  useEffect(() => {
    if (enabled) loadOlder();
    return () => { ctl.current?.abort(); ctl.current = null; };
  }, [enabled, loadOlder]);
  return { items: state.items, more: state.more, loading: state.loading, error: state.error, loadOlder };
}

function TurnList({ session, turns, list, onPick, onFork }: {
  session: Session;
  turns: readonly RewindTurn[];
  list: TurnPages;
  onPick: (turn: RewindTurn) => void;
  onFork?: (itemId: string) => void;
}) {
  const newestFirst = useMemo(() => [...turns].reverse(), [turns]);
  const box = useRef<HTMLDivElement>(null);
  const end = useRef<HTMLDivElement>(null);
  const { more, loading, error, loadOlder } = list;
  useEffect(() => {
    const el = end.current;
    if (!el || !more || loading || error || typeof IntersectionObserver === "undefined") return;
    const seen = new IntersectionObserver((entries) => { if (entries.some((e) => e.isIntersecting)) loadOlder(); }, { root: box.current, rootMargin: "160px" });
    seen.observe(el);
    return () => seen.disconnect();
  }, [more, loading, error, loadOlder, turns.length]);
  // The arrows move through the rows from anywhere in the dialog, which holds the focus itself when it opens.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "ArrowDown" && e.key !== "ArrowUp" && e.key !== "Home" && e.key !== "End") return;
      const list = box.current;
      if (!list || !list.closest('[role="dialog"]')?.contains(e.target as Node)) return;
      const rows = [...list.querySelectorAll<HTMLElement>("[data-rewind-row] button")];
      if (!rows.length) return;
      const at = rows.indexOf(document.activeElement as HTMLElement);
      const next = e.key === "Home" ? 0 : e.key === "End" ? rows.length - 1 : at < 0 ? 0 : at + (e.key === "ArrowDown" ? 1 : -1);
      e.preventDefault();
      rows[Math.max(0, Math.min(rows.length - 1, next))].focus();
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, []);
  return (
    <div ref={box} data-rewind-list data-scroll-box className="-mx-1 max-h-[60vh] overflow-y-auto px-1">
      <p className="pb-2 text-meta text-ink-2">{t("chat-rewind-list.intro")}</p>
      <ul className="divide-y divide-line">
        {newestFirst.map((turn) => <TurnRow key={turn.id} turn={turn} point={evaluateRewindPoint(pointInput(session, turn))} onPick={onPick} onFork={onFork} />)}
      </ul>
      {!newestFirst.length && !more && !error && <p className="py-6 text-center text-meta text-ink-3">{t("chat-rewind-list.empty")}</p>}
      {error && (
        <div className="flex flex-wrap items-center gap-2 pt-2 text-label">
          <p role="alert" className="min-w-0 text-red">{t("chat-rewind-list.load_failed", { error })}</p>
          <Button size="sm" onClick={loadOlder}>{t("chat-rewind-list.load_older")}</Button>
        </div>
      )}
      {more && !error && (
        <div ref={end} className="flex min-h-10 items-center justify-center pt-2">
          {loading
            ? <span role="status" className="flex items-center gap-2 text-label text-ink-3"><Spinner />{t("chat-rewind-list.loading")}</span>
            : <Button tone="quiet" size="sm" onClick={loadOlder}>{t("chat-rewind-list.load_older")}</Button>}
        </div>
      )}
    </div>
  );
}

function TurnRow({ turn, point, onPick, onFork }: { turn: RewindTurn; point: RewindPoint; onPick: (turn: RewindTurn) => void; onFork?: (itemId: string) => void }) {
  const source = t(`chat-rewind-list.source_${turn.source}`);
  const preview = turn.preview || t("chat-rewind-list.attachment_only");
  const branchAt = point.alternative === "branch" && onFork ? turn.replyBefore : undefined;
  const body = (
    <>
      <span className="flex min-w-0 items-baseline gap-2 text-label">
        <span className="min-w-0 truncate font-medium text-ink-2">{source}</span>
        <span className="ms-auto shrink-0 text-ink-3 tabular-nums" title={whenExact(turn.ts)}>{when(turn.ts)}</span>
      </span>
      <span className="truncate text-sm text-ink">{preview}</span>
    </>
  );
  if (point.can_rewind) {
    return (
      <li data-rewind-row={turn.id} data-source={turn.source}>
        <button type="button" onClick={() => onPick(turn)} aria-label={t("chat-rewind-list.row_label", { source, time: when(turn.ts), preview })}
          className="flex min-h-11 w-full min-w-0 flex-col gap-0.5 rounded-control px-2 py-2 text-left hover:bg-hover focus-visible:bg-hover">
          {body}
        </button>
      </li>
    );
  }
  return (
    <li data-rewind-row={turn.id} data-source={turn.source} data-blocked={point.block_reason} aria-disabled="true" className="flex min-w-0 flex-col gap-0.5 px-2 py-2">
      <div className="flex min-w-0 flex-col gap-0.5 opacity-60">{body}</div>
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-label text-ink-2">
        <span>{point.block_reason === "before_compact" && !branchAt ? t("chat-rewind-list.blocked_before_compact_first") : blockText(point)}</span>
        {branchAt && <Button size="sm" icon="branch" onClick={() => onFork?.(branchAt)}>{t("chat-rewind-list.branch")}</Button>}
      </div>
    </li>
  );
}

function Confirmation({ point, chosen, items, liveItems, turns, preview, loading, error, anyPoint, speaker }: {
  speaker: string;
  point: Point;
  chosen?: RewindTurn;
  items: readonly Item[];
  liveItems: readonly Item[];
  turns: readonly RewindTurn[];
  preview?: RewindPreview;
  loading: boolean;
  error: string;
  anyPoint: boolean;
}) {
  const cutId = preview?.target_item_id ?? point.id;
  const cut = items.find((it) => it.id === cutId) ?? liveItems.find((it) => it.id === cutId);
  const cutTurn = turnAt(turns, liveItems, cutId) ?? chosen;
  const reply = cut ? cut.role !== "user" && !cut.wake : false;
  const words = reply ? (cut?.text || cut?.tool_name || "").replace(/\s+/g, " ").trim().slice(0, 200) : cutTurn?.preview;
  const older = useMemo(() => {
    if (anyPoint) return undefined;
    const after = turnsAfterMessage(liveItems, point.id);
    return after.turnsAfter + after.backgroundTurnsAfter + 1;
  }, [anyPoint, liveItems, point.id]);
  const count = preview?.turns ?? older ?? 0;
  const removes = preview?.mid_turn
    ? count > 0 ? t("chat-rewind-list.removes_rest", { count }) : t("chat-rewind-list.removes_rest_only")
    : t("chat-rewind-list.removes", { count });
  const delivered = [
    preview?.supervision ? t("chat-rewind-list.supervision", { count: preview.supervision }) : "",
    preview?.relayed ? t("chat-rewind-list.relayed", { count: preview.relayed }) : "",
  ].filter(Boolean);
  return (
    <div className="flex flex-col gap-3 text-sm text-ink" data-rewind-confirm>
      {loading && <p role="status" className="flex items-center gap-2 text-ink-2"><Spinner />{t("chat-rewind-list.reading")}</p>}
      {error && <p role="alert" className="text-red">{error}</p>}
      {!loading && !error && (
        <>
          <p>{t(preview?.moved ? "chat-rewind-list.point_moved" : reply ? "chat-rewind-list.point_reply" : "chat-rewind-list.point_turn")}</p>
          <div className="flex min-w-0 flex-col gap-0.5 rounded-control bg-field px-3 py-2" data-rewind-point={cutId}>
            <span className="flex min-w-0 items-baseline gap-2 text-label text-ink-2">
              <span className="min-w-0 truncate font-medium">{reply ? speaker : t(`chat-rewind-list.source_${cutTurn?.source ?? "other"}`)}</span>
              <span className="ms-auto shrink-0 text-ink-3 tabular-nums">{when(cut?.ts ?? cutTurn?.ts)}</span>
            </span>
            <span className="line-clamp-2 [overflow-wrap:anywhere]">{words || t("chat-rewind-list.attachment_only")}</span>
          </div>
          <ul className="flex list-disc flex-col gap-1.5 ps-5 text-ink-2">
            <li data-rewind-count={count}>{removes}{preview?.first_message ? ` ${t("chat-rewind-list.first_message")}` : ""}</li>
            {delivered.length > 0 && <li data-rewind-delivered>{[...delivered, t("chat-rewind-list.not_sent_again")].join(" ")}</li>}
            <li>{t("chat-rewind-list.not_undone")}</li>
            {preview?.working && <li>{t("chat-rewind-list.working", { name: speaker })}</li>}
            {Boolean(preview?.waiting) && <li>{t("chat-rewind-list.waiting", { count: preview!.waiting! })}</li>}
          </ul>
        </>
      )}
    </div>
  );
}
