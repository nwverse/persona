// Lazy-loaded Curated Layout Preset Preview & Confirmation Dialog (#36368 / #28869 / #42204).
// Supports server-computed diff plans (`ui_placements_plan_v1` with checkboxes + `apply_plan`) and legacy local plans when absent.
import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import {
  allPlanChangeItems,
  allPlanKeys,
  defaultSelectedPlanKeys,
  isPlanChangeDefaultSelected,
  type PresetApplyChange,
  type PresetApplyPlan,
} from "../../../lib/ui-placements-edits";
import type { UIPlacementPlan, UIPlacementScope } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { useModalBackground } from "../../../ui/modal-background";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import {
  getWorkbenchRegion,
  type WorkbenchItemDef,
  type WorkbenchRegionDef,
} from "../interface-layout-catalog";
import {
  groupServerPlanByRegion,
  orderServerTimelineChanges,
  ServerPlanChangeRow,
  ServerTimelinePlanChangeRow,
} from "./ServerPlanChangeList";
import { scopeLabelFor } from "./useWorkbenchNavigation";
import { formatLimitTextFor, visibilityLabelFor } from "./workbenchFormatters";

export interface PresetApplyDialogProps {
  plan?: PresetApplyPlan;
  serverPlan?: UIPlacementPlan | null;
  loading?: boolean;
  loadError?: string | null;
  scope?: UIPlacementScope;
  presetId?: string;
  canWrite: boolean;
  busy: boolean;
  conflictNotice: string | null;
  onConfirm?: (plan: PresetApplyPlan) => void;
  onConfirmServerPlan?: (plan: UIPlacementPlan, selectedKeys: ReadonlySet<string>) => void;
  onRetryLoad?: () => void;
  onCancel: () => void;
}

function formatPresetValue(
  change: PresetApplyChange,
  value: string | undefined,
  region: WorkbenchRegionDef | undefined,
): string {
  if (value === undefined) {
    if (change.leaf === "limit") {
      return region ? formatLimitTextFor(region, undefined) : t("settings-ui-layout.limit_unlimited");
    }
    return t("settings-ui-layout.adopt_value_unadopted");
  }
  if (change.leaf === "visibility" && (value === "pinned" || value === "more" || value === "hidden")) {
    return region ? visibilityLabelFor(region, value, change.entryId) : t(`settings-ui-layout.vis_${value}`);
  }
  if (change.leaf === "limit") {
    const parsed = Number(value);
    if (!Number.isNaN(parsed)) {
      return region ? formatLimitTextFor(region, parsed) : t("settings-ui-layout.limit_unit", { count: parsed });
    }
  }
  return value;
}

function presetChangeMeta(
  change: PresetApplyChange,
  region: WorkbenchRegionDef | undefined,
  itemsById: ReadonlyMap<string, WorkbenchItemDef>,
): { title: string; icon?: WorkbenchItemDef["icon"] } {
  if (change.leaf === "limit") {
    return {
      title: region?.limitConfig?.labelKey ? t(region.limitConfig.labelKey) : t("settings-ui-layout.adopt_field_limit"),
    };
  }
  if (change.entryId) {
    const def = itemsById.get(change.entryId);
    return {
      title: def ? t(def.titleKey) : change.entryId,
      icon: def?.icon,
    };
  }
  return { title: change.leaf };
}

export function PresetApplyDialog({
  plan,
  serverPlan,
  loading = false,
  loadError = null,
  scope,
  presetId,
  canWrite,
  busy,
  conflictNotice,
  onConfirm,
  onConfirmServerPlan,
  onRetryLoad,
  onCancel,
}: PresetApplyDialogProps) {
  const useServer = serverPlan !== undefined;
  const [selected, setSelected] = useState<Set<string>>(() =>
    serverPlan ? defaultSelectedPlanKeys(serverPlan) : new Set(),
  );
  const dialog = useRef<HTMLDivElement>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  useEscapeClose(true, onCancel);
  useModalFocus(dialog);
  useModalBackground(backdrop, dialog);

  const serverPlanKey = serverPlan
    ? `${serverPlan.scope}|${serverPlan.revision}|${serverPlan.plan_digest}|${serverPlan.changes.length}|${serverPlan.timeline_changes?.length ?? 0}`
    : "none";
  useEffect(() => {
    if (useServer) {
      setSelected(serverPlan ? defaultSelectedPlanKeys(serverPlan) : new Set());
    }
  }, [serverPlanKey, useServer]); // eslint-disable-line react-hooks/exhaustive-deps

  const serverGroupedChanges = useMemo(
    () => (serverPlan ? groupServerPlanByRegion(serverPlan) : []),
    [serverPlan],
  );
  const serverTimelineGroup = useMemo(
    () => orderServerTimelineChanges(serverPlan?.timeline_changes),
    [serverPlan],
  );

  const legacyGroupedChanges = useMemo(() => {
    if (useServer || !plan) return [];
    const order: string[] = [];
    const byRegion = new Map<string, PresetApplyChange[]>();
    for (const change of plan.changes) {
      const list = byRegion.get(change.regionId);
      if (list) list.push(change);
      else {
        order.push(change.regionId);
        byRegion.set(change.regionId, [change]);
      }
    }
    return order.map((regionId) => {
      const region = getWorkbenchRegion(regionId);
      const itemsById = new Map<string, WorkbenchItemDef>(
        (region?.items ?? []).map((item) => [item.id as string, item]),
      );
      return {
        regionId,
        region,
        itemsById,
        changes: byRegion.get(regionId)!,
      };
    });
  }, [plan, useServer]);

  if (typeof document === "undefined") return null;

  const handleDismiss = (e: React.MouseEvent<HTMLDivElement>) => {
    if (e.target === e.currentTarget) onCancel();
  };

  if (useServer) {
    const activeScope = serverPlan?.scope ?? scope;
    const scopeLabel = activeScope ? scopeLabelFor(activeScope) : "";
    const activePresetId = serverPlan?.source.preset_id ?? presetId ?? "";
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
    const hasChanges = totalChanges > 0;
    const canApply = Boolean(serverPlan && canWrite && !busy && !loading && selectedCount > 0);

    const toggleKey = (key: string) => {
      setSelected((prev) => {
        const next = new Set(prev);
        if (next.has(key)) next.delete(key);
        else next.add(key);
        return next;
      });
    };

    return createPortal(
      <div
        ref={backdrop}
        className="uil-copy-dialog-backdrop"
        data-testid="uil-preset-dialog-backdrop"
        onClick={handleDismiss}
      >
        <div
          ref={dialog}
          className="uil-copy-dialog uil-adopt-dialog uil-preset-dialog outline-none"
          role="dialog"
          aria-modal="true"
          tabIndex={-1}
          data-testid="uil-preset-dialog"
          data-plan-mode="server"
          data-preset-id={activePresetId}
          data-preset-scope={activeScope}
          data-preset-revision={serverPlan?.revision}
          data-preset-digest={serverPlan?.plan_digest}
          aria-label={t("settings-ui-layout.preset_compact_focus_title")}
        >
          <div className="uil-pop-header">
            <div className="uil-pop-title-group">
              <Icon name="sparkles" size={14} stroke={1.9} />
              <h3 className="uil-pop-title">{t("settings-ui-layout.preset_compact_focus_title")}</h3>
              {scopeLabel && <span className="uil-pop-scope-pill">{scopeLabel}</span>}
            </div>
            <button
              type="button"
              className="uil-float-close"
              data-testid="uil-preset-dialog-close"
              aria-label={t("settings-ui-layout.popover_close")}
              onClick={onCancel}
            >
              <Icon name="x" size={12} stroke={2.1} />
            </button>
          </div>

          <div className="uil-copy-dialog-body">
            <div className="uil-preset-intro" data-testid="uil-preset-intro">
              <p className="uil-preset-intro-desc">{t("settings-ui-layout.preset_compact_focus_desc")}</p>
              {scopeLabel && (
                <p className="uil-preset-intro-scope">
                  {t("settings-ui-layout.preset_compact_focus_scope_note", { scope: scopeLabel })}
                </p>
              )}
              {serverPlan && hasChanges && (
                <div className="uil-overall-adopt-quickbar" role="group" aria-label={t("settings-ui-layout.overall_adopt_quick_aria")}>
                  <button
                    type="button"
                    className="uil-overall-adopt-quick-btn"
                    data-testid="uil-preset-select-safe"
                    aria-pressed={isSafeOnlySelection}
                    disabled={busy || loading}
                    onClick={() => setSelected(defaultSelectedPlanKeys(serverPlan))}
                  >
                    {t("settings-ui-layout.overall_adopt_select_safe", { count: safeCount })}
                  </button>
                  <button
                    type="button"
                    className="uil-overall-adopt-quick-btn"
                    data-testid="uil-preset-select-all"
                    aria-pressed={isAllSelection}
                    disabled={busy || loading}
                    onClick={() => setSelected(allPlanKeys(serverPlan))}
                  >
                    {t("settings-ui-layout.overall_adopt_select_all", { count: totalChanges })}
                  </button>
                </div>
              )}
            </div>

            {conflictNotice && (
              <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-preset-conflict-notice">
                <Icon name="warning" size={13} className="shrink-0" />
                <span>{conflictNotice}</span>
              </div>
            )}

            {loading && !serverPlan ? (
              <div className="uil-copy-notice" role="status" data-testid="uil-preset-loading">
                <span>{t("settings-ui-layout.plan_loading")}</span>
              </div>
            ) : loadError && !serverPlan ? (
              <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-preset-load-error">
                <Icon name="warning" size={13} className="shrink-0" />
                <span>{loadError}</span>
                {onRetryLoad && (
                  <button type="button" className="uil-subtle-btn ml-auto" onClick={onRetryLoad}>
                    {t("settings-ui-layout.plan_retry_btn")}
                  </button>
                )}
              </div>
            ) : serverPlan && !hasChanges ? (
              <div className="uil-copy-notice" data-testid="uil-preset-noop">
                <Icon name="check" size={13} className="shrink-0 text-accent-ink" />
                <span>{t("settings-ui-layout.preset_already_matched")}</span>
              </div>
            ) : serverPlan ? (
              <>
                <div className="uil-adopt-groups" data-testid="uil-preset-diff-groups">
                  {serverGroupedChanges.map(({ regionId, regionDef, catalogById, changes }) => (
                    <div key={regionId} className="uil-adopt-group" data-preset-region={regionId}>
                      <div className="uil-adopt-group-head uil-preset-group-head">
                        <span className="uil-preset-group-title">
                          {regionDef && (
                            <Icon name={regionDef.icon} size={12} stroke={1.85} className="shrink-0 text-ink-2" />
                          )}
                          <span>{regionDef ? t(regionDef.titleKey) : regionId}</span>
                        </span>
                        <span className="uil-preset-group-count">
                          {t("settings-ui-layout.copy_diff_count", { count: changes.length })}
                        </span>
                      </div>
                      <div className="uil-adopt-rows" role="list">
                        {changes.map((change) => (
                          <ServerPlanChangeRow
                            key={change.key}
                            plan={serverPlan}
                            change={change}
                            regionDef={regionDef}
                            catalogById={catalogById}
                            checked={selected.has(change.key)}
                            busy={busy || loading}
                            rowAttrPrefix="preset"
                            onToggle={toggleKey}
                          />
                        ))}
                      </div>
                    </div>
                  ))}
                  {serverTimelineGroup.changes.length > 0 && (
                    <div className="uil-adopt-group" data-preset-timeline-group="true">
                      <div className="uil-adopt-group-head uil-preset-group-head">
                        <span className="uil-preset-group-title">
                          <Icon name="activity" size={12} stroke={1.85} className="shrink-0 text-ink-2" />
                          <span>{t("settings-ui-layout.scene_timeline")}</span>
                        </span>
                        <span className="uil-preset-group-count">
                          {t("settings-ui-layout.copy_diff_count", { count: serverTimelineGroup.changes.length })}
                        </span>
                      </div>
                      <div className="uil-adopt-rows" role="list">
                        {serverTimelineGroup.changes.map((change) => (
                          <ServerTimelinePlanChangeRow
                            key={change.key}
                            plan={serverPlan}
                            change={change}
                            checked={selected.has(change.key)}
                            busy={busy || loading}
                            rowAttrPrefix="preset"
                            onToggle={toggleKey}
                          />
                        ))}
                      </div>
                    </div>
                  )}
                </div>

                {selectedOverrideCount > 0 && (
                  <div className="uil-copy-notice uil-copy-notice-warn" data-testid="uil-preset-override-note">
                    <Icon name="info" size={13} className="shrink-0" />
                    <span>
                      {t("settings-ui-layout.preset_override_notice", { count: selectedOverrideCount })}
                    </span>
                  </div>
                )}

                {selectedDormantCount > 0 && (
                  <div className="uil-copy-notice uil-copy-notice-warn" data-testid="uil-preset-dormant-note">
                    <Icon name="info" size={13} className="shrink-0" />
                    <span>
                      {t("settings-ui-layout.plan_dormant_selected_notice", { count: selectedDormantCount })}
                    </span>
                  </div>
                )}

                <div className="uil-restore-reassurance" data-testid="uil-preset-undo-reassurance">
                  <Icon name="undo" size={12} className="shrink-0" />
                  <span>{t("settings-ui-layout.preset_undo_reassurance")}</span>
                </div>
              </>
            ) : null}
          </div>

          <div className="uil-copy-dialog-footer">
            <span className="uil-adopt-selected-note" data-testid="uil-preset-change-count">
              {hasChanges
                ? t("settings-ui-layout.adopt_selected_count", {
                    selected: selectedCount,
                    total: totalChanges,
                  })
                : t("settings-ui-layout.preset_matched_short")}
            </span>
            <div className="uil-copy-dialog-actions">
              <button
                type="button"
                className="uil-subtle-btn"
                data-testid="uil-preset-cancel"
                onClick={onCancel}
              >
                {t("settings-ui-layout.nav_group_cancel")}
              </button>
              <button
                type="button"
                className="uil-copy-confirm-btn"
                data-testid="uil-preset-confirm"
                disabled={!canApply}
                onClick={() => serverPlan && onConfirmServerPlan?.(serverPlan, selected)}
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

  if (!plan) return null;

  const scopeLabel = scopeLabelFor(plan.scope);
  const hasChanges = plan.changes.length > 0;
  const canApply = canWrite && !busy && hasChanges;

  return createPortal(
    <div
      ref={backdrop}
      className="uil-copy-dialog-backdrop"
      data-testid="uil-preset-dialog-backdrop"
      onClick={handleDismiss}
    >
      <div
        ref={dialog}
        className="uil-copy-dialog uil-adopt-dialog uil-preset-dialog outline-none"
        role="dialog"
        aria-modal="true"
        tabIndex={-1}
        data-testid="uil-preset-dialog"
        data-preset-id={plan.presetId}
        data-preset-scope={plan.scope}
        data-preset-revision={plan.revision}
        aria-label={t("settings-ui-layout.preset_compact_focus_title")}
      >
        <div className="uil-pop-header">
          <div className="uil-pop-title-group">
            <Icon name="sparkles" size={14} stroke={1.9} />
            <h3 className="uil-pop-title">{t("settings-ui-layout.preset_compact_focus_title")}</h3>
            <span className="uil-pop-scope-pill">{scopeLabel}</span>
          </div>
          <button
            type="button"
            className="uil-float-close"
            data-testid="uil-preset-dialog-close"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={onCancel}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>

        <div className="uil-copy-dialog-body">
          <div className="uil-preset-intro" data-testid="uil-preset-intro">
            <p className="uil-preset-intro-desc">{t("settings-ui-layout.preset_compact_focus_desc")}</p>
            <p className="uil-preset-intro-scope">
              {t("settings-ui-layout.preset_compact_focus_scope_note", { scope: scopeLabel })}
            </p>
          </div>

          {conflictNotice && (
            <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-preset-conflict-notice">
              <Icon name="warning" size={13} className="shrink-0" />
              <span>{conflictNotice}</span>
            </div>
          )}

          {!hasChanges ? (
            <div className="uil-copy-notice" data-testid="uil-preset-noop">
              <Icon name="check" size={13} className="shrink-0 text-accent-ink" />
              <span>{t("settings-ui-layout.preset_already_matched")}</span>
            </div>
          ) : (
            <>
              <div className="uil-adopt-groups" data-testid="uil-preset-diff-groups">
                {legacyGroupedChanges.map(({ regionId, region, itemsById, changes }) => (
                  <div key={regionId} className="uil-adopt-group" data-preset-region={regionId}>
                    <div className="uil-adopt-group-head uil-preset-group-head">
                      <span className="uil-preset-group-title">
                        {region && <Icon name={region.icon} size={12} stroke={1.85} className="shrink-0 text-ink-2" />}
                        <span>{region ? t(region.titleKey) : regionId}</span>
                      </span>
                      <span className="uil-preset-group-count">
                        {t("settings-ui-layout.copy_diff_count", { count: changes.length })}
                      </span>
                    </div>
                    <div className="uil-adopt-rows" role="list">
                      {changes.map((change) => {
                        const meta = presetChangeMeta(change, region, itemsById);
                        const beforeText = formatPresetValue(change, change.currentValue, region);
                        const afterText = formatPresetValue(change, change.targetValue, region);
                        return (
                          <div
                            key={change.key}
                            className="uil-adopt-row uil-preset-row"
                            role="listitem"
                            data-preset-row={change.key}
                            data-preset-leaf={change.leaf}
                            data-preset-target-scope={change.targetScope}
                            data-preset-override={change.overwritesUserOverride ? "true" : "false"}
                          >
                            <span className="uil-adopt-row-main">
                              <span className="uil-adopt-row-title-line">
                                <Icon
                                  name={meta.icon ?? region?.icon ?? "sparkles"}
                                  size={12}
                                  stroke={1.85}
                                  className="shrink-0 text-ink-2"
                                />
                                <span className="uil-adopt-row-name">{meta.title}</span>
                                {change.isGlobalProductSwitch && (
                                  <span
                                    className="uil-preset-global-badge"
                                    data-preset-global-badge={change.key}
                                  >
                                    {t("settings-ui-layout.preset_global_badge")}
                                  </span>
                                )}
                                {change.overwritesUserOverride && (
                                  <span
                                    className="uil-adopt-custom-badge"
                                    data-preset-override-badge={change.key}
                                  >
                                    {t("settings-ui-layout.preset_custom_override_badge")}
                                  </span>
                                )}
                              </span>
                              <span className="uil-adopt-row-diff" data-preset-diff={change.key}>
                                <span className="uil-adopt-val-from">{beforeText}</span>
                                <span className="uil-adopt-arrow" aria-hidden="true">→</span>
                                <span className="uil-adopt-val-to">{afterText}</span>
                              </span>
                            </span>
                          </div>
                        );
                      })}
                    </div>
                  </div>
                ))}
              </div>

              {plan.overrideCount > 0 && (
                <div className="uil-copy-notice uil-copy-notice-warn" data-testid="uil-preset-override-note">
                  <Icon name="info" size={13} className="shrink-0" />
                  <span>
                    {t("settings-ui-layout.preset_override_notice", { count: plan.overrideCount })}
                  </span>
                </div>
              )}

              <div className="uil-restore-reassurance" data-testid="uil-preset-undo-reassurance">
                <Icon name="undo" size={12} className="shrink-0" />
                <span>{t("settings-ui-layout.preset_undo_reassurance")}</span>
              </div>
            </>
          )}
        </div>

        <div className="uil-copy-dialog-footer">
          <span className="uil-adopt-selected-note" data-testid="uil-preset-change-count">
            {hasChanges
              ? t("settings-ui-layout.preset_changes_count", { count: plan.changes.length })
              : t("settings-ui-layout.preset_matched_short")}
          </span>
          <div className="uil-copy-dialog-actions">
            <button
              type="button"
              className="uil-subtle-btn"
              data-testid="uil-preset-cancel"
              onClick={onCancel}
            >
              {t("settings-ui-layout.nav_group_cancel")}
            </button>
            <button
              type="button"
              className="uil-copy-confirm-btn"
              data-testid="uil-preset-confirm"
              disabled={!canApply}
              onClick={() => onConfirm?.(plan)}
            >
              {busy
                ? t("settings-ui-layout.preset_applying")
                : t("settings-ui-layout.preset_apply_btn")}
            </button>
          </div>
        </div>
      </div>
    </div>,
    document.body,
  );
}
