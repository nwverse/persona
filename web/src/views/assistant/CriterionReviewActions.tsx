import { useRef, useState } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, enc, errorText } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { apiOp } from "../../lib/ops";
import { hubHas, putTodo, refreshTodos, useStore } from "../../lib/store";
import type { ChecklistEntry } from "../../lib/supervision";
import type { Todo } from "../../lib/todos";
import { Button, Dialog, toast } from "../../ui/atoms";

/** One revision-bound owner action, shared by task details and the compact conversation card. */
export function CriterionReviewActions({ todo, entry, compact = false }: { todo: Todo; entry: ChecklistEntry; compact?: boolean }) {
  const [busy, setBusy] = useState(false);
  const admitted = useRef(false);
  const [target, setTarget] = useState<{ criterion: string; revision: string }>();
  const [reason, setReason] = useState("");
  const [changed, setChanged] = useState(false);
  const supported = useStore((s) => hubHas(s.features, "todo_criterion_review"));
  const review = entry.review;
  if (!supported || !review || !review.actions.length) return null;
  async function submit(action: "pass" | "return", selected: { criterion: string; revision: string }) {
    if (admitted.current || action === "return" && !reason.trim()) return;
    admitted.current = true;
    setBusy(true);
    const owner = credentialOwner();
    try {
      const result = await apiOp<{ todo: Todo; delivery: "none" | "sent" | "failed" }>(`/todos/${enc(todo.id)}/criteria/review`, {
        method: "POST", headers: todo.manager ? { [MANAGER_HEADER]: todo.manager } : undefined,
        body: JSON.stringify({ ...selected, action, ...(action === "return" ? { reason: reason.trim() } : {}) }),
      });
      if (credentialOwner() !== owner) return;
      putTodo({ ...result.todo, manager: todo.manager });
      setTarget(undefined);
      setReason("");
      toast(t(result.delivery === "failed" ? "criterion-review.acceptance_delivery_failed" : action === "return" ? "criterion-review.acceptance_returned" : "criterion-review.acceptance_passed"), result.delivery === "failed" ? "error" : "ok");
    } catch (error) {
      if (credentialOwner() !== owner) return;
      const conflict = error instanceof ApiError && error.status === 409;
      if (conflict) { setChanged(true); void refreshTodos(); }
      toast(conflict ? t("criterion-review.acceptance_changed") : t("criterion-review.acceptance_failed", { error: errorText(error) }), "error");
    } finally { admitted.current = false; setBusy(false); }
  }
  return <>
    <div className={compact ? "flex shrink-0 flex-wrap items-center gap-1" : "mt-2 flex flex-wrap gap-2"} data-criterion-actions={entry.criterion}>
      {review.actions.includes("pass") && !(entry.mark === "met" && entry.by?.trim() === "user") && <Button size="sm" tone="secondary" className="touch-hit font-normal!" aria-label={t("criterion-review.acceptance_pass_item")} disabled={busy} busy={busy && !target} onClick={() => void submit("pass", { criterion: entry.criterion, revision: review.revision })}>{t(compact ? "assistant-brief.accept" : "criterion-review.acceptance_pass_item")}</Button>}
      {review.actions.includes("return") && <Button size="sm" tone={entry.mark === "met" && entry.by?.trim() === "user" ? "quiet" : "secondary"} className="touch-hit font-normal!" aria-label={t("criterion-review.acceptance_return_item")} disabled={busy} onClick={() => { setChanged(false); setTarget({ criterion: entry.criterion, revision: review.revision }); }}>{t(compact ? "criterion-review.acceptance_return_short" : "criterion-review.acceptance_return_item")}</Button>}
    </div>
    <Dialog open={!!target} onClose={() => { if (!busy) setTarget(undefined); }} title={t("criterion-review.acceptance_return_title")} footer={<>
      <Button disabled={busy} onClick={() => setTarget(undefined)}>{t("common.cancel")}</Button>
      <Button tone="accent" busy={busy} disabled={!reason.trim() || changed} onClick={() => { if (target) void submit("return", target); }}>{t("criterion-review.acceptance_return_item")}</Button>
    </>}>
      <p className="text-body text-ink">{target?.criterion}</p>
      <p className="mt-2 text-meta text-ink-2">{t("criterion-review.acceptance_return_scope")}</p>
      <label className="mt-3 block text-meta text-ink-2">{t("criterion-review.acceptance_reason")}
        <textarea value={reason} onChange={(e) => setReason(e.target.value)} disabled={busy} maxLength={1000} className="mt-2 min-h-24 w-full rounded-control border border-line bg-field p-3 text-body text-ink" />
      </label>
      {changed && <p role="alert" className="mt-2 text-meta text-orange">{t("criterion-review.acceptance_changed")}</p>}
    </Dialog>
  </>;
}
