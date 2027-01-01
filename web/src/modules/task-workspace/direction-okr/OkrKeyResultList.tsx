// Lightweight key result list. The collapsed row shows title, optional scale and optional status badge only.
// Expanding reveals exactly three zones: acceptance criteria, progress notes (newest first, paginated) and
// linked tasks resolved live. No reason/gap/next/evidence/commit/metric bindings exist in the new contract.
import { useState } from "react";
import { t } from "../../../i18n";
import { Button } from "../../../ui/atoms";
import { DisclosureBody, DisclosureHeader } from "../../../ui/DisclosureSection";
import { When } from "../../../ui/When";
import type { OkrKeyResult, OkrKRStatus } from "../api";
import type { TaskSummary } from "../../../features/tasks";
import { OkrLinkedTasks } from "./OkrLinkedTasks";
import type { OkrNotePageState } from "./okr-model";

export interface OkrKeyResultListProps {
  keyResults: readonly OkrKeyResult[];
  notesByKr: Readonly<Record<string, OkrNotePageState>>;
  onLoadNotes: (krId: string) => void;
  manager?: string;
  owner: string;
  refreshTick: number;
  taskById?: ReadonlyMap<string, TaskSummary>;
  onSelectTask?: (id: string, manager?: string) => void;
}

export function okrKRStatusLabel(status: OkrKRStatus): string {
  switch (status) {
    case "met":
      return t("task-workspace.okr_kr_status_met");
    case "partial":
      return t("task-workspace.okr_kr_status_partial");
    case "not_met":
      return t("task-workspace.okr_kr_status_not_met");
    case "paused":
      return t("task-workspace.okr_kr_status_paused");
  }
}

export function okrKRStatusTone(status: OkrKRStatus): "green" | "accent" | "danger" | "muted" {
  switch (status) {
    case "met":
      return "green";
    case "partial":
      return "accent";
    case "not_met":
      return "danger";
    case "paused":
      return "muted";
  }
}

function KeyResultRow({
  result,
  notesState,
  onLoadNotes,
  manager,
  owner,
  refreshTick,
  taskById,
  onSelectTask,
}: Omit<OkrKeyResultListProps, "keyResults" | "notesByKr"> & {
  result: OkrKeyResult;
  notesState: OkrNotePageState;
}) {
  const [open, setOpen] = useState(false);
  const bodyId = `okr-kr-body-${result.id}`;

  return (
    <article
      className="flex min-w-0 flex-col gap-1.5 rounded-card border border-line bg-surface p-3"
      data-testid={`tw-okr-kr-${result.id}`}
      data-status={result.status ?? "unspecified"}
    >
      <DisclosureHeader
        open={open}
        onToggle={() => setOpen((value) => !value)}
        controls={bodyId}
        testId={`tw-okr-kr-toggle-${result.id}`}
        className="flex w-full min-w-0 items-center gap-2 text-left"
      >
        {result.status && (
          <span className="tw-okr-pill shrink-0" data-tone={okrKRStatusTone(result.status)}>
            {okrKRStatusLabel(result.status)}
          </span>
        )}
        {result.scale && (
          <span className="tw-okr-pill shrink-0" data-tone="muted" data-testid={`tw-okr-kr-scale-${result.id}`}>
            {result.scale}
          </span>
        )}
        <span className="min-w-0 flex-1 whitespace-pre-wrap break-words text-card-title font-semibold text-ink">
          {result.title}
        </span>
      </DisclosureHeader>

      <DisclosureBody open={open} id={bodyId} lazy>
        <div className="flex min-w-0 flex-col gap-3 pt-2" data-testid={`tw-okr-kr-detail-${result.id}`}>
          {/* Zone 1: acceptance criteria */}
          <section className="flex min-w-0 flex-col gap-1" data-testid={`tw-okr-kr-criteria-${result.id}`}>
            <h4 className="text-submeta font-semibold uppercase tracking-wide text-ink-3">
              {t("task-workspace.okr_kr_criteria_label")}
            </h4>
            {result.criteria.length > 0 ? (
              <ul className="flex min-w-0 list-disc flex-col gap-1 pl-4">
                {result.criteria.map((criterion, index) => (
                  <li key={`criterion-${index}`} className="whitespace-pre-wrap break-words text-meta text-ink-2">
                    {criterion}
                  </li>
                ))}
              </ul>
            ) : (
              <p className="text-submeta text-ink-3">{t("task-workspace.okr_kr_criteria_empty")}</p>
            )}
          </section>

          {/* Zone 2: progress notes, newest first */}
          <section className="flex min-w-0 flex-col gap-1" data-testid={`tw-okr-kr-notes-${result.id}`}>
            <h4 className="text-submeta font-semibold uppercase tracking-wide text-ink-3">
              {t("task-workspace.okr_kr_notes_label")}
            </h4>
            {notesState.items.length > 0 ? (
              <ul className="flex min-w-0 flex-col gap-2">
                {notesState.items.map((note) => (
                  <li
                    key={note.id}
                    className="flex min-w-0 flex-col gap-0.5 rounded-chip bg-inset px-2 py-1.5"
                    data-testid={`tw-okr-kr-note-${note.id}`}
                  >
                    <p className="whitespace-pre-wrap break-words text-meta text-ink-2">{note.text}</p>
                    {note.at && (
                      <span className="text-submeta text-ink-3">
                        <When at={note.at} />
                      </span>
                    )}
                  </li>
                ))}
              </ul>
            ) : (
              <p className="text-submeta text-ink-3">{t("task-workspace.okr_kr_notes_empty")}</p>
            )}
            {!notesState.exhausted && notesState.items.length > 0 && (
              <Button
                tone="quiet"
                size="sm"
                testId={`tw-okr-kr-notes-loadmore-${result.id}`}
                disabled={notesState.loading}
                onClick={() => onLoadNotes(result.id)}
              >
                {notesState.loading
                  ? t("task-workspace.okr_loading_more")
                  : t("task-workspace.okr_load_more")}
              </Button>
            )}
          </section>

          {/* Zone 3: linked tasks, resolved live */}
          <section className="flex min-w-0 flex-col gap-1" data-testid={`tw-okr-kr-tasks-${result.id}`}>
            <h4 className="text-submeta font-semibold uppercase tracking-wide text-ink-3">
              {t("task-workspace.okr_kr_tasks_label")}
            </h4>
            <OkrLinkedTasks
              taskIds={result.linked_task_ids}
              manager={manager}
              owner={owner}
              refreshTick={refreshTick}
              knownTasks={taskById}
              onSelectTask={onSelectTask}
            />
          </section>
        </div>
      </DisclosureBody>
    </article>
  );
}

export function OkrKeyResultList({
  keyResults,
  notesByKr,
  onLoadNotes,
  manager,
  owner,
  refreshTick,
  taskById,
  onSelectTask,
}: OkrKeyResultListProps) {
  return (
    <div className="flex min-w-0 flex-col gap-2.5" data-testid="tw-okr-kr-list">
      <h3 className="text-card-title font-semibold text-ink">{t("task-workspace.okr_kr_list_label")}</h3>
      {keyResults.length === 0 ? (
        <p className="text-submeta text-ink-3" data-testid="tw-okr-kr-empty">
          {t("task-workspace.okr_kr_empty")}
        </p>
      ) : (
        keyResults.map((result) => (
          <KeyResultRow
            key={result.id}
            result={result}
            notesState={
              notesByKr[result.id] ?? {
                items: [],
                loading: false,
                exhausted: true,
              }
            }
            onLoadNotes={onLoadNotes}
            manager={manager}
            owner={owner}
            refreshTick={refreshTick}
            taskById={taskById}
            onSelectTask={onSelectTask}
          />
        ))
      )}
    </div>
  );
}
