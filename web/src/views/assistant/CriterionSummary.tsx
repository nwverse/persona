import { useState } from "react";
import { t } from "../../i18n";
import { openTask } from "../../lib/handoff";
import { checkCount, checklist } from "../../lib/supervision";
import type { Todo } from "../../lib/todos";
import { cx } from "../../ui/atoms";
import { CriterionReviewActions } from "./CriterionReviewActions";

export function CriterionSummary({ todo }: { todo: Todo }) {
  const list = checklist(todo.supervision);
  const [selected, setSelected] = useState("");
  if (!list.length) return null;
  const current = list.find((c) => c.criterion === selected) ?? list[0];
  return <section data-criterion-summary className="mt-3 rounded-control bg-inset p-3 text-meta">
    <div className="flex flex-wrap items-center gap-2"><strong>{t("assistant-tasks.review_title")}</strong><span>{t("todos.acceptance_progress", { count: checkCount(todo.supervision) })}</span></div>
    <ul className="mt-2 flex flex-col gap-1">
      {list.map((c) => <li key={c.criterion}><button type="button" aria-pressed={current.criterion === c.criterion} onClick={() => setSelected(c.criterion)} className="touch-hit flex w-full items-start justify-between gap-2 rounded-control px-2 py-1 text-left hover:bg-hover">
        <span className="min-w-0 [overflow-wrap:anywhere]">{c.criterion}</span><span className={cx("shrink-0", c.mark === "met" ? "text-green" : c.mark === "stale" ? "text-orange" : c.mark === "missing" ? "text-red" : "text-ink-3")}>{t(`criterion-review.acceptance_${c.mark}`)}</span>
      </button></li>)}
    </ul>
    <p className="mt-2 text-label text-ink-2">{t("criterion-review.acceptance_current", { criterion: current.criterion })}</p>
    {current.return_reason && <p className="mt-2 text-label text-ink-2">{t("criterion-review.acceptance_return_reason", { reason: current.return_reason })}</p>}
    <CriterionReviewActions todo={todo} entry={current} />
    <button type="button" onClick={() => openTask(todo.id)} className="touch-hit mt-2 text-accent">{t("criterion-review.acceptance_open_detail")}</button>
  </section>;
}
