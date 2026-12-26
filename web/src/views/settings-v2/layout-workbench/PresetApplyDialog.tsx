// Lazy-loaded Curated Layout Preset Preview & Confirmation Dialog (#36368 / #28869 / #42204).
// Renders server-computed diff plans (`ui_placements_plan_v1`) with checkboxes and submits opaque keys via `apply_plan`.
import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import {
  allPlanChangeItems,
  allPlanKeys,
  defaultSelectedPlanKeys,
  isPlanChangeDefaultSelected,
} from "../../../lib/ui-placements-edits";
import type { UIPlacementPlan, UIPlacementScope } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { useModalBackground } from "../../../ui/modal-background";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import {
  groupServerPlanByRegion,
  orderServerTimelineChanges,
  ServerPlanChangeRow,
  ServerTimelinePlanChangeRow,
} from "./ServerPlanChangeList";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export interface PresetApplyDialogProps {
  serverPlan: UIPlacementPlan | null;
  loading?: boolean;
  loadError?: string | null;
  scope?: UIPlacementScope;
  presetId?: string;
  canWrite: boolean;
  busy: boolean;
  conflictNotice: string | null;
  onConfirmServerPlan: (plan: UIPlacementPlan, selectedKeys: ReadonlySet<string>) => void;
  onRetryLoad?: () => void;
  onCancel: () => void;
}

export function PresetApplyDialog({
  serverPlan,
  loading = false,
  loadError = null,
  scope,
  presetId,
  canWrite,
  busy,
  conflictNotice,
  onConfirmServerPlan,
  onRetryLoad,
  onCancel,
}: PresetApplyDialogProps) {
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
    setSelected(serverPlan ? defaultSelectedPlanKeys(serverPlan) : new Set());
  }, [serverPlanKey]); // eslint-disable-line react-hooks/exhaustive-deps

  const serverGroupedChanges = useMemo(
    () => (serverPlan ? groupServerPlanByRegion(serverPlan) : []),
    [serverPlan],
  );
  const serverTimelineGroup = useMemo(
    () => orderServerTimelineChanges(serverPlan?.timeline_changes),
    [serverPlan],
  );

  if (typeof document === "undefined") return null;

  const handleDismiss = (e: React.MouseEvent<HTMLDivElement>) => {
    if (e.target === e.currentTarget) onCancel();
  };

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
