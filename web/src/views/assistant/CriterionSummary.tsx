import { TaskGoal } from "./TaskGoal";
import TaskDeliverables from "./TaskDeliverables";
import { useState } from "react";
import { formatDate, t } from "../../i18n";
import { openTask } from "../../lib/handoff";
import { checkCount, checklist } from "../../lib/supervision";
import type { Todo } from "../../lib/todos";
import { cx } from "../../ui/atoms";
import { CriterionReviewActions } from "./CriterionReviewActions";

export function CriterionSummary({ todo }: { todo: Todo }) {
  const list = checklist(todo.supervision);
  const [selected, setSelected] = useState("");
  if (todo.goal_review || !list.length) return <><TaskGoal todo={todo} /><TaskDeliverables todo={todo} /></>;
  const current = list.find((c) => c.criterion === selected) ?? list[0];
  return <section data-criterion-summary className="mt-3 rounded-control bg-inset p-3 text-meta">
    <div className="flex flex-wrap items-center gap-2"><strong>{t("assistant-tasks.review_title")}</strong><span>{t("todos.acceptance_progress", { count: checkCount(todo.supervision) })}</span></div>
    <TaskDeliverables todo={todo} />
    <ul className="mt-2 divide-y divide-line">
      {list.map((c) => <li key={c.criterion}><button type="button" aria-pressed={current.criterion === c.criterion} onClick={() => setSelected(c.criterion)} className="touch-hit flex w-full items-baseline gap-2 py-1.5 pointer-coarse:min-h-11 text-left hover:bg-hover aria-pressed:bg-hover">
        <span className={cx("shrink-0", c.mark === "met" ? "text-green" : c.mark === "stale" ? "text-orange" : c.mark === "missing" ? "text-red" : "text-ink-3")}>{t(`criterion-review.acceptance_${c.mark}`)}</span>
        <span className="min-w-0 [overflow-wrap:anywhere]">{c.criterion}
          {c.mark === "met" && c.by?.trim() === "user" && <span className="mt-1 flex flex-wrap gap-x-1 text-submeta text-ink-3">{t("criterion-review.acceptance_owner_passed")}{c.at && <> · <time dateTime={c.at}>{formatDate(c.at, {month:"short",day:"numeric",hour:"2-digit",minute:"2-digit"})}</time></>}</span>}
        </span>
      </button></li>)}
    </ul>
    {current.return_reason && <p className="mt-2 text-label text-ink-2">{t("criterion-review.acceptance_return_reason", { reason: current.return_reason })}</p>}
    <div role="group" aria-label={current.criterion}><CriterionReviewActions todo={todo} entry={current} compact /></div>
    <button type="button" onClick={() => openTask(todo.id)} className="touch-hit mt-2 text-accent">{t("criterion-review.acceptance_open_detail")}</button>
  </section>;
}
