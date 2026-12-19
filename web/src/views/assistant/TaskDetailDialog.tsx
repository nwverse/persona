// Task detail drill-down (#33451, usage-contract.md §4): one task's attempts/runs with requested vs served evidence,
// request samples and decision/rework events. It is a Dialog with the same 760px/phone-sheet behavior as
// ProjectDialog. Missing evidence stays null and is labelled unknown; this view never matches records itself.
import { useCallback, useEffect, useState } from "react";
import { t } from "../../i18n";
import { isAbort } from "../../lib/api";
import { formatTokens, USAGE_COLOR, type UsageKind } from "../../lib/tokens";
import {
  fetchTaskOutcomeDetail,
  type TaskAttempt,
  type TaskDetailResponse,
  type TaskOutcomeEvent,
  type TaskRequestEvidence,
  type OutcomeTask,
} from "../../lib/dispatch-usage";
import {
  cacheHitText,
  costText,
  durationText,
  evidenceState,
  taskTypeLabel,
} from "../../lib/dispatch-usage-view";
import { Button, Dialog, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { EvidencePill } from "./TaskEvidencePill";

const KINDS: UsageKind[] = ["cache_read", "cache_write", "out", "in"];

function TokenStack({ tokens }: { tokens: { in?: number; out?: number; cache_read?: number; cache_write?: number } }) {
  const total = KINDS.reduce((s, k) => s + (tokens[k] ?? 0), 0);
  if (total <= 0) return <span className="text-label text-ink-3">{t("dispatch.detail.no_tokens")}</span>;
  return (
    <div className="flex min-w-0 items-center gap-2">
      <div className="flex h-1.5 min-w-[64px] flex-1 overflow-hidden rounded-full bg-inset">
        {KINDS.map((k) => {
          const v = tokens[k] ?? 0;
          if (!v) return null;
          return <span key={k} className="h-full" style={{ width: `${(v / total) * 100}%`, background: USAGE_COLOR[k] }} />;
        })}
      </div>
      <span className="shrink-0 text-label text-ink-2 tabular-nums">{formatTokens(total)}</span>
    </div>
  );
}

function MetaItem({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div className="min-w-0">
      <div className="text-submeta text-ink-3">{label}</div>
      <div className="mt-0.5 truncate text-meta text-ink">{value}</div>
    </div>
  );
}

function RequestedServed({ attempt }: { attempt: TaskAttempt }) {
  const req = attempt.requested?.model;
  const served = attempt.served?.model;
  const state = evidenceState({
    requestedModel: req ?? null,
    requestedEffort: attempt.requested?.effort ?? null,
    servedModel: served ?? null,
    servedEffort: attempt.served?.effort ?? null,
    evidence: attempt.served?.evidence ?? null,
  });
  return (
    <div className="mt-2 grid gap-1.5 rounded-control bg-inset p-2.5 sm:grid-cols-[1fr_auto_1fr] sm:items-center">
      <div className="min-w-0">
        <div className="text-submeta text-ink-3">{t("dispatch.detail.requested")}</div>
        <div className="truncate font-mono text-label text-ink" title={req ?? ""}>
          {req ? `${req}${attempt.requested?.effort ? ` · ${attempt.requested.effort}` : ""}` : t("dispatch.detail.unknown_model")}
        </div>
      </div>
      <Icon name="chevronRight" size={14} className="hidden text-ink-3 sm:block" />
      <div className="min-w-0">
        <div className="text-submeta text-ink-3">{t("dispatch.detail.served")}</div>
        <div className="flex items-center gap-1.5">
          <span className="truncate font-mono text-label text-ink" title={served ?? ""}>
            {served ? `${served}${attempt.served?.effort ? ` · ${attempt.served.effort}` : ""}` : t("dispatch.detail.no_receipt")}
          </span>
          <EvidencePill state={state} />
        </div>
      </div>
    </div>
  );
}

function AttemptCard({ attempt }: { attempt: TaskAttempt }) {
  const ordinalLabel = attempt.ordinal !== null ? String(attempt.ordinal + 1) : attempt.attemptId;
  const machineLabel = attempt.machineName || attempt.machineId;
  return (
    <article className="rounded-card border border-line p-3" data-attempt={attempt.attemptId}>
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span className="text-meta font-medium text-ink">
          {t("dispatch.detail.attempt", { id: ordinalLabel })}
        </span>
        {attempt.phase && <span className="text-submeta text-ink-3">{attempt.phase}</span>}
        {machineLabel && (
          <span className="inline-flex items-center gap-1 text-submeta text-ink-3">
            <Icon name="machine" size={12} />
            {machineLabel}
          </span>
        )}
        {attempt.startedAt && (
          <span className="ml-auto text-submeta text-ink-3 tabular-nums">{attempt.startedAt}</span>
        )}
      </div>
      <RequestedServed attempt={attempt} />
      <div className="mt-2"><TokenStack tokens={attempt.tokens} /></div>
      {attempt.upgradeFrom || attempt.upgradeTo ? (
        <div className="mt-1.5 text-label text-ink-2">
          {t("dispatch.detail.upgrade")}: <span className="font-mono">{attempt.upgradeFrom ?? "?"}</span>
          <Icon name="chevronRight" size={11} className="mx-1 inline text-ink-3" />
          <span className="font-mono">{attempt.upgradeTo ?? "?"}</span>
        </div>
      ) : null}
    </article>
  );
}

function RequestRow({ r }: { r: TaskRequestEvidence }) {
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line py-1.5 last:border-0" data-request={r.requestId}>
      <span className="min-w-0 flex-1 truncate font-mono text-label text-ink-2" title={r.requestId}>{r.requestId}</span>
      <span className="text-submeta text-ink-3">{r.startedAt ?? ""}</span>
      <span className="text-label text-ink-2 tabular-nums">{formatTokens((r.tokens.in ?? 0) + (r.tokens.out ?? 0) + (r.tokens.cache_read ?? 0) + (r.tokens.cache_write ?? 0))}</span>
      {r.servedModel ? (
        <span className="max-w-[180px] truncate font-mono text-submeta text-ink-2" title={r.servedModel}>{r.servedModel}</span>
      ) : (
        <span className="text-submeta text-ink-3">{t("dispatch.detail.no_receipt")}</span>
      )}
    </div>
  );
}

const EVENT_LABEL: Record<string, string> = {
  quality_rework: "dispatch.event.quality_rework",
  retry: "dispatch.event.retry",
  upgrade: "dispatch.event.upgrade",
  handoff: "dispatch.event.handoff",
  acceptance: "dispatch.event.acceptance",
  decision: "dispatch.event.decision",
};

function EventRow({ e }: { e: TaskOutcomeEvent }) {
  const labelKey = EVENT_LABEL[e.kind];
  return (
    <li className="flex items-start gap-2 py-1 text-meta">
      <Icon name="clock" size={13} className="mt-0.5 shrink-0 text-ink-3" />
      <div className="min-w-0">
        <span className="text-ink">{labelKey ? t(labelKey) : e.kind}</span>
        {e.at && <span className="ml-2 text-submeta text-ink-3 tabular-nums">{e.at}</span>}
      </div>
    </li>
  );
}

export function TaskDetailBody({ todoId, days, cutoffAt }: { todoId: string; days: number; cutoffAt?: string | null }) {
  const [detail, setDetail] = useState<TaskDetailResponse | null>(null);
  const [failed, setFailed] = useState(false);
  const [tick, setTick] = useState(0);
  useEffect(() => {
    const c = new AbortController();
    setFailed(false);
    fetchTaskOutcomeDetail(todoId, { days: days as 1 | 3 | 7, cutoffAt: cutoffAt ?? undefined, signal: c.signal })
      .then((d) => { if (!c.signal.aborted) setDetail(d); })
      .catch((e) => { if (!isAbort(e)) setFailed(true); });
    return () => c.abort();
  }, [todoId, days, cutoffAt, tick]);

  const retry = useCallback(() => setTick((n) => n + 1), []);
  if (failed) {
    return (
      <div className="flex flex-col items-center gap-2 py-8 text-ink-3">
        <span className="text-meta">{t("dispatch.detail.load_failed")}</span>
        <Button size="sm" tone="quiet" icon="retry" onClick={retry}>{t("tokencalendar.retry")}</Button>
      </div>
    );
  }
  if (!detail) return <div className="py-10"><Loading /></div>;
  const task: OutcomeTask | null = detail.task;
  return (
    <div className="px-4 pb-5" data-task-detail={todoId}>
      {task && (
        <div className="tu-dhead">
          <div className="flex flex-wrap gap-x-5 gap-y-2">
            <MetaItem label={t("dispatch.detail.task_type")} value={taskTypeLabel(task.taskType)} />
            <MetaItem label={t("dispatch.detail.project")} value={task.projectName ?? task.projectKey ?? t("dispatch.tasks.unknown")} />
            <MetaItem label={t("dispatch.detail.duration")} value={durationText(task.durationSeconds)} />
            <MetaItem label={t("dispatch.detail.cache_hit")} value={cacheHitText(task)} />
            <MetaItem label={t("dispatch.detail.cost")} value={costText(task)} />
          </div>
          <div className="mt-2"><TokenStack tokens={task.tokens} /></div>
        </div>
      )}

      <section className="tu-dsec">
        <h2>{t("dispatch.detail.runs_title", { count: detail.attempts.length })}</h2>
        <p className="mb-2 text-submeta text-ink-3" data-dispatch-advice-note>
          {t("dispatch.detail.advice_unavailable")}
        </p>
        {detail.attempts.length ? (
          <div className="flex flex-col gap-2">{detail.attempts.map((a) => <AttemptCard key={a.attemptId} attempt={a} />)}</div>
        ) : (
          <p className="text-meta text-ink-3">{t("dispatch.detail.no_attempts")}</p>
        )}
      </section>

      <section className="tu-dsec">
        <h2>{t("dispatch.detail.requests_title", { count: detail.requests.length })}</h2>
        {detail.requests.length ? (
          <div data-request-list>{detail.requests.map((r) => <RequestRow key={r.requestId} r={r} />)}</div>
        ) : (
          <p className="text-meta text-ink-3">{t("dispatch.detail.no_requests")}</p>
        )}
      </section>

      <section className="tu-dsec">
        <h2>{t("dispatch.detail.events_title", { count: detail.events.length })}</h2>
        {detail.events.length ? (
          <ul>{detail.events.map((e, i) => <EventRow key={`${e.at ?? ""}-${i}`} e={e} />)}</ul>
        ) : (
          <p className="text-meta text-ink-3">{t("dispatch.detail.no_events")}</p>
        )}
      </section>
    </div>
  );
}

export function TaskDetailDialog({
  taskId,
  title,
  days,
  cutoffAt,
  onClose,
}: {
  taskId: string | null;
  title?: string;
  days: number;
  cutoffAt?: string | null;
  onClose: () => void;
}) {
  return (
    <Dialog open={!!taskId} onClose={onClose} width={760} closeOnBack title={title ?? t("dispatch.detail.title")}>
      {taskId && <TaskDetailBody todoId={taskId} days={days} cutoffAt={cutoffAt} />}
    </Dialog>
  );
}
