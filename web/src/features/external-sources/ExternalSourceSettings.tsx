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
  isExternalSourcesUnsupported,
  normalizeExternalBindingSummary,
  readExternalDirections,
  type ExternalRef,
} from "./api";
import { ChannelDefaultsDialog, type ChannelChoice } from "./ChannelDefaultsDialog";
import { channelInput, PROVIDERS, refKey } from "./draft";
import { externalRefLabel, providerLabel } from "./ReferenceFields";
import { useExternalRead } from "./useExternalRead";

const INITIAL_VISIBLE = 5;
const EXPAND_STEP = 10;

export interface ExternalSourceSettingsProps {
  manager: string;
  provider?: string;
  channel?: string;
  /** Known account IDs and their visible names, when the integration already lists them. */
  accounts?: { channel: string; name: string }[];
  /** Host-provided wording where the blocks appear without their usual page context (an extension's details). */
  copy?: ExternalSourceSettingsCopy;
}

export interface ExternalSourceSettingsCopy {
  channelDefaultsTitle?: string;
  channelHint?: string;
  flowsTitle?: string;
  flowsHint?: string;
  /** An empty list is not useful where the block is secondary: leave it out until something is connected. */
  hideEmptyFlows?: boolean;
}

function channelChoices(provider: string | undefined, accounts: ExternalSourceSettingsProps["accounts"], refs: ExternalRef[]) {
  const choices = new Map<string, ChannelChoice>();
  function add(ref: ExternalRef | null, label?: string) {
    if (ref && !choices.has(refKey(ref))) {
      choices.set(refKey(ref), { ref, label: label || externalRefLabel(ref) });
    }
  }
  for (const account of accounts ?? []) if (provider) add(channelInput(provider, account.channel), account.name);
  for (const name of provider ? [provider] : PROVIDERS) add(channelInput(name, ""));
  for (const ref of refs) add(channelInput(ref.provider, ref.channel ?? ""));
  return [...choices.values()];
}

export function ExternalSourceSettings({ manager, provider, channel, accounts, copy }: ExternalSourceSettingsProps) {
  const listId = useId();
  const scopeKey = JSON.stringify([manager, provider ?? "", channel ?? ""]);
  const [editingScope, setEditingScope] = useState<string | null>(null);
  const [viewState, setViewState] = useState({
    scope: scopeKey,
    includeDone: false,
    visibleCount: INITIAL_VISIBLE,
  });
  const editing = editingScope === scopeKey;
  const includeDone = viewState.scope === scopeKey ? viewState.includeDone : false;
  const visibleCount = viewState.scope === scopeKey ? viewState.visibleCount : INITIAL_VISIBLE;

  const summary = useExternalRead(useCallback((signal: AbortSignal) =>
    externalBindingSummary(manager, provider, channel, signal), [manager, provider, channel]));
  const { bindings, omittedDoneCount, totalCount, hasServerCounts, doneOnlySupported } = useMemo(
    () => normalizeExternalBindingSummary(summary.data),
    [summary.data],
  );
  const readFinished = useCallback((signal: AbortSignal) =>
    externalFinishedBindingSummary(manager, provider, channel, signal, doneOnlySupported), [manager, provider, channel, doneOnlySupported]);
  const finished = useExternalRead(includeDone && summary.data ? readFinished : null);
  const readDirections = useCallback((signal: AbortSignal) => readExternalDirections(manager, signal), [manager]);
  const directions = useExternalRead(bindings.some((binding) => binding.target_kind === "direction") ? readDirections : null);
  const todos = useStore((state) => state.todos);
  const todoTitles = useMemo(() => new Map(todos
    .filter((row) => (row.manager ?? defaultManager()) === manager)
    .map((row) => [row.id, row.title])), [todos, manager]);
  const directionTitles = useMemo(() => new Map(directions.data?.map((row) => [row.id, row.name || row.title])), [directions.data]);
  if (isExternalSourcesUnsupported(summary.error)) return null;

  const showChannelDefaults = !summary.loading;
  const showFlows = !copy?.hideEmptyFlows || summary.loading || summary.error !== undefined || bindings.length > 0 || omittedDoneCount > 0 || includeDone;
  const finishedBindings = finished.data?.bindings ?? [];
  const finishedKeys = new Set(finishedBindings.map(externalBindingSummaryKey));
  const activeBindings = finishedKeys.size ? bindings.filter((binding) => !finishedKeys.has(externalBindingSummaryKey(binding))) : bindings;
  // Give finished work its own preview and spend any expansion beyond the active rows on more finished rows.
  const finishedLimit = INITIAL_VISIBLE + Math.max(0, visibleCount - Math.max(INITIAL_VISIBLE, activeBindings.length));
  const visibleBindings = [...activeBindings.slice(0, visibleCount), ...finishedBindings.slice(0, finishedLimit)];
  const remainingCount = activeBindings.length + finishedBindings.length - visibleBindings.length;
  const nextExpandCount = Math.min(remainingCount, EXPAND_STEP);
  const canShowFewer = visibleCount > INITIAL_VISIBLE && visibleBindings.length >
    Math.min(activeBindings.length, INITIAL_VISIBLE) + Math.min(finishedBindings.length, INITIAL_VISIBLE);
  const showFinishedToggle = Boolean(summary.data) && (includeDone || omittedDoneCount > 0);
  const showControlsBar = visibleBindings.length > 0 && (remainingCount > 0 || canShowFewer || showFinishedToggle);
  const visibleTotal = totalCount + (finished.data?.totalCount ?? 0) - (bindings.length - activeBindings.length);
  const headerCount = summary.data && visibleTotal > 0
    ? t(!finished.data && hasServerCounts ? "external-sources.flows_count_active" : "external-sources.flows_count_total", { count: visibleTotal })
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
    <Button tone="quiet" className="min-h-11" aria-pressed={includeDone} onClick={() => setViewState({
      scope: scopeKey, includeDone: !includeDone, visibleCount,
    })}>
      {includeDone ? t("external-sources.hide_finished") : t("external-sources.show_finished", { count: omittedDoneCount })}
    </Button>
  );

  return (
    <div data-external-source-settings>
      {showChannelDefaults && (
        <Group title={copy?.channelDefaultsTitle ?? t("external-sources.channel_defaults")} footer={copy?.channelHint ?? t("external-sources.channel_hint")}>
          {provider
            ? <Row label={providerLabel(provider)} wrapHint>
                <Button tone="quiet" className="min-h-11" icon="pencil" onClick={() => setEditingScope(scopeKey)}>{t("external-sources.edit_defaults")}</Button>
              </Row>
            : <div className="px-4 py-2">
                <Button tone="quiet" className="min-h-11" icon="pencil" onClick={() => setEditingScope(scopeKey)}>{t("external-sources.edit_defaults")}</Button>
              </div>}
        </Group>
      )}
      {showFlows && (
        <Group
          title={copy?.flowsTitle ?? t("external-sources.flows")}
          right={headerCount && <span className="shrink-0 text-label text-ink-3 tabular-nums" data-connected-work-count>{headerCount}</span>}
          footer={copy?.flowsHint}
        >
          {summary.loading && <div className="px-4 py-3"><Loading /></div>}
          {summary.error !== undefined && <RowFailed text={errorText(summary.error)} retry={t("todos.retry")} onRetry={summary.retry} />}
          {finished.loading && <div className="px-4 py-3"><Loading /></div>}
          {finished.error !== undefined && <RowFailed text={errorText(finished.error)} retry={t("todos.retry")} onRetry={finished.retry} />}
          {summary.data && !visibleBindings.length && (showFinishedToggle ? (
            <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-1.5" data-connected-work-empty-active>
              <span className="text-meta text-ink-2">{t("external-sources.no_active_flows")}</span>
              {toggleFinished}
            </div>
          ) : (
            <Row label={t("external-sources.no_flows")} wrapHint />
          ))}
          {visibleBindings.length > 0 && (
            <ul id={listId} className="divide-y divide-line">
              {visibleBindings.map((binding) => {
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
                          {done && <Pill>{t(status === "cancelled" ? "external-sources.cancelled" : "external-sources.completed")}</Pill>}
                          {binding.source === "repository_link" && <Pill>{t("external-sources.repository_link")}</Pill>}
                        </div>
                      </div>
                      <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
                    </a>
                  </li>
                );
              })}
            </ul>
          )}
          {showControlsBar && (
            <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-1" data-connected-work-controls>
              {(remainingCount > 0 || canShowFewer) && (
                <div className="flex flex-wrap items-center gap-1">
                  {remainingCount > 0 && (
                    <Button tone="quiet" className="min-h-11" expanded={false} aria-controls={listId} onClick={handleShowMore}>
                      {t("external-sources.show_more", { count: nextExpandCount })}
                    </Button>
                  )}
                  {canShowFewer && (
                    <Button tone="quiet" className="min-h-11" expanded aria-controls={listId} onClick={handleShowFewer}>
                      {t("external-sources.show_fewer")}
                    </Button>
                  )}
                </div>
              )}
              {showFinishedToggle && toggleFinished}
            </div>
          )}
        </Group>
      )}
      {editing && (
        <ChannelDefaultsDialog manager={manager} provider={provider} channel={channel}
          channels={channelChoices(provider, accounts, bindings.map((binding) => binding.external_ref))}
          onClose={() => setEditingScope(null)} />
      )}
    </div>
  );
}
