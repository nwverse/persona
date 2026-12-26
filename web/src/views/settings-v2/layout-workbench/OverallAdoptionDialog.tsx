// Lazy-loaded Multi-Region Overall Recommended Layout Update Preview Dialog (#38412 / #28869 / #42204).
// Renders server-computed diff plans (`ui_placements_plan_v1`) and submits opaque keys via `apply_plan`.
import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import {
  allPlanChangeItems,
  allPlanKeys,
  defaultSelectedPlanKeys,
  isPlanChangeDefaultSelected,
} from "../../../lib/ui-placements-edits";
import type { UIPlacementPlan } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { useModalBackground } from "../../../ui/modal-background";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import type { ResolvedWorkbenchRegion } from "../interface-layout-model";
import {
  groupServerPlanByRegion,
  orderServerTimelineChanges,
  ServerPlanChangeRow,
  ServerTimelinePlanChangeRow,
} from "./ServerPlanChangeList";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export interface OverallAdoptionDialogProps {
  serverPlan: UIPlacementPlan | null;
  loading?: boolean;
  loadError?: string | null;
  regionsById: ReadonlyMap<string, ResolvedWorkbenchRegion>;
  canWrite: boolean;
  busy: boolean;
  conflictNotice: string | null;
  onConfirmServerPlan: (plan: UIPlacementPlan, selectedKeys: ReadonlySet<string>) => void;
  onRetryLoad?: () => void;
  onCancel: () => void;
}

export function OverallAdoptionDialog({
  serverPlan,
  loading = false,
  loadError = null,
  regionsById,
  canWrite,
  busy,
  conflictNotice,
  onConfirmServerPlan,
  onRetryLoad,
  onCancel,
}: OverallAdoptionDialogProps) {
  const [selected, setSelected] = useState<Set<string>>(() =>
    serverPlan ? defaultSelectedPlanKeys(serverPlan) : new Set(),
  );
  const dialog = useRef<HTMLDivElement>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  useEscapeClose(true, onCancel);
  useModalFocus(dialog);
  useModalBackground(backdrop, dialog);

  const planKey = serverPlan
    ? `${serverPlan.scope}|${serverPlan.revision}|${serverPlan.plan_digest}|${serverPlan.changes.length}|${serverPlan.timeline_changes?.length ?? 0}`
    : "none";
  useEffect(() => {
    setSelected(serverPlan ? defaultSelectedPlanKeys(serverPlan) : new Set());
  }, [planKey]); // eslint-disable-line react-hooks/exhaustive-deps

  const serverRegionGroups = useMemo(
    () => (serverPlan ? groupServerPlanByRegion(serverPlan, regionsById) : []),
    [regionsById, serverPlan],
  );
  const serverTimelineGroup = useMemo(
    () => orderServerTimelineChanges(serverPlan?.timeline_changes),
    [serverPlan],
  );

  if (typeof document === "undefined") return null;

  const confirmToggle = (key: string) => {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const handleDismiss = (e: React.MouseEvent<HTMLDivElement>) => {
    if (e.target === e.currentTarget) onCancel();
  };

  const scopeLabel = serverPlan ? scopeLabelFor(serverPlan.scope) : "";
  const allItems = serverPlan ? allPlanChangeItems(serverPlan) : [];
  const totalChanges = allItems.length;
  const safeCount = allItems.filter(isPlanChangeDefaultSelected).length;
  const selectedChanges = allItems.filter((c) => selected.has(c.key));
  const selectedCount = selectedChanges.length;
  const selectedSafeCount = selectedChanges.filter(isPlanChangeDefaultSelected).length;
  const selectedOverrideCount = selectedChanges.filter((c) => c.state === "overrides").length;
  const selectedDormantCount = selectedChanges.filter((c) => c.state === "dormant").length;
  const isSafeOnlySelection =
    selectedSafeCount === safeCount && selectedOverrideCount === 0 && selectedDormantCount === 0;
  const isAllSelection = selectedCount === totalChanges && totalChanges > 0;
  const canApply = Boolean(serverPlan && canWrite && !busy && !loading && selectedCount > 0);

  return createPortal(
    <div
      ref={backdrop}
      className="uil-copy-dialog-backdrop"
      data-testid="uil-overall-adopt-backdrop"
      onClick={handleDismiss}
    >
      <div
        ref={dialog}
        className="uil-copy-dialog uil-adopt-dialog uil-overall-adopt-dialog outline-none"
        role="dialog"
        aria-modal="true"
        tabIndex={-1}
        data-testid="uil-overall-adopt-dialog"
        data-plan-mode="server"
        data-adopt-scope={serverPlan?.scope}
        data-adopt-digest={serverPlan?.plan_digest}
        data-adopt-revision={serverPlan?.revision}
        aria-label={t("settings-ui-layout.overall_adopt_title")}
      >
        <div className="uil-pop-header">
          <div className="uil-pop-title-group">
            <Icon name="spark" size={14} stroke={1.9} className="shrink-0 text-accent-ink" />
            <h3 className="uil-pop-title">{t("settings-ui-layout.overall_adopt_title")}</h3>
            {scopeLabel && <span className="uil-pop-scope-pill">{scopeLabel}</span>}
          </div>
          <button
            type="button"
            className="uil-float-close"
            data-testid="uil-overall-adopt-close"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={onCancel}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>

        <div className="uil-copy-dialog-body">
          {loading && !serverPlan ? (
            <div className="uil-copy-notice" role="status" data-testid="uil-overall-adopt-loading">
              <span>{t("settings-ui-layout.plan_loading")}</span>
            </div>
          ) : loadError && !serverPlan ? (
            <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-overall-adopt-load-error">
              <Icon name="warning" size={13} className="shrink-0" />
              <span>{loadError}</span>
              {onRetryLoad && (
                <button type="button" className="uil-subtle-btn ml-auto" onClick={onRetryLoad}>
                  {t("settings-ui-layout.plan_retry_btn")}
                </button>
              )}
            </div>
          ) : serverPlan ? (
            <>
              <div className="uil-preset-intro" data-testid="uil-overall-adopt-intro">
                <p className="uil-preset-intro-desc">
                  {t("settings-ui-layout.overall_adopt_scope_note", { scope: scopeLabel })}
                </p>
                <div className="uil-overall-adopt-quickbar" role="group" aria-label={t("settings-ui-layout.overall_adopt_quick_aria")}>
                  <button
                    type="button"
                    className="uil-overall-adopt-quick-btn"
                    data-testid="uil-overall-adopt-select-safe"
                    aria-pressed={isSafeOnlySelection}
                    disabled={busy || loading}
                    onClick={() => setSelected(defaultSelectedPlanKeys(serverPlan))}
                  >
                    {t("settings-ui-layout.overall_adopt_select_safe", { count: safeCount })}
                  </button>
                  <button
                    type="button"
                    className="uil-overall-adopt-quick-btn"
                    data-testid="uil-overall-adopt-select-all"
                    aria-pressed={isAllSelection}
                    disabled={busy || loading || totalChanges === 0}
                    onClick={() => setSelected(allPlanKeys(serverPlan))}
                  >
                    {t("settings-ui-layout.overall_adopt_select_all", { count: totalChanges })}
                  </button>
                </div>
              </div>

              {conflictNotice && (
                <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-overall-adopt-conflict-notice">
                  <Icon name="warning" size={13} className="shrink-0" />
                  <span>{conflictNotice}</span>
                </div>
              )}

              {totalChanges === 0 ? (
                <div className="uil-copy-notice" data-testid="uil-overall-adopt-noop">
                  <Icon name="check" size={13} className="shrink-0 text-accent-ink" />
                  <span>{t("settings-ui-layout.plan_already_up_to_date")}</span>
                </div>
              ) : (
                <div className="uil-adopt-groups" data-testid="uil-overall-adopt-regions">
                  {serverRegionGroups.map(({ regionId, regionDef, catalogById, changes, optInCount }) => (
                    <div key={regionId} className="uil-adopt-group" data-overall-adopt-region={regionId}>
                      <div className="uil-adopt-group-head uil-preset-group-head">
                        <span className="uil-preset-group-title">
                          {regionDef && (
                            <Icon name={regionDef.icon} size={12} stroke={1.85} className="shrink-0 text-ink-2" />
                          )}
                          <span>{regionDef ? t(regionDef.titleKey) : regionId}</span>
                        </span>
                        <span className="uil-preset-group-count">
                          {optInCount > 0
                            ? t("settings-ui-layout.overall_adopt_region_counts_custom", {
                                total: changes.length,
                                custom: optInCount,
                              })
                            : t("settings-ui-layout.copy_diff_count", { count: changes.length })}
                        </span>
                      </div>
                      <div className="uil-adopt-rows">
                        {changes.map((change) => (
                          <ServerPlanChangeRow
                            key={change.key}
                            plan={serverPlan}
                            change={change}
                            regionDef={regionDef}
                            catalogById={catalogById}
                            checked={selected.has(change.key)}
                            busy={busy || loading}
                            rowAttrPrefix="overall-adopt"
                            onToggle={confirmToggle}
                          />
                        ))}
                      </div>
                    </div>
                  ))}
                  {serverTimelineGroup.changes.length > 0 && (
                    <div className="uil-adopt-group" data-overall-adopt-timeline-group="true">
                      <div className="uil-adopt-group-head uil-preset-group-head">
                        <span className="uil-preset-group-title">
                          <Icon name="activity" size={12} stroke={1.85} className="shrink-0 text-ink-2" />
                          <span>{t("settings-ui-layout.scene_timeline")}</span>
                        </span>
                        <span className="uil-preset-group-count">
                          {serverTimelineGroup.optInCount > 0
                            ? t("settings-ui-layout.overall_adopt_region_counts_custom", {
                                total: serverTimelineGroup.changes.length,
                                custom: serverTimelineGroup.optInCount,
                              })
                            : t("settings-ui-layout.copy_diff_count", { count: serverTimelineGroup.changes.length })}
                        </span>
                      </div>
                      <div className="uil-adopt-rows">
                        {serverTimelineGroup.changes.map((change) => (
                          <ServerTimelinePlanChangeRow
                            key={change.key}
                            plan={serverPlan}
                            change={change}
                            checked={selected.has(change.key)}
                            busy={busy || loading}
                            rowAttrPrefix="overall-adopt"
                            onToggle={confirmToggle}
                          />
                        ))}
                      </div>
                    </div>
                  )}
                </div>
              )}

              {selectedOverrideCount > 0 && (
                <div className="uil-copy-notice uil-copy-notice-warn" data-testid="uil-overall-adopt-override-note">
                  <Icon name="info" size={13} className="shrink-0" />
                  <span>
                    {t("settings-ui-layout.overall_adopt_override_notice", { count: selectedOverrideCount })}
                  </span>
                </div>
              )}

              {selectedDormantCount > 0 && (
                <div className="uil-copy-notice uil-copy-notice-warn" data-testid="uil-overall-adopt-dormant-note">
                  <Icon name="info" size={13} className="shrink-0" />
                  <span>
                    {t("settings-ui-layout.plan_dormant_selected_notice", { count: selectedDormantCount })}
                  </span>
                </div>
              )}

              <div className="uil-restore-reassurance" data-testid="uil-overall-adopt-reassurance">
                <Icon name="undo" size={12} className="shrink-0" />
                <span>{t("settings-ui-layout.overall_adopt_reassurance")}</span>
              </div>
            </>
          ) : null}
        </div>

        <div className="uil-copy-dialog-footer">
          <span className="uil-adopt-selected-note" data-testid="uil-overall-adopt-selected-count">
            {t("settings-ui-layout.adopt_selected_count", {
              selected: selectedCount,
              total: totalChanges,
            })}
          </span>
          <div className="uil-copy-dialog-actions">
            <button
              type="button"
              className="uil-subtle-btn"
              data-testid="uil-overall-adopt-cancel"
              onClick={onCancel}
            >
              {t("settings-ui-layout.nav_group_cancel")}
            </button>
            <button
              type="button"
              className="uil-copy-confirm-btn"
              data-testid="uil-overall-adopt-confirm"
              disabled={!canApply}
              onClick={() => serverPlan && onConfirmServerPlan(serverPlan, selected)}
            >
              {busy
                ? t("settings-ui-layout.preset_applying")
                : t("settings-ui-layout.adopt_apply_selected", { count: selectedCount })}
            </button>
          </div>
        </div>
      </div>
    </div>,
    document.body,
  );
}
