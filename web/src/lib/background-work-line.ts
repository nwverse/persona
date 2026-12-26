// What runs in the background, in one line, for rows and panels that load on demand.
// Kept apart so that the first screen, which reads only the other file, does not carry it.
import { t } from "../i18n";
import { workflowCounts } from "./workflow-reads";
import type { BackgroundWork } from "./background-work";

/** Same phase and done/started count as the Agent's running footer; other work stays explicit. */
export function backgroundWorkLine(work: BackgroundWork | undefined): string | undefined {
  if (!work) return undefined;
  const parts: string[] = [];
  if (work.workflows) {
    parts.push([t("chat-runningstatusbar.background_workflow"), work.workflow?.phase, work.workflow ? workflowCounts(work.workflow) : undefined,
      work.workflows > 1 ? t("chat-runningstatusbar.more_workflows", { count: work.workflows - 1 }) : undefined].filter(Boolean).join(" · "));
  }
  if (work.tasks) parts.push(t("assistant-tasks.background_tasks_running", { count: work.tasks }));
  if (work.subagents) parts.push(t("assistant-tasks.subagents_count_running", { count: work.subagents }));
  return parts.join(" · ") || t("assistant-tasks.background_running");
}
