// Shared connected-work summary card for ExternalSourceSettings (legacy & detail pages) and IntegrationsFlow (v2).
// Consumes the Phase 2B (#18047) external binding summary contract: active rows, incremental expand/collapse,
// independent `done_only=true` finished work section (without flickering active rows), and distinct completed/cancelled badges.
import { useCallback, useId, useMemo, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { defaultManager } from "../../lib/manager-choice";
import { href, onLinkClick, type Route } from "../../lib/router";
import { useStore } from "../../lib/store";
import { Button, cx, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Group, Pill, Row, RowFailed } from "../../views/settings/SettingsParts";
import {
  externalBindingSummary,
  externalBindingSummaryKey,
  externalFinishedBindingSummary,
  externalTargetStatus,
  normalizeExternalBindingSummary,
  readExternalDirections,
  type BindingMatch,
  type ExternalBindingSummary,
} from "./api";
import { externalRefLabel } from "./ReferenceFields";
import { useExternalRead } from "./useExternalRead";

const INITIAL_VISIBLE = 5;
const EXPAND_STEP = 10;

export interface ExternalBindingSummaryRead {
  data?: ExternalBindingSummary;
  error?: unknown;
  loading: boolean;
  retry: () => void;
}

/** Shared summary read hook so a container (such as IntegrationsFlow) and ConnectedWorkGroup share one request. */
export function useExternalBindingSummary(
  manager: string,
  provider?: string,
  channel?: string,
  reloadKey = 0,
): ExternalBindingSummaryRead {
  const read = useCallback(
    (signal: AbortSignal) => {
      void reloadKey;
      return externalBindingSummary(manager, provider, channel, signal);
    },
    [manager, provider, channel, reloadKey],
  );
  return useExternalRead(read);
}

export interface ConnectedWorkGroupProps {
  manager: string;
  provider?: string;
  channel?: string;
  summary: ExternalBindingSummaryRead;
  title?: string;
  footer?: string;
  hideEmpty?: boolean;
  /** Render finished/cancelled work inside its own clearly labeled subsection below active rows. */
  separateFinishedSection?: boolean;
}

export function ConnectedWorkGroup({
  manager,
  provider,
  channel,
  summary,
  title,
  footer,
  hideEmpty = false,
  separateFinishedSection = false,
}: ConnectedWorkGroupProps) {
  const listId = useId();
  const finishedListId = useId();
  const scopeKey = JSON.stringify([manager, provider ?? "", channel ?? ""]);
  const [viewState, setViewState] = useState({
    scope: scopeKey,
    includeDone: false,
    visibleCount: INITIAL_VISIBLE,
  });
  const includeDone = viewState.scope === scopeKey ? viewState.includeDone : false;
  const visibleCount = viewState.scope === scopeKey ? viewState.visibleCount : INITIAL_VISIBLE;

  const { bindings, omittedDoneCount, totalCount, hasServerCounts, doneOnlySupported } = useMemo(
    () => normalizeExternalBindingSummary(summary.data),
    [summary.data],
  );
  const readFinished = useCallback(
    (signal: AbortSignal) => externalFinishedBindingSummary(manager, provider, channel, signal, doneOnlySupported),
    [manager, provider, channel, doneOnlySupported],
  );
  const finished = useExternalRead(includeDone && summary.data ? readFinished : null);
  const finishedBindings = useMemo(() => finished.data?.bindings ?? [], [finished.data]);
  const hasDirectionTarget = useMemo(
    () => bindings.some((b) => b.target_kind === "direction") || finishedBindings.some((b) => b.target_kind === "direction"),
    [bindings, finishedBindings],
  );
  const readDirections = useCallback((signal: AbortSignal) => readExternalDirections(manager, signal), [manager]);
  const directions = useExternalRead(hasDirectionTarget ? readDirections : null);
  const todos = useStore((state) => state.todos);
  const todoTitles = useMemo(
    () => new Map(todos.filter((row) => (row.manager ?? defaultManager()) === manager).map((row) => [row.id, row.title])),
    [todos, manager],
  );
  const directionTitles = useMemo(
    () => new Map(directions.data?.map((row) => [row.id, row.name || row.title])),
    [directions.data],
  );

  const showFlows = !hideEmpty || summary.loading || summary.error !== undefined || bindings.length > 0 || omittedDoneCount > 0 || includeDone;
  if (!showFlows) return null;

  const finishedKeys = new Set(finishedBindings.map(externalBindingSummaryKey));
  const activeBindings = finishedKeys.size
    ? bindings.filter((binding) => !finishedKeys.has(externalBindingSummaryKey(binding)))
    : bindings;

  // Give finished work its own preview and spend any expansion beyond the active rows on more finished rows.
  const visibleActive = activeBindings.slice(0, visibleCount);
  const finishedLimit = INITIAL_VISIBLE + Math.max(0, visibleCount - Math.max(INITIAL_VISIBLE, activeBindings.length));
  const visibleFinished = includeDone ? finishedBindings.slice(0, finishedLimit) : [];
  const visibleCombined = [...visibleActive, ...visibleFinished];

  const remainingCount = activeBindings.length + (includeDone ? finishedBindings.length : 0) - visibleCombined.length;
  const nextExpandCount = Math.min(remainingCount, EXPAND_STEP);
  const canShowFewer = visibleCount > INITIAL_VISIBLE && visibleCombined.length >
    Math.min(activeBindings.length, INITIAL_VISIBLE) + Math.min(includeDone ? finishedBindings.length : 0, INITIAL_VISIBLE);
  const showFinishedToggle = Boolean(summary.data) && (includeDone || omittedDoneCount > 0);
  const showControlsBar = visibleCombined.length > 0 && (remainingCount > 0 || canShowFewer || showFinishedToggle);
  const visibleTotal = totalCount + (includeDone ? (finished.data?.totalCount ?? 0) : 0) - (bindings.length - activeBindings.length);
  const headerCount = summary.data && visibleTotal > 0
    ? t(!(includeDone && finished.data) && hasServerCounts ? "external-sources.flows_count_active" : "external-sources.flows_count_total", { count: visibleTotal })
    : undefined;

  const handleShowMore = () => setViewState({
    scope: scopeKey,
    includeDone,
    visibleCount: visibleCount + EXPAND_STEP,
  });
  const handleShowFewer = () => setViewState({
    scope: scopeKey,
    includeDone,
    visibleCount: INITIAL_VISIBLE,
  });
  const toggleFinished = (
    <Button
      tone="quiet"
      className="min-h-11 whitespace-nowrap"
      aria-pressed={includeDone}
      aria-controls={separateFinishedSection ? finishedListId : listId}
      onClick={() => setViewState({ scope: scopeKey, includeDone: !includeDone, visibleCount })}
    >
      {includeDone ? t("external-sources.hide_finished") : t("external-sources.show_finished", { count: omittedDoneCount })}
    </Button>
  );

  const renderBindingRow = (binding: BindingMatch) => {
    const { external_ref: ref, target_kind: kind, target_id: id } = binding;
    const label = binding.target_title?.trim()
      || (kind === "direction" ? directionTitles : todoTitles).get(id)?.trim()
      || t(`external-sources.${kind}`);
    const status = externalTargetStatus(binding);
    const done = status === "completed" || status === "cancelled";
    const target: Route = kind === "todo" ? { name: "todos", id, manager } : { name: "todos", direction: id, manager };
    return (
      <li key={externalBindingSummaryKey(binding)} data-completed={status === "completed" || undefined} data-target-status={status}>
        <a
          href={href(target)}
          onClick={(e) => onLinkClick(e, target)}
          className="flex min-h-11 items-center gap-3 px-4 py-2.5 hover:bg-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent"
        >
          <div className="min-w-0 flex-1 [overflow-wrap:anywhere]">
            <span className={cx("text-meta font-medium", done ? "text-ink-2" : "text-ink")}>{label}</span>
            <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-submeta text-ink-3">
              <span>{externalRefLabel(ref)}</span>
              {done && (
                <Pill tone={status === "completed" ? "green" : undefined}>
                  {t(status === "cancelled" ? "external-sources.cancelled" : "external-sources.completed")}
                </Pill>
              )}
              {binding.source === "repository_link" && <Pill>{t("external-sources.repository_link")}</Pill>}
            </div>
          </div>
          <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
        </a>
      </li>
    );
  };

  const renderFinishedBlock = includeDone && separateFinishedSection && (
    <div id={finishedListId} data-connected-work-finished className="border-t border-line">
      <div className="flex items-center justify-between gap-2 bg-inset px-4 py-1.5 text-submeta font-medium text-ink-3">
        <span>{t("external-sources.finished_section")}</span>
        {finished.data && (
          <span className="tabular-nums">{t("external-sources.flows_count_total", { count: finishedBindings.length })}</span>
        )}
      </div>
      {finished.loading && <div className="px-4 py-3"><Loading /></div>}
      {finished.error !== undefined && <RowFailed text={errorText(finished.error)} retry={t("todos.retry")} onRetry={finished.retry} />}
      {visibleFinished.length > 0 && (
        <ul className="divide-y divide-line">
          {visibleFinished.map(renderBindingRow)}
        </ul>
      )}
    </div>
  );

  return (
    <Group
      anchor="connected-work"
      title={title ?? t("external-sources.flows")}
      right={headerCount && <span className="shrink-0 text-label text-ink-3 tabular-nums" data-connected-work-count>{headerCount}</span>}
      footer={footer}
    >
      {summary.loading && <div className="px-4 py-3"><Loading /></div>}
      {summary.error !== undefined && <RowFailed text={errorText(summary.error)} retry={t("todos.retry")} onRetry={summary.retry} />}
      {!separateFinishedSection && finished.loading && <div className="px-4 py-3"><Loading /></div>}
      {!separateFinishedSection && finished.error !== undefined && <RowFailed text={errorText(finished.error)} retry={t("todos.retry")} onRetry={finished.retry} />}

      {summary.data && !visibleActive.length && (showFinishedToggle ? (
        <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-1.5" data-connected-work-empty-active>
          <span className="text-meta text-ink-2">{t("external-sources.no_active_flows")}</span>
          {!visibleFinished.length && toggleFinished}
        </div>
      ) : (
        <Row label={t("external-sources.no_flows")} wrapHint />
      ))}

      {separateFinishedSection ? (
        <>
          {visibleActive.length > 0 && (
            <ul id={listId} className="divide-y divide-line">
              {visibleActive.map(renderBindingRow)}
            </ul>
          )}
          {renderFinishedBlock}
        </>
      ) : (
        visibleCombined.length > 0 && (
          <ul id={listId} className="divide-y divide-line">
            {visibleCombined.map(renderBindingRow)}
          </ul>
        )
      )}

      {showControlsBar && (
        <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-1" data-connected-work-controls>
          {(remainingCount > 0 || canShowFewer) && (
            <div className="flex flex-wrap items-center gap-1">
              {remainingCount > 0 && (
                <Button tone="quiet" className="min-h-11 whitespace-nowrap" expanded={false} aria-controls={listId} onClick={handleShowMore}>
                  {t("external-sources.show_more", { count: nextExpandCount })}
                </Button>
              )}
              {canShowFewer && (
                <Button tone="quiet" className="min-h-11 whitespace-nowrap" expanded aria-controls={listId} onClick={handleShowFewer}>
                  {t("external-sources.show_fewer")}
                </Button>
              )}
            </div>
          )}
          {showFinishedToggle && toggleFinished}
        </div>
      )}
    </Group>
  );
}
