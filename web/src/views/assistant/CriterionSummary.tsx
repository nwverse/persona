import { useId, useState } from "react";
import { TaskGoal } from "./TaskGoal";
import TaskDeliverables from "./TaskDeliverables";
import { formatDate, t } from "../../i18n";
import { checkCount, checklist } from "../../lib/supervision-more";
import type { Todo } from "../../lib/todos";
import { taskStoryCriterionConfidence } from "../../lib/task-story";
import { Button, Collapse, cx } from "../../ui/atoms";
import { DisclosureChevron } from "../../ui/Disclosure";
import { todoWithDetail, useTodoDetail } from "../../features/tasks/todo-reads";

export function CriterionSummary({ todo: row, defaultCollapsed = false }: { todo: Todo; defaultCollapsed?: boolean }) {
  const detail = useTodoDetail(row.id, row.manager, row.card_version);
  const todo = todoWithDetail(row, detail);
  const listId = useId();
  const scopeKey = `${row.manager ?? ""}:${row.id}:${defaultCollapsed ? "1" : "0"}`;
  const [toggled, setToggled] = useState<{ scope: string; open: boolean }>();
  const open = toggled?.scope === scopeKey ? toggled.open : !defaultCollapsed;
  const toggleExpanded = () => setToggled({ scope: scopeKey, open: !open });
  const feedback = row.notes === undefined && detail.error != null && <div role="alert" className="flex items-center gap-2 text-meta text-ink-2">
    {t("todos.detail_load_failed")}
    <Button size="sm" icon="retry" onClick={detail.retry}>{t("todos.retry")}</Button>
  </div>;
  const list = checklist(todo.supervision);
  if (todo.goal_review || !list.length) return <>{feedback}<TaskGoal todo={todo} /><TaskDeliverables todo={todo} /></>;
  const items = list.map((c) => {
    const confidence = taskStoryCriterionConfidence(c);
    const reported = c.mark === "met" && c.by?.trim().startsWith("agent:") === true && confidence !== "verified";
    return <li key={c.criterion} data-story-confidence={confidence} className="flex w-full items-baseline gap-2 py-2 text-left">
      <span className={cx("shrink-0", reported ? "text-orange" : c.mark === "met" ? "text-green" : c.mark === "stale" ? "text-orange" : c.mark === "missing" ? "text-red" : "text-ink-3")}>{reported ? t("task-story.criterion_reported_met") : t(`criterion-review.acceptance_${c.mark}`)}</span>
      <span className="min-w-0 [overflow-wrap:anywhere]">{c.criterion}
        {c.mark === "met" && c.by?.trim() === "user" && <span className="mt-1 flex flex-wrap gap-x-1 text-submeta text-ink-3">{t("criterion-review.acceptance_owner_passed")}{c.at && <> · <time dateTime={c.at}>{formatDate(c.at, {month:"short",day:"numeric",hour:"2-digit",minute:"2-digit"})}</time></>}</span>}
        {c.return_reason && <span className="mt-1 block text-submeta text-ink-2">{t("criterion-review.acceptance_return_reason", { reason: c.return_reason })}</span>}
      </span>
    </li>;
  });
  if (defaultCollapsed) {
    return <section
      data-criterion-summary
      data-criterion-collapsed={!open || undefined}
      className="mt-1.5 rounded-control bg-inset text-meta shadow-hairline [[data-assistant-tray=needs]_&]:rounded-none [[data-assistant-tray=needs]_&]:border-t [[data-assistant-tray=needs]_&]:border-line [[data-assistant-tray=needs]_&]:bg-transparent [[data-assistant-tray=needs]_&]:shadow-none"
    >
      {feedback && <div className="px-3 pt-2">{feedback}</div>}
      <button
        type="button"
        data-criterion-summary-toggle
        aria-expanded={open}
        aria-controls={listId}
        onClick={toggleExpanded}
        className="touch-hit flex min-h-10 w-full min-w-0 items-center gap-2 rounded-control px-3 py-1.5 text-left transition-colors hover:bg-hover"
      >
        <DisclosureChevron open={open} className="shrink-0 text-ink-3" />
        <span className="min-w-0 flex-1 truncate">
          <strong className="font-medium text-ink">{t("assistant-tasks.review_title")}</strong>
          <span className="text-ink-2">{t("assistant-decisionrow.separator")}{t("todos.acceptance_progress", { count: checkCount(todo.supervision) })}</span>
        </span>
      </button>
      <div className="px-3 pb-2 empty:hidden">
        <TaskDeliverables todo={todo} />
      </div>
      <Collapse open={open} lazy>
        <ul id={listId} className="divide-y divide-line border-t border-line px-3">
          {items}
        </ul>
      </Collapse>
    </section>;
  }
  return <section data-criterion-summary className="mt-3 rounded-control bg-inset p-3 text-meta [[data-assistant-tray=needs]_&]:rounded-none [[data-assistant-tray=needs]_&]:border-t [[data-assistant-tray=needs]_&]:border-line [[data-assistant-tray=needs]_&]:bg-transparent">
    {feedback}
    <div className="flex flex-wrap items-center gap-2"><strong>{t("assistant-tasks.review_title")}</strong><span>{t("todos.acceptance_progress", { count: checkCount(todo.supervision) })}</span></div>
    <TaskDeliverables todo={todo} />
    <ul className="mt-2 divide-y divide-line">
      {items}
    </ul>
  </section>;
}
