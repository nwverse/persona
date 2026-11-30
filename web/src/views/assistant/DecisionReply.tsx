import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, enc, errorText, isTransient } from "../../lib/api";
import { sendRouted } from "../../lib/feed";
import { useComposition } from "../../lib/ime";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { apiOp } from "../../lib/ops";
import { getState, hubHas, refreshTodos } from "../../lib/store";
import type { TodoAskAnswered } from "../../lib/todo-view-wire";
import type { Todo, TodoAsk } from "../../lib/todos";
import { Button } from "../../ui/atoms";

export type ReplyTodo = Pick<Todo, "id" | "origin" | "manager" | "view"> & { title?: string };
export type ReplyTarget = { askId: string } | { conversation: string };

const RFC3339 = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$/i;

/** Compare two ask round timestamps by exact instant (preserving sub-millisecond precision). */
function sameAskRound(a?: string, b?: string): boolean {
  if (!a || !b) return false;
  if (a === b) return true;
  const ma = RFC3339.exec(a);
  const mb = RFC3339.exec(b);
  if (!ma || !mb) return false;
  const secA = Date.parse(`${ma[1]}${ma[3]}`);
  const secB = Date.parse(`${mb[1]}${mb[3]}`);
  if (!Number.isFinite(secA) || secA !== secB) return false;
  return (ma[2] ?? "").replace(/0+$/, "") === (mb[2] ?? "").replace(/0+$/, "");
}

export function decisionReplyTarget(
  todo: ReplyTodo,
  ask: TodoAsk,
  supportsTodoAsks = hubHas(getState().features, "todo_asks"),
): ReplyTarget | undefined {
  const projected = todo.view?.asks?.find(
    (item) =>
      item.home === "todo" &&
      item.kind === "decision" &&
      Boolean(item.id) &&
      !item.id.startsWith("step:") &&
      sameAskRound(item.round, ask.asked_at),
  );
  if (projected) return { askId: projected.id };
  if (todo.origin) return { conversation: todo.origin };
  if (supportsTodoAsks && ask.asked_at) return { askId: `todo:decision@${ask.asked_at}` };
  return undefined;
}

/** The inline custom-instruction composer shared by a decision row and the to-do's own card. */
export function DecisionReply({
  id,
  todo,
  ask,
  target,
  admission,
  disabled = false,
  onBusyChange,
  onUncertainChange,
  onActiveChange,
  onFocus,
  onAnswered,
}: {
  id: string;
  todo: ReplyTodo;
  ask: TodoAsk;
  target: ReplyTarget;
  admission?: { current: boolean };
  disabled?: boolean;
  onBusyChange?: (busy: boolean) => void;
  onUncertainChange?: (uncertain: boolean) => void;
  onActiveChange?: (active: boolean) => void;
  onFocus?: () => void;
  onAnswered?: () => void;
}) {
  const ime = useComposition();
  const fieldRef = useRef<HTMLTextAreaElement>(null);
  const [draft, setDraft] = useState("");
  const [focused, setFocused] = useState(false);
  const [busy, setBusy] = useState(false);
  const [receipt, setReceipt] = useState("");
  const [error, setError] = useState("");
  const [uncertain, setUncertain] = useState(false);
  const ownAdmission = useRef(false);
  const sending = admission ?? ownAdmission;
  const text = draft.trim();
  const active = !receipt && (focused || draft.length > 0 || busy || Boolean(error) || uncertain);

  const onActiveChangeRef = useRef(onActiveChange);
  useLayoutEffect(() => {
    onActiveChangeRef.current = onActiveChange;
  }, [onActiveChange]);
  useEffect(() => {
    onActiveChangeRef.current?.(active);
  }, [active]);
  useEffect(() => () => onActiveChangeRef.current?.(false), []);

  useLayoutEffect(() => {
    const el = fieldRef.current;
    if (!el) return;
    if (!draft) {
      el.style.height = "";
      return;
    }
    el.style.height = "auto";
    if (el.scrollHeight > 0) el.style.height = `${Math.min(el.scrollHeight, 112)}px`;
  }, [draft]);

  const send = async () => {
    if (!text || disabled || sending.current || receipt || uncertain) return;
    sending.current = true;
    setBusy(true);
    setError("");
    onBusyChange?.(true);
    try {
      if ("askId" in target) {
        const owner = credentialOwner();
        const result = await apiOp<TodoAskAnswered>(`/todos/${enc(todo.id)}/asks/${enc(target.askId)}/answer`, {
          method: "POST",
          headers: todo.manager ? { [MANAGER_HEADER]: todo.manager } : undefined,
          json: { text },
          isAuthContextCurrent: () => credentialOwner() === owner,
        });
        setReceipt(t(result.delivered === "none" ? "assistant-brief.recorded_not_delivered" : "assistant-decisionrow.answer_recorded"));
        onAnswered?.();
        void refreshTodos();
      } else {
        await sendRouted(target.conversation, text, { todoId: todo.id, askedAt: ask.asked_at, manager: todo.manager });
        setReceipt(t("assistant-decisionrow.answer_recorded"));
        onAnswered?.();
      }
    } catch (e) {
      if (e instanceof ApiError && e.code === "ask_stale") {
        setReceipt(t("assistant-brief.handled"));
        onAnswered?.();
        void refreshTodos();
      } else if (e instanceof ApiError && e.code === "send_in_doubt") {
        setError(errorText(e));
        setUncertain(true);
        onUncertainChange?.(true);
        void refreshTodos();
      } else if (isTransient(e)) {
        setError(t("assistant-decisionrow.reply_unconfirmed"));
        setUncertain(true);
        onUncertainChange?.(true);
        void refreshTodos();
      } else {
        setError(t("assistant-decisionrow.failed", { error: errorText(e) }));
      }
    } finally {
      sending.current = false;
      setBusy(false);
      onBusyChange?.(false);
    }
  };

  const ariaLabel = todo.title
    ? t("assistant-decisionrow.another_row", { title: todo.title })
    : t("assistant-decisionrow.reply_label");

  if (receipt) return <p id={id} role="status" data-decision-done className="text-label text-ink-2">{receipt}</p>;
  return (
    <form
      id={id}
      aria-label={ariaLabel}
      data-decision-reply
      className="flex min-w-0 flex-col pt-1"
      onSubmit={(e) => {
        e.preventDefault();
        void send();
      }}
    >
      <div className="flex min-w-0 items-end gap-1.5">
        <textarea
          ref={fieldRef}
          aria-label={ariaLabel}
          placeholder={t("assistant-decisionrow.reply_placeholder")}
          rows={1}
          enterKeyHint="send"
          value={draft}
          disabled={disabled}
          readOnly={busy || uncertain}
          onFocus={() => {
            setFocused(true);
            onFocus?.();
          }}
          onBlur={() => {
            ime.onBlur();
            setFocused(false);
          }}
          onChange={(e) => setDraft(e.target.value)}
          {...ime.handlers}
          onKeyDown={(e) => {
            if (ime.busy(e.nativeEvent)) return;
            if (e.key === "Escape") {
              e.preventDefault();
              e.stopPropagation();
              e.nativeEvent.stopPropagation();
              e.currentTarget.blur();
              return;
            }
            if (e.key === "Enter" && ((!e.shiftKey && !e.altKey) || e.metaKey || e.ctrlKey)) {
              e.preventDefault();
              void send();
            }
          }}
          className="min-h-8 max-h-28 min-w-0 flex-1 resize-none overflow-y-auto scroll-my-14 rounded-control border border-line bg-surface px-2.5 py-1.5 text-meta leading-5 text-ink placeholder:text-ink-3 focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50"
        />
        <Button
          tone={text ? "primary" : "secondary"}
          className="touch-hit shrink-0"
          busy={busy}
          disabled={!text || disabled || uncertain}
          type="submit"
        >
          {t("assistant-decisionrow.reply_send")}
        </Button>
      </div>
      <p role="status" className={busy ? "mt-1 text-label text-ink-2" : "sr-only"}>
        {busy ? t("assistant-decisionrow.reply_sending") : ""}
      </p>
      {error && <p role="alert" className="mt-1 text-label text-red [overflow-wrap:anywhere]">{error}</p>}
    </form>
  );
}
