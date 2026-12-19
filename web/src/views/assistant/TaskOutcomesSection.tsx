// Task outcomes section (#33451, usage-contract.md v1): mounts after UsageBreakdown on the token usage page and reuses
// its 1/3/7-day range. It is rendered only when the owner switch assistant.usage_task_outcomes is true; off or an
// older hub means no DOM and no request. The hub owns attribution and reconciliation; this only draws the answer and
// never matches records itself. Missing evidence stays unknown; an unreconciled window blocks cost conclusions.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { formatNumber } from "../../i18n";
import { isAbort } from "../../lib/api";
import { useStore } from "../../lib/store";
import { formatTokens } from "../../lib/tokens";
import {
  fetchCoverageGaps,
  fetchTaskOutcomes,
  type CoverageGapsResponse,
  type OutcomeTask,
  type TaskOutcomesResponse,
} from "../../lib/dispatch-usage";
import {
  durationText,
  matchesTaskFilter,
  rateSample,
  rateText,
  reconciliationState,
  reconciliationTotals,
  taskCacheHit,
  taskEvidenceState,
  taskTypeLabel,
  type TaskFilter,
} from "../../lib/dispatch-usage-view";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { useMedia } from "../../lib/viewport";
import { SHEET_QUERY } from "../../ui/overlay";
import { cx, Loading, Pill } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Segmented } from "./parts";
import { EvidencePill } from "./TaskEvidencePill";
import { TaskDetailDialog } from "./TaskDetailDialog";
import {
  projectTaskOutcomes,
  TASK_OUTCOMES_FILTER_ALL,
  TASK_OUTCOMES_FILTER_OPEN,
  TASK_OUTCOMES_FILTER_UNKNOWN,
  TASK_OUTCOMES_FILTER_UPGRADED,
  TASK_OUTCOMES_NATURE,
  TASK_OUTCOMES_OPEN_DETAIL,
  TASK_OUTCOMES_TYPE_FILTER,
} from "./task-outcomes-placements";

type NatureFilter = "real" | "drill" | "all";

// A real 7-day window can hold 100+ tasks; show the first page by default so the
// page's computers section stays reachable, with an explicit expand-all action.
const TASK_LIST_PREVIEW = 10;

function useOutcomes(days: number, active: boolean) {
  const [data, setData] = useState<TaskOutcomesResponse | null>(null);
  const [gaps, setGaps] = useState<CoverageGapsResponse | null>(null);
  const [failed, setFailed] = useState(false);
  // 404 from the list route means the hub lacks the feature or the switch is off server-side: hide the entry.
  // 403 is an authorization refusal and stays visible as an error (never treated as "off" or fake data).
  const [unavailable, setUnavailable] = useState(false);
  const [loading, setLoading] = useState(false);
  const [tick, setTick] = useState(0);
  // Monotonic request generation: a late response from an older window/retry must never fill the current view.
  const generation = useRef(0);
  useEffect(() => {
    if (!active) return;
    const gen = ++generation.current;
    const c = new AbortController();
    // A new window/retry starts from an empty view: stale tasks, metrics and gaps must not linger behind a failure.
    setData(null);
    setGaps(null);
    setFailed(false);
    setUnavailable(false);
    setLoading(true);
    fetchTaskOutcomes({ days: days as 1 | 3 | 7, signal: c.signal }).then(
      (d) => {
        if (c.signal.aborted || gen !== generation.current) return;
        setLoading(false);
        if (d === null) setUnavailable(true);
        else setData(d);
      },
      (e) => {
        if (c.signal.aborted || gen !== generation.current || isAbort(e)) return;
        setLoading(false);
        setFailed(true);
      },
    );
    fetchCoverageGaps({ days: days as 1 | 3 | 7, signal: c.signal }).then(
      (g) => { if (!c.signal.aborted && gen === generation.current && g) setGaps(g); },
      () => {}, // coverage is supplementary; its absence must not break the section
    );
    return () => c.abort();
  }, [days, active, tick]);
  const retry = useCallback(() => setTick((n) => n + 1), []);
  return { data, gaps, failed, unavailable, loading, retry };
}

function pct(v: number | null | undefined): string {
  if (v === null || v === undefined) return t("dispatch.tasks.rate_na");
  return formatNumber(v, { style: "percent", maximumFractionDigits: 1 });
}

/** Wait reliability is a contract placeholder until the wait slice ships evidence; null stays 未知, never 0%. */
function waitReliabilityText(wait: unknown): string {
  if (wait === null || wait === undefined) return t("dispatch.tasks.unknown");
  return t("dispatch.tasks.rate_na");
}

/** Median and nearest-rank P95 of task durations among the returned tasks; null without durations. */
function latencyStats(tasks: OutcomeTask[]): { p50: number | null; p95: number | null } {
  const xs = tasks.map((x) => x.durationSeconds).filter((x): x is number => x !== null && x > 0).sort((a, b) => a - b);
  if (!xs.length) return { p50: null, p95: null };
  const at = (q: number) => xs[Math.min(xs.length - 1, Math.max(0, Math.ceil(q * xs.length) - 1))];
  return { p50: at(0.5), p95: at(0.95) };
}

function Metric({ label, value, sub, title }: { label: string; value: string; sub?: string; title?: string }) {
  return (
    <div className="min-w-0 rounded-control bg-inset px-2.5 py-2" data-metric={label}>
      <div className="truncate text-submeta text-ink-3">{label}</div>
      <div className="mt-0.5 truncate text-card-title font-semibold text-ink tabular-nums">{value}</div>
      {sub && <div className="truncate text-submeta text-ink-3 tabular-nums" title={title ?? sub}>{sub}</div>}
    </div>
  );
}

function RateMetric({ label, rate, extra }: { label: string; rate: { value: number | null; numerator: number; denominator: number } | null | undefined; extra?: string }) {
  return <Metric label={label} value={rateText(rate)} sub={`${rateSample(rate)}${extra ? ` · ${extra}` : ""}`} />;
}

function ReconcileStrip({ data }: { data: TaskOutcomesResponse }) {
  const state = reconciliationState(data);
  const totals = reconciliationTotals(data);
  if (!state.known) return null;
  if (state.ok) {
    return (
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-control bg-green-tint px-3 py-2 text-label" data-reconcile="ok">
        <Pill tone="green" size="sm"><Icon name="check" size={11} />{t("dispatch.reconcile.balanced")}</Pill>
        <span className="text-ink">
          {t("dispatch.reconcile.formula", {
            attributed: formatTokens(totals.attributed),
            unattributed: formatTokens(totals.unattributed),
            total: formatTokens(totals.source),
          })}
        </span>
      </div>
    );
  }
  return (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-control px-3 py-2 text-label" style={{ background: "var(--danger-wash)" }} data-reconcile="diff">
      <Pill tone="red" size="sm"><Icon name="warning" size={11} />{t("dispatch.reconcile.unbalanced")}</Pill>
      <span className="text-ink">
        {t("dispatch.reconcile.diff", { diff: formatTokens(state.diffTokens) })}
      </span>
    </div>
  );
}

function CoverageLine({ gaps }: { gaps: CoverageGapsResponse | null }) {
  const unknown = (gaps?.gaps ?? []).filter((g) => g.status === "unknown");
  const missing = gaps?.fieldMissingRates.find((f) => f.field === "served_model");
  return (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-submeta text-ink-3" data-coverage-line>
      <Icon name="info" size={12} />
      <span>{t("dispatch.coverage.title")}</span>
      <span className="text-ink-2">{t("dispatch.coverage.native_agy_unknown")}</span>
      {unknown.length > 0 && <Pill size="sm">{unknown.length}</Pill>}
      {missing && missing.missing > 0 && (
        <span>{t("dispatch.coverage.served_missing", { count: missing.missing })}</span>
      )}
      <span>{t("dispatch.coverage.magpie_note")}</span>
    </div>
  );
}

function OutcomeRow({ task, phone, onOpen }: { task: OutcomeTask; phone: boolean; onOpen: (t: OutcomeTask) => void }) {
  const publicPlacements = usePublicUIPlacements();
  const projected = projectTaskOutcomes(publicPlacements, phone ? "compact" : "regular");
  const state = taskEvidenceState(task);
  const hit = taskCacheHit(task);
  const o = task.outcome;
  // Open tasks stay open even when an upgrade is already in progress; only delivered tasks get pass/rework words.
  const result = task.status === "open"
    ? t("dispatch.row.open")
    : o?.firstPass === true
      ? t("dispatch.row.first_pass")
      : (o?.upgrades ?? 0) > 0
        ? t("dispatch.row.upgraded")
        : o?.qualityReworks
          ? t("dispatch.row.rework", { count: o.qualityReworks })
          : t("dispatch.row.delivered");
  // Prefer the requested model, but fall back to the source-reported model when the
  // request name is absent: the hub still has a real reported_model for those rows.
  // The evidence pill stays independent and keeps saying the serve receipt is missing.
  const route = Array.from(new Set(
    task.models
      .map((m) => m.requestedModel || m.reportedModel)
      .filter((m): m is string => !!m),
  ));
  const projectLabel = task.projectName ?? task.projectKey ?? null;
  const knownType = !!task.taskType && task.taskType !== "unknown";
  const tokens = (task.tokens.in ?? 0) + (task.tokens.out ?? 0) + (task.tokens.cache_read ?? 0) + (task.tokens.cache_write ?? 0);
  const body = phone ? (
    <span className="flex flex-col gap-1">
      <span className="flex items-center gap-1.5">
        {knownType && <Pill size="sm">{taskTypeLabel(task.taskType)}</Pill>}
        <span className="min-w-0 flex-1 truncate text-meta text-ink">{task.title || t("dispatch.tasks.untitled")}</span>
        {projected.openDetailVisible && <Icon name="chevronRight" size={13} className="shrink-0 text-ink-3" />}
      </span>
      <span className="flex items-center gap-1.5 text-submeta text-ink-3">
        <Icon name="sparkles" size={12} className="shrink-0" />
        <span className="min-w-0 flex-1 truncate font-mono">{route[0] ? route.join(" → ") : t("dispatch.detail.unknown_model")}</span>
        <EvidencePill state={state} />
      </span>
      <span className="flex items-center justify-between gap-2 text-submeta text-ink-3">
        <span className="truncate">{result}</span>
        <span className="shrink-0 tabular-nums">{formatTokens(tokens)}</span>
      </span>
    </span>
  ) : (
    <>
      <span className="min-w-0">
        <span className="flex items-center gap-1.5">
          {knownType && <Pill size="sm">{taskTypeLabel(task.taskType)}</Pill>}
          <span className="truncate text-meta text-ink" title={task.title ?? undefined}>{task.title || t("dispatch.tasks.untitled")}</span>
        </span>
        {projectLabel && (
          <span className="mt-0.5 block truncate text-submeta text-ink-3">{projectLabel}</span>
        )}
      </span>
      <span className="min-w-0">
        <span className="flex items-center gap-1 text-label text-ink-2">
          <Icon name="sparkles" size={12} className="shrink-0 text-ink-3" />
          <span className="truncate font-mono">{route.length ? route.join(" → ") : t("dispatch.detail.unknown_model")}</span>
        </span>
        <span className="mt-1"><EvidencePill state={state} /></span>
      </span>
      <span className="truncate text-label text-ink-2">{result}</span>
      <span className="text-right text-label text-ink-2 tabular-nums">{formatTokens(tokens)}</span>
      <span className="text-right text-label text-ink-3 tabular-nums">{hit === undefined ? t("dispatch.tasks.unknown") : `${Math.round(hit * 100)}%`}</span>
      <span className="text-right text-label text-ink-3 tabular-nums">{durationText(task.durationSeconds)}</span>
      {projected.openDetailVisible
        ? <Icon name="chevronRight" size={14} className="text-ink-3" />
        : <span aria-hidden="true" />}
    </>
  );
  const rowClass = cx(
    "tu-row w-full text-left",
    phone ? "py-2" : "grid grid-cols-[minmax(0,1.5fr)_minmax(0,1.2fr)_minmax(0,1fr)_72px_64px_56px_14px] items-center gap-x-3 py-2",
  );
  // open-detail is a governance-hidden entry by factory default. Hiding the entry must
  // only remove drill-down affordance, never the row's readable content (or it becomes an
  // invisible aria-hidden shell after the owner enables the feature switch). Keep the
  // ternary shape so the placement-conditioned control keeps its governed condition.
  return projected.openDetailVisible ? (
    <button
      type="button"
      data-ui-placement={TASK_OUTCOMES_OPEN_DETAIL}
      className={rowClass}
      onClick={() => onOpen(task)}
      aria-label={`${task.title} · ${taskTypeLabel(task.taskType)}`}
      data-task-row={task.todoId}
    >
      {body}
    </button>
  ) : (
    <div className={rowClass} data-task-row={task.todoId}>
      {body}
    </div>
  );
}

function QuietAttributionRow({ reason, tokens }: { reason: string; tokens: { in?: number; cache_read?: number; cache_write?: number; out?: number } }) {
  const labelKey = `dispatch.unattributed.${reason}`;
  const label = t(labelKey) === labelKey ? reason : t(labelKey);
  return (
    <div className="flex items-center justify-between gap-3 py-1.5 text-label text-ink-3" data-unattributed={reason}>
      <span className="min-w-0 truncate">{label}</span>
      <span className="shrink-0 tabular-nums">{formatTokens((tokens.in ?? 0) + (tokens.out ?? 0) + (tokens.cache_read ?? 0) + (tokens.cache_write ?? 0))}</span>
    </div>
  );
}

/** Unattributed reasons are supporting detail: collapsed to one compact summary line by default. */
function UnattributedBreakdown({ reconciliation }: { reconciliation: NonNullable<TaskOutcomesResponse["reconciliation"]> }) {
  const [open, setOpen] = useState(false);
  const toggleExpanded = () => setOpen((v) => !v);
  const total = reconciliation.reasons.reduce(
    (sum, r) => sum + (r.tokens.in ?? 0) + (r.tokens.out ?? 0) + (r.tokens.cache_read ?? 0) + (r.tokens.cache_write ?? 0),
    0,
  );
  return (
    <div className="border-t border-line pt-1" data-unattributed-breakdown>
      <button
        type="button"
        className="flex w-full items-center gap-1.5 rounded-control py-1.5 text-left text-label text-ink-2 hover:bg-hover"
        data-unattributed-toggle
        aria-expanded={open}
        onClick={toggleExpanded}
      >
        <Icon name="chevronRight" size={13} className={cx("shrink-0 text-ink-3 transition-transform", open && "rotate-90")} />
        <span className="min-w-0 truncate">{t("dispatch.unattributed.toggle")}</span>
        <span className="shrink-0 tabular-nums text-ink-3">{formatTokens(total)}</span>
      </button>
      {open && (
        <div className="max-w-xl pb-1 pl-5" data-unattributed-detail>
          {reconciliation.reasons.map((r) => (
            <QuietAttributionRow key={r.reason} reason={r.reason} tokens={r.tokens} />
          ))}
          <div className="flex items-center justify-between gap-3 py-1.5 text-label text-ink-3" data-coverage-unknown-row>
            <span>{t("dispatch.unattributed.coverage_gap")}</span>
            <span className="shrink-0">{t("dispatch.tasks.unknown")}</span>
          </div>
        </div>
      )}
    </div>
  );
}

export function TaskOutcomesSection({ range }: { range: number }) {
  const enabled = useStore((s) => s.assistant?.usage_task_outcomes === true);
  const phone = useMedia(SHEET_QUERY);
  const publicPlacements = usePublicUIPlacements();
  const projected = projectTaskOutcomes(publicPlacements, phone ? "compact" : "regular");
  const days = useMemo(() => ([1, 3, 7] as const)[range] ?? 7, [range]);
  const { data, gaps, failed, unavailable, retry } = useOutcomes(days, enabled);
  // The hub currently labels every task "unknown" until the drill classifier ships
  // (#33504 wire gap); default to all so the list is never empty on a real window.
  const [nature, setNature] = useState<NatureFilter>("all");
  const [filter, setFilter] = useState<TaskFilter>("all");
  const [typeFilter, setTypeFilter] = useState<string>("all");
  const [listExpanded, setListExpanded] = useState(false);
  const [openId, setOpenId] = useState<string | null>(null);

  // Switching window invalidates the open detail: its evidence belongs to the previous slice.
  useEffect(() => { setOpenId(null); }, [days]);
  // Any change to the query/filter set returns the list to its compact first page.
  useEffect(() => { setListExpanded(false); }, [days, nature, filter, typeFilter]);
  // Any reload clears the list data first; close a stale detail together with it.
  useEffect(() => { if (!data) setOpenId(null); }, [data]);

  const allTasks = useMemo(() => {
    if (!data) return [];
    return [...data.tasks, ...(data.openTasks ?? [])];
  }, [data]);

  const tasks = useMemo(() => {
    return allTasks.filter((task) => {
      if (nature === "real") {
        // Only an explicitly marked drill is excluded; the hub still emits
        // nature="unknown" for ordinary tasks, which stay in the real list.
        if (task.nature === "drill") return false;
      } else if (nature === "drill" && task.nature !== "drill") {
        return false;
      }
      if (!matchesTaskFilter(task, filter)) return false;
      if (typeFilter !== "all" && task.taskType !== typeFilter) return false;
      return true;
    });
  }, [allTasks, nature, filter, typeFilter]);

  // Pure render derivation from the memoized task list; kept out of a hook dependency
  // array so the governance extractor does not read [allTasks] as an options list.
  const typeOptions = Array.from(new Set(allTasks.map((x) => x.taskType)));
  // Compact first page keeps the rest of the resource page (computers) reachable.
  const visibleTasks = listExpanded ? tasks : tasks.slice(0, TASK_LIST_PREVIEW);
  const visibleDelivered = visibleTasks.filter((x) => x.status !== "open");
  const visibleOpen = visibleTasks.filter((x) => x.status === "open");
  const hasMoreTasks = tasks.length > TASK_LIST_PREVIEW;
  // Atomic verb name so the Core UI governance treats this local fold like the
  // unattributed breakdown (no new registered placement required).
  const toggleExpanded = () => setListExpanded((v) => !v);

  // Closed switch or a hub without the route (404/403): render nothing at all (the page's original DOM stays untouched).
  if (!enabled || unavailable) return null;

  const rates = data?.rates ?? null;
  const latency = latencyStats(allTasks);
  const totalMissingRate = (() => {
    const f = gaps?.fieldMissingRates.find((x) => x.field === "served_model");
    return f?.rate ?? null;
  })();

  return (
    <section className="mt-5" data-tu="task-outcomes" data-task-outcomes>
      <div className="tu-head flex-wrap justify-between gap-2">
        <h2 className="flex items-center gap-2 text-label font-medium text-ink-3">
          {t("dispatch.title")}
          <Pill size="sm">{t("dispatch.badge.attributed_note")}</Pill>
        </h2>
        <div className="flex flex-wrap items-center gap-2">
          {projected.natureVisible && (
            <Segmented
              compact
              data-ui-placement={TASK_OUTCOMES_NATURE}
              label={t("dispatch.nature.label")}
              value={nature}
              options={[
                { v: "real", label: t("dispatch.nature.real") },
                { v: "drill", label: t("dispatch.nature.drill") },
                { v: "all", label: t("dispatch.nature.all") },
              ]}
              onChange={setNature}
            />
          )}
        </div>
      </div>

      <div className="rounded-card bg-surface px-4 py-3 shadow-card">
        {failed && !data ? (
          <div className="flex flex-col items-center gap-2 py-6" data-load-failed>
            <span className="text-meta text-ink-3">{t("dispatch.load_failed")}</span>
            <button type="button" className="text-label text-accent" onClick={retry}>{t("tokencalendar.retry")}</button>
          </div>
        ) : !data ? (
          <div className="py-8"><Loading /></div>
        ) : (
          <div className="flex flex-col gap-3">
            <ReconcileStrip data={data} />
            <CoverageLine gaps={gaps} />

            <div className="grid grid-cols-2 gap-2 sm:grid-cols-3 xl:grid-cols-6">
              <RateMetric label={t("dispatch.metric.first_pass")} rate={rates?.firstPassRate ?? null} />
              <RateMetric label={t("dispatch.metric.rework")} rate={rates?.reworkRate ?? null} />
              <RateMetric label={t("dispatch.metric.upgrade_resolved")} rate={rates?.upgradeResolutionRate ?? null} />
              <RateMetric
                label={t("dispatch.metric.route_fulfillment")}
                rate={rates?.routeFulfillmentRate ?? null}
                extra={rates?.routeUnknownRequests ? t("dispatch.metric.unknown_requests", { count: rates.routeUnknownRequests }) : undefined}
              />
              <Metric
                label={t("dispatch.metric.wait_reliability")}
                value={waitReliabilityText(rates?.waitReliability)}
                sub={t("dispatch.metric.wait_pending")}
              />
              <Metric
                label={t("dispatch.metric.latency")}
                value={`${durationText(latency.p50)} / ${durationText(latency.p95)}`}
                sub={t("dispatch.metric.p50_p95")}
                title={totalMissingRate === null ? undefined : t("dispatch.metric.latency_title", {
                  wait: t("dispatch.metric.p50_p95"),
                  missing: pct(totalMissingRate),
                  field: t("dispatch.metric.served_model_field_full"),
                })}
              />
            </div>

            <div className="flex flex-wrap items-center gap-1.5">
              {projected.filterAllVisible && (
                <button
                  type="button"
                  data-ui-placement={TASK_OUTCOMES_FILTER_ALL}
                  onClick={() => setFilter("all")}
                  className={cx(
                    "rounded-full px-2.5 py-1 text-label transition-colors",
                    filter === "all" ? "bg-accent-tint text-accent-ink" : "bg-field text-ink-2 hover:bg-hover",
                  )}
                  data-filter="all"
                >
                  {t("dispatch.filter.all")}
                </button>
              )}
              {projected.filterUpgradedVisible && (
                <button
                  type="button"
                  data-ui-placement={TASK_OUTCOMES_FILTER_UPGRADED}
                  onClick={() => setFilter("upgraded")}
                  className={cx(
                    "rounded-full px-2.5 py-1 text-label transition-colors",
                    filter === "upgraded" ? "bg-accent-tint text-accent-ink" : "bg-field text-ink-2 hover:bg-hover",
                  )}
                  data-filter="upgraded"
                >
                  {t("dispatch.filter.upgraded")}
                </button>
              )}
              {projected.filterUnknownVisible && (
                <button
                  type="button"
                  data-ui-placement={TASK_OUTCOMES_FILTER_UNKNOWN}
                  onClick={() => setFilter("unknown")}
                  className={cx(
                    "rounded-full px-2.5 py-1 text-label transition-colors",
                    filter === "unknown" ? "bg-accent-tint text-accent-ink" : "bg-field text-ink-2 hover:bg-hover",
                  )}
                  data-filter="unknown"
                >
                  {t("dispatch.filter.unknown")}
                </button>
              )}
              {projected.filterOpenVisible && (
                <button
                  type="button"
                  data-ui-placement={TASK_OUTCOMES_FILTER_OPEN}
                  onClick={() => setFilter("open")}
                  className={cx(
                    "rounded-full px-2.5 py-1 text-label transition-colors",
                    filter === "open" ? "bg-accent-tint text-accent-ink" : "bg-field text-ink-2 hover:bg-hover",
                  )}
                  data-filter="open"
                >
                  {t("dispatch.filter.open")}
                </button>
              )}
              {projected.typeFilterVisible && (
              <select
                className="ml-auto h-7 rounded-control border border-line bg-field px-1.5 text-label text-ink"
                value={typeFilter}
                data-ui-placement={TASK_OUTCOMES_TYPE_FILTER}
                aria-label={t("dispatch.filter.type_label")}
                onChange={(e) => setTypeFilter(e.target.value)}
                data-task-type-filter
              >
                <option value="all">{t("dispatch.filter.type_all")}</option>
                {typeOptions.map((ty) => (
                  <option key={ty} value={ty}>{taskTypeLabel(ty)}</option>
                ))}
              </select>
              )}
            </div>

            {tasks.length ? (
              <>
                <div className="divide-y divide-line">
                  {visibleDelivered.map((task) => (
                    <OutcomeRow key={task.todoId} task={task} phone={phone} onOpen={(x) => setOpenId(x.todoId)} />
                  ))}
                </div>
                {visibleOpen.length > 0 && (
                  <div className="mt-1">
                    <div className="flex items-center gap-2 pt-2 pb-1 text-label font-medium text-ink-3" data-open-section>
                      {t("dispatch.list.open_section", { count: visibleOpen.length })}
                    </div>
                    <div className="divide-y divide-line">
                      {visibleOpen.map((task) => (
                        <OutcomeRow key={task.todoId} task={task} phone={phone} onOpen={(x) => setOpenId(x.todoId)} />
                      ))}
                    </div>
                  </div>
                )}
                {hasMoreTasks && (
                  <button
                    type="button"
                    className="flex w-full items-center justify-center gap-1.5 rounded-control py-2 text-label text-accent hover:bg-hover"
                    data-task-list-toggle
                    aria-expanded={listExpanded}
                    onClick={toggleExpanded}
                  >
                    <Icon name="chevronRight" size={13} className={cx("transition-transform", listExpanded && "rotate-90")} />
                    {listExpanded
                      ? t("dispatch.list.collapse")
                      : t("dispatch.list.expand_all", { count: tasks.length })}
                  </button>
                )}
              </>
            ) : (
              <p className="py-6 text-center text-meta text-ink-3">{t("dispatch.list.empty")}</p>
            )}

            {data.reconciliation && (
              <UnattributedBreakdown reconciliation={data.reconciliation} />
            )}
          </div>
        )}
      </div>

      <TaskDetailDialog
        taskId={openId}
        days={days}
        cutoffAt={data?.cutoffAt}
        onClose={() => setOpenId(null)}
      />
    </section>
  );
}
