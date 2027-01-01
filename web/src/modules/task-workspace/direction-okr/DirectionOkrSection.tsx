// Direction OKR section embedded in Task Workspace › Direction › Overview.
// Read-only incremental context: objective, guardrails, key results with criteria/progress notes/linked tasks,
// plus a fully independent metrics board. No cycles, status machines, scores, windows or write controls.
// Fetches only GET /modules/task-workspace/directions/{id}/okr and silently degrades when storage is unavailable.
import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import { Button, IconButton } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type { TaskSummary } from "../../../features/tasks";
import {
  fetchDirectionOkr,
  fetchMetricPointsPage,
  fetchOkrNotesPage,
  isOkrUnavailableError,
  type DirectionOkrSnapshot,
} from "../api";
import { OkrKeyResultList } from "./OkrKeyResultList";
import { OkrMetricCard } from "./OkrMetricCard";
import { OkrMetricsTable } from "./OkrMetricsTable";
import {
  mergeItemsById,
  notePageState,
  pointPageState,
  sortProgressNotes,
  type OkrNotePageState,
  type OkrPointPageState,
} from "./okr-model";

export interface DirectionOkrSectionProps {
  directionId: string;
  directionLabel?: string;
  manager?: string;
  owner: string;
  canWrite: boolean;
  refreshTick: number;
  taskById?: ReadonlyMap<string, TaskSummary>;
  onSelectTask?: (id: string, manager?: string) => void;
  "data-ui-placement"?: string;
}

export function DirectionOkrSection(props: DirectionOkrSectionProps) {
  // Every identity-scoped value (snapshot and loaded pages) belongs to this instance. Remounting on identity
  // change clears it synchronously and makes in-flight response guards fail.
  const identityKey = `${props.directionId}\u0000${props.manager ?? ""}\u0000${props.owner}`;
  return <DirectionOkrSectionInner key={identityKey} {...props} />;
}

function DirectionOkrSectionInner({
  directionId,
  manager,
  owner,
  refreshTick,
  taskById,
  onSelectTask,
  "data-ui-placement": dataUiPlacement,
}: DirectionOkrSectionProps) {
  const [snapshot, setSnapshot] = useState<DirectionOkrSnapshot | null>(null);
  const [loading, setLoading] = useState(true);
  const [unavailable, setUnavailable] = useState(false);
  const [loadError, setLoadError] = useState<unknown>(null);
  const [reloadNonce, setReloadNonce] = useState(0);
  const [legacyDismissed, setLegacyDismissed] = useState(false);
  const [notesByKr, setNotesByKr] = useState<Record<string, OkrNotePageState>>({});
  const [pointsByMetric, setPointsByMetric] = useState<Record<string, OkrPointPageState>>({});

  const aliveRef = useRef(true);
  const pageAbortsRef = useRef(new Map<string, AbortController>());
  const notesRef = useRef(notesByKr);
  notesRef.current = notesByKr;
  const pointsRef = useRef(pointsByMetric);
  pointsRef.current = pointsByMetric;

  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
      for (const ac of pageAbortsRef.current.values()) ac.abort();
      pageAbortsRef.current.clear();
    };
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    setLoading(true);
    setLoadError(null);
    for (const pageAc of pageAbortsRef.current.values()) pageAc.abort();
    pageAbortsRef.current.clear();

    fetchDirectionOkr(directionId, { manager, owner, signal: ac.signal })
      .then((data) => {
        if (ac.signal.aborted || !aliveRef.current) return;
        setUnavailable(false);
        setSnapshot(data);
        const nextNotes: Record<string, OkrNotePageState> = {};
        for (const kr of data.okr?.key_results ?? []) {
          nextNotes[kr.id] = notePageState(data.notes[kr.id]);
        }
        setNotesByKr(nextNotes);
        const nextPoints: Record<string, OkrPointPageState> = {};
        for (const metric of data.metrics?.metrics ?? []) {
          nextPoints[metric.id] = pointPageState(data.points[metric.id]);
        }
        setPointsByMetric(nextPoints);
        setLoading(false);
      })
      .catch((err) => {
        if (ac.signal.aborted || !aliveRef.current) return;
        if (isOkrUnavailableError(err)) {
          setUnavailable(true);
          setSnapshot(null);
        } else {
          setLoadError(err);
        }
        setLoading(false);
      });

    return () => ac.abort();
  }, [directionId, manager, owner, refreshTick, reloadNonce]);

  const reload = useCallback(() => setReloadNonce((n) => n + 1), []);

  const loadNotes = useCallback(
    async (krId: string) => {
      const current = notesRef.current[krId];
      if (current?.loading || current?.exhausted) return;
      const ac = new AbortController();
      pageAbortsRef.current.set(`n:${krId}`, ac);
      setNotesByKr((prev) => ({
        ...prev,
        [krId]: { ...(prev[krId] ?? notePageState()), loading: true },
      }));
      try {
        const page = await fetchOkrNotesPage(directionId, krId, {
          manager,
          owner,
          cursor: current?.cursor,
          signal: ac.signal,
        });
        if (ac.signal.aborted || !aliveRef.current) return;
        setNotesByKr((prev) => {
          const old = prev[krId] ?? notePageState();
          const items = sortProgressNotes(mergeItemsById(old.items, page.items));
          return {
            ...prev,
            [krId]: {
              items,
              cursor: page.next_cursor,
              loading: false,
              exhausted: !page.next_cursor,
            },
          };
        });
      } catch (err) {
        if (ac.signal.aborted || !aliveRef.current) return;
        setNotesByKr((prev) => ({
          ...prev,
          [krId]: { ...(prev[krId] ?? notePageState()), loading: false },
        }));
      } finally {
        if (pageAbortsRef.current.get(`n:${krId}`) === ac) pageAbortsRef.current.delete(`n:${krId}`);
      }
    },
    [directionId, manager, owner],
  );

  const loadPoints = useCallback(
    async (metricId: string) => {
      const current = pointsRef.current[metricId];
      if (current?.loading || current?.exhausted) return;
      const ac = new AbortController();
      pageAbortsRef.current.set(`p:${metricId}`, ac);
      setPointsByMetric((prev) => ({
        ...prev,
        [metricId]: { ...(prev[metricId] ?? pointPageState()), loading: true },
      }));
      try {
        const page = await fetchMetricPointsPage(directionId, metricId, {
          manager,
          owner,
          cursor: current?.cursor,
          signal: ac.signal,
        });
        if (ac.signal.aborted || !aliveRef.current) return;
        setPointsByMetric((prev) => {
          const old = prev[metricId] ?? pointPageState();
          const items = mergeItemsById(old.items, page.items);
          return {
            ...prev,
            [metricId]: {
              items,
              cursor: page.next_cursor,
              loading: false,
              exhausted: !page.next_cursor,
            },
          };
        });
      } catch (err) {
        if (ac.signal.aborted || !aliveRef.current) return;
        setPointsByMetric((prev) => ({
          ...prev,
          [metricId]: { ...(prev[metricId] ?? pointPageState()), loading: false },
        }));
      } finally {
        if (pageAbortsRef.current.get(`p:${metricId}`) === ac) pageAbortsRef.current.delete(`p:${metricId}`);
      }
    },
    [directionId, manager, owner],
  );

  // Silent graceful degradation when the host does not support the module's OKR storage or route.
  if (unavailable) return null;

  // Quiet inline placeholder while the initial read resolves (never loud or bulky).
  if (loading && !snapshot) return null;

  // Transient error: compact inline retry bar rather than a loud modal/card.
  if (!snapshot && loadError) {
    return (
      <section
        className="tw-okr-empty-bar"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-error-bar"
        aria-label={t("task-workspace.okr_section_heading")}
      >
        <div className="flex min-w-0 items-center gap-2 text-submeta text-ink-3">
          <Icon name="target" size={14} className="shrink-0" />
          <span className="truncate">{t("task-workspace.okr_load_error")}</span>
        </div>
        <Button tone="quiet" size="sm" icon="retry" onClick={reload} testId="tw-okr-retry">
          {t("task-workspace.retry")}
        </Button>
      </section>
    );
  }

  if (!snapshot) return null;

  const okr = snapshot.okr;
  const okrOn = okr?.enabled === true;
  const metrics = snapshot.metrics?.enabled === true ? snapshot.metrics : null;
  const table =
    metrics?.table && (metrics.table.columns.length > 0 || metrics.table.rows.length > 0)
      ? metrics.table
      : null;
  // The independent board appears whenever a metric definition exists or a manual table is present; readings
  // are optional, and a metric without points renders its quiet empty state.
  const showMetrics = Boolean(metrics && (metrics.metrics.length > 0 || table));
  const legacyBanner =
    snapshot.legacy_changed && !legacyDismissed ? (
      <div
        className="tw-okr-legacy-banner flex min-w-0 items-start gap-2 rounded-control bg-inset px-3 py-2 text-submeta text-ink-2"
        data-testid="tw-okr-legacy-banner"
        role="status"
      >
        <Icon name="info" size={14} className="mt-0.5 shrink-0 text-ink-3" />
        <p className="min-w-0 flex-1 whitespace-pre-wrap break-words">{t("task-workspace.okr_legacy_changed")}</p>
        <IconButton
          icon="x"
          size={24}
          iconSize={12}
          label={t("task-workspace.okr_legacy_dismiss")}
          testId="tw-okr-legacy-dismiss"
          onClick={() => setLegacyDismissed(true)}
        />
      </div>
    ) : null;

  if (!okrOn && !showMetrics) {
    return (
      <section
        className="tw-okr-empty-bar"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-empty-bar"
        data-state={okr ? "closed" : "not_enabled"}
        aria-label={t("task-workspace.okr_section_heading")}
      >
        {legacyBanner}
        <div className="flex min-w-0 flex-1 items-center gap-2 text-submeta text-ink-3">
          <Icon name="target" size={14} className="shrink-0" />
          <span className="truncate">
            {okr ? t("task-workspace.okr_closed") : t("task-workspace.okr_not_enabled")}
          </span>
        </div>
      </section>
    );
  }

  return (
    <section
      className="tw-okr-section"
      data-ui-placement={dataUiPlacement}
      data-testid="tw-okr-section"
      aria-label={t("task-workspace.okr_section_heading")}
    >
      {legacyBanner}

      {okrOn && okr && (
        <>
          <div className="tw-okr-header">
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <h3 className="tw-overview-heading">{t("task-workspace.okr_section_heading")}</h3>
              {okr.objective.trim() && (
                <p
                  className="whitespace-pre-wrap break-words text-card-title font-semibold text-ink"
                  data-testid="tw-okr-objective"
                >
                  {okr.objective}
                </p>
              )}
            </div>
            <div className="flex shrink-0 items-center gap-1">
              <IconButton
                icon="retry"
                size={28}
                iconSize={13}
                label={t("task-workspace.refresh")}
                testId="tw-okr-refresh"
                onClick={reload}
              />
            </div>
          </div>

          {okr.guardrails.length > 0 && (
            <section
              className="flex min-w-0 flex-col gap-1"
              data-testid="tw-okr-guardrails"
              aria-label={t("task-workspace.okr_guardrails_label")}
            >
              <h4 className="text-submeta font-semibold uppercase tracking-wide text-ink-3">
                {t("task-workspace.okr_guardrails_label")}
              </h4>
              <ul className="flex min-w-0 list-disc flex-col gap-1 pl-4">
                {okr.guardrails.map((guardrail, index) => (
                  <li key={`guardrail-${index}`} className="whitespace-pre-wrap break-words text-meta text-ink-2">
                    {guardrail}
                  </li>
                ))}
              </ul>
            </section>
          )}

          {okr.out_of_scope.length > 0 && (
            <section
              className="flex min-w-0 flex-col gap-1"
              data-testid="tw-okr-out-of-scope"
              aria-label={t("task-workspace.okr_out_of_scope_label")}
            >
              <h4 className="text-submeta font-semibold uppercase tracking-wide text-ink-3">
                {t("task-workspace.okr_out_of_scope_label")}
              </h4>
              <ul className="flex min-w-0 list-disc flex-col gap-1 pl-4">
                {okr.out_of_scope.map((item, index) => (
                  <li key={`out-of-scope-${index}`} className="whitespace-pre-wrap break-words text-meta text-ink-2">
                    {item}
                  </li>
                ))}
              </ul>
            </section>
          )}

          <OkrKeyResultList
            keyResults={okr.key_results}
            notesByKr={notesByKr}
            onLoadNotes={loadNotes}
            manager={manager}
            owner={owner}
            // Both the workspace refresh and this section's own reload re-check linked-task access.
            refreshTick={refreshTick + reloadNonce}
            taskById={taskById}
            onSelectTask={onSelectTask}
          />
        </>
      )}

      {!okrOn && (
        <div
          className="tw-okr-empty-bar"
          data-testid="tw-okr-empty-bar"
          data-state={okr ? "closed" : "not_enabled"}
        >
          <div className="flex min-w-0 flex-1 items-center gap-2 text-submeta text-ink-3">
            <Icon name="eyeOff" size={14} className="shrink-0" />
            <span className="truncate">
              {okr ? t("task-workspace.okr_closed") : t("task-workspace.okr_not_enabled")}
            </span>
          </div>
        </div>
      )}

      {showMetrics && metrics && (
        <section
          className="flex min-w-0 flex-col gap-2.5 border-t border-line pt-3"
          data-testid="tw-okr-metrics-section"
          aria-label={t("task-workspace.okr_metrics_heading")}
        >
          <div className="flex min-w-0 flex-col gap-0.5">
            <h3 className="text-card-title font-semibold text-ink">
              {t("task-workspace.okr_metrics_heading")}
            </h3>
            <p className="text-submeta text-ink-3">{t("task-workspace.okr_metrics_independent_note")}</p>
          </div>
          {metrics.metrics.map((metric) => (
            <OkrMetricCard
              key={metric.id}
              metric={metric}
              points={pointsByMetric[metric.id]?.items ?? []}
              hasMore={!pointsByMetric[metric.id]?.exhausted}
              loadingMore={pointsByMetric[metric.id]?.loading ?? false}
              onLoadMore={() => loadPoints(metric.id)}
            />
          ))}
          {table && <OkrMetricsTable table={table} />}
        </section>
      )}
    </section>
  );
}
