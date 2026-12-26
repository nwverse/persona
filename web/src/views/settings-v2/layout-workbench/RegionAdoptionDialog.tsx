// Lazy-loaded Single-Region Grouped Recommendation Preview & Adoption Dialog (#35732 / #28869 / #42204).
// Supports server-computed diff plans (`ui_placements_plan_v1`) and legacy local plans when absent.
import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import {
  buildGroupedAdoptOperations,
  defaultSelectedPlanKeys,
  isPlanChangeDefaultSelected,
  MAX_UI_PLACEMENT_CONFIRMED_LEAVES,
  MAX_UI_PLACEMENT_OPERATIONS,
  type RegionAdoptionChange,
  type RegionAdoptionPlan,
} from "../../../lib/ui-placements-edits";
import type { UIPlacementPlan } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { useModalBackground } from "../../../ui/modal-background";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import type { WorkbenchItemDef } from "../interface-layout-catalog";
import type { ResolvedWorkbenchRegion } from "../interface-layout-model";
import { adoptionChangeLabel, formatAdoptionValue } from "./adoption-format";
import { ServerPlanChangeRow } from "./ServerPlanChangeList";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export interface RegionAdoptionDialogProps {
  plan?: RegionAdoptionPlan;
  serverPlan?: UIPlacementPlan | null;
  resolved: ResolvedWorkbenchRegion;
  canWrite: boolean;
  busy: boolean;
  conflictNotice?: string | null;
  onConfirm?: (plan: RegionAdoptionPlan, selectedKeys: ReadonlySet<string>) => void;
  onConfirmServerPlan?: (plan: UIPlacementPlan, selectedKeys: ReadonlySet<string>) => void;
  onCancel: () => void;
  onDismiss?: () => void;
}

function defaultSelectionFor(plan: RegionAdoptionPlan): Set<string> {
  return new Set(plan.changes.filter((change) => change.defaultSelected).map((change) => change.key));
}

export function RegionAdoptionDialog({
  plan,
  serverPlan,
  resolved,
  canWrite,
  busy,
  conflictNotice = null,
  onConfirm,
  onConfirmServerPlan,
  onCancel,
  onDismiss,
}: RegionAdoptionDialogProps) {
  const useServer = serverPlan !== undefined;
  const [selected, setSelected] = useState<Set<string>>(() =>
    useServer
      ? (serverPlan ? defaultSelectedPlanKeys(serverPlan) : new Set())
      : (plan ? defaultSelectionFor(plan) : new Set()),
  );
  const dialog = useRef<HTMLDivElement>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  useEscapeClose(true, onCancel);
  useModalFocus(dialog);
  useModalBackground(backdrop, dialog);

  // Reset default selection whenever the underlying revision, digest, scope, or region changes (e.g. after conflict reread).
  const planKey = useServer
    ? (serverPlan ? `srv|${resolved.region.id}|${serverPlan.scope}|${serverPlan.revision}|${serverPlan.plan_digest}` : "srv|none")
    : (plan ? `loc|${plan.regionId}|${plan.scope}|${plan.revision}|${plan.recommendationDigest}` : "loc|none");
  useEffect(() => {
    if (useServer) {
      setSelected(serverPlan ? defaultSelectedPlanKeys(serverPlan) : new Set());
    } else if (plan) {
      setSelected(defaultSelectionFor(plan));
    }
  }, [planKey]); // eslint-disable-line react-hooks/exhaustive-deps

  const catalogById = useMemo(
    () => new Map<string, WorkbenchItemDef>(resolved.region.items.map((item) => [item.id as string, item])),
    [resolved.region.items],
  );
  const legacyBatch = useMemo(
    () => (!useServer && plan ? buildGroupedAdoptOperations(plan, selected) : null),
    [plan, selected, useServer],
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

  const areaTitle = t(resolved.region.titleKey);

  if (useServer) {
    if (!serverPlan) return null;
    const safeChanges = serverPlan.changes.filter(isPlanChangeDefaultSelected);
    const overrideChanges = serverPlan.changes.filter((c) => c.state === "overrides");
    const dormantChanges = serverPlan.changes.filter((c) => c.state === "dormant");
    const selectedChanges = serverPlan.changes.filter((c) => selected.has(c.key));
    const selectedCount = selectedChanges.length;
    const scopeLabel = scopeLabelFor(serverPlan.scope);
    const canApply = canWrite && !busy && selectedCount > 0;

    return createPortal(
      <div
        ref={backdrop}
        className="uil-copy-dialog-backdrop"
        data-testid="uil-adopt-dialog-backdrop"
        onClick={handleDismiss}
      >
        <div
          ref={dialog}
          className="uil-copy-dialog uil-adopt-dialog outline-none"
          role="dialog"
          aria-modal="true"
          tabIndex={-1}
          data-testid="uil-adopt-dialog"
          data-plan-mode="server"
          data-adopt-region={resolved.region.id}
          data-adopt-scope={serverPlan.scope}
          aria-label={t("settings-ui-layout.adopt_title", { area: areaTitle })}
        >
          <div className="uil-pop-header">
            <div className="uil-pop-title-group">
              <Icon name={resolved.region.icon} size={14} stroke={1.9} />
              <h3 className="uil-pop-title">{t("settings-ui-layout.adopt_title", { area: areaTitle })}</h3>
              <span className="uil-pop-scope-pill">{scopeLabel}</span>
            </div>
            <button
              type="button"
              className="uil-float-close"
              data-testid="uil-adopt-dialog-close"
              aria-label={t("settings-ui-layout.popover_close")}
              onClick={onCancel}
            >
              <Icon name="x" size={12} stroke={2.1} />
            </button>
          </div>

          <div className="uil-copy-dialog-body">
            {conflictNotice && (
              <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-adopt-conflict-notice">
                <Icon name="warning" size={13} className="shrink-0" />
                <span>{conflictNotice}</span>
              </div>
            )}

            <div className="uil-adopt-groups">
              {safeChanges.length > 0 && (
                <div className="uil-adopt-group" data-adopt-group="safe">
                  <div className="uil-adopt-group-head">
                    {t("settings-ui-layout.adopt_group_safe", { count: safeChanges.length })}
                  </div>
                  <div className="uil-adopt-rows">
                    {safeChanges.map((change) => (
                      <ServerPlanChangeRow
                        key={change.key}
                        plan={serverPlan}
                        change={change}
                        regionDef={resolved.region}
                        catalogById={catalogById}
                        checked={selected.has(change.key)}
                        busy={busy}
                        rowAttrPrefix="adopt"
                        onToggle={confirmToggle}
                      />
                    ))}
                  </div>
                </div>
              )}

              {overrideChanges.length > 0 && (
                <div className="uil-adopt-group" data-adopt-group="override">
                  <div className="uil-adopt-group-head uil-adopt-group-head-override">
                    {t("settings-ui-layout.adopt_group_override", { count: overrideChanges.length })}
                  </div>
                  <div className="uil-adopt-rows">
                    {overrideChanges.map((change) => (
                      <ServerPlanChangeRow
                        key={change.key}
                        plan={serverPlan}
                        change={change}
                        regionDef={resolved.region}
                        catalogById={catalogById}
                        checked={selected.has(change.key)}
                        busy={busy}
                        rowAttrPrefix="adopt"
                        onToggle={confirmToggle}
                      />
                    ))}
                  </div>
                </div>
              )}

              {dormantChanges.length > 0 && (
                <div className="uil-adopt-group" data-adopt-group="dormant">
                  <div className="uil-adopt-group-head uil-adopt-group-head-override">
                    {t("settings-ui-layout.plan_group_dormant", { count: dormantChanges.length })}
                  </div>
                  <div className="uil-adopt-rows">
                    {dormantChanges.map((change) => (
                      <ServerPlanChangeRow
                        key={change.key}
                        plan={serverPlan}
                        change={change}
                        regionDef={resolved.region}
                        catalogById={catalogById}
                        checked={selected.has(change.key)}
                        busy={busy}
                        rowAttrPrefix="adopt"
                        onToggle={confirmToggle}
                      />
                    ))}
                  </div>
                </div>
              )}
            </div>

            <div className="uil-restore-reassurance">
              <Icon name="info" size={12} className="shrink-0" />
              <span>{t("settings-ui-layout.adopt_reassurance")}</span>
            </div>
          </div>

          <div className="uil-copy-dialog-footer">
            <span className="uil-adopt-selected-note" data-testid="uil-adopt-selected-count">
              {t("settings-ui-layout.adopt_selected_count", {
                selected: selectedCount,
                total: serverPlan.changes.length,
              })}
            </span>
            <div className="uil-copy-dialog-actions">
              {onDismiss && (
                <button
                  type="button"
                  className="uil-subtle-btn"
                  data-testid="uil-adopt-dismiss"
                  disabled={busy}
                  onClick={onDismiss}
                >
                  {t("settings-ui-layout.overall_adopt_dismiss_btn")}
                </button>
              )}
              <button
                type="button"
                className="uil-subtle-btn"
                data-testid="uil-adopt-cancel"
                onClick={onCancel}
              >
                {t("settings-ui-layout.nav_group_cancel")}
              </button>
              <button
                type="button"
                className="uil-copy-confirm-btn"
                data-testid="uil-adopt-confirm"
                disabled={!canApply}
                onClick={() => onConfirmServerPlan?.(serverPlan, selected)}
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

  if (!plan || !legacyBatch) return null;

  const safeChanges = plan.changes.filter((change) => !change.overwritesUserOverride);
  const overrideChanges = plan.changes.filter((change) => change.overwritesUserOverride);
  const selectedCount = plan.changes.filter((change) => selected.has(change.key)).length;
  const scopeLabel = scopeLabelFor(plan.scope);
  const canApply = canWrite && !busy && selectedCount > 0 && !legacyBatch.exceedsLimit;

  const renderRow = (change: RegionAdoptionChange) => {
    const checked = selected.has(change.key);
    const meta = adoptionChangeLabel(change, catalogById);
    const beforeText = formatAdoptionValue(change, change.currentValue, resolved.region);
    const afterText = formatAdoptionValue(change, change.recommendedValue, resolved.region);
    return (
      <label
        key={change.key}
        className="uil-adopt-row"
        data-adopt-row={change.key}
        data-adopt-leaf={change.leaf}
        data-adopt-override={change.overwritesUserOverride ? "true" : "false"}
        data-checked={checked ? "true" : "false"}
      >
        <input
          type="checkbox"
          className="uil-adopt-checkbox"
          data-adopt-checkbox={change.key}
          checked={checked}
          disabled={busy}
          onChange={() => confirmToggle(change.key)}
        />
        <span className="uil-adopt-row-main">
          <span className="uil-adopt-row-title-line">
            <Icon name={meta.icon ?? resolved.region.icon} size={12} stroke={1.85} className="shrink-0 text-ink-2" />
            <span className="uil-adopt-row-name">{meta.title}</span>
            {meta.subtitle && <span className="uil-adopt-row-sub">{meta.subtitle}</span>}
            {change.overwritesUserOverride && (
              <span className="uil-adopt-custom-badge" data-adopt-custom-badge={change.key}>
                {t("settings-ui-layout.adopt_custom_badge")}
              </span>
            )}
          </span>
          <span className="uil-adopt-row-diff" data-adopt-diff={change.key}>
            <span className="uil-adopt-val-from">{beforeText}</span>
            <span className="uil-adopt-arrow" aria-hidden="true">→</span>
            <span className="uil-adopt-val-to">{afterText}</span>
          </span>
        </span>
      </label>
    );
  };

  return createPortal(
    <div
      ref={backdrop}
      className="uil-copy-dialog-backdrop"
      data-testid="uil-adopt-dialog-backdrop"
      onClick={handleDismiss}
    >
      <div
        ref={dialog}
        className="uil-copy-dialog uil-adopt-dialog outline-none"
        role="dialog"
        aria-modal="true"
        tabIndex={-1}
        data-testid="uil-adopt-dialog"
        data-adopt-region={plan.regionId}
        data-adopt-scope={plan.scope}
        aria-label={t("settings-ui-layout.adopt_title", { area: areaTitle })}
      >
        <div className="uil-pop-header">
          <div className="uil-pop-title-group">
            <Icon name={resolved.region.icon} size={14} stroke={1.9} />
            <h3 className="uil-pop-title">{t("settings-ui-layout.adopt_title", { area: areaTitle })}</h3>
            <span className="uil-pop-scope-pill">{scopeLabel}</span>
          </div>
          <button
            type="button"
            className="uil-float-close"
            data-testid="uil-adopt-dialog-close"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={onCancel}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>

        <div className="uil-copy-dialog-body">
          {legacyBatch.exceedsLimit && (
            <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-adopt-limit-warn">
              <Icon name="warning" size={13} className="shrink-0" />
              <span>
                {legacyBatch.limitReason === "max_confirmed_leaves"
                  ? t("settings-ui-layout.adopt_batch_limit_leaves", {
                      count: legacyBatch.confirmedCount,
                      limit: MAX_UI_PLACEMENT_CONFIRMED_LEAVES,
                    })
                  : t("settings-ui-layout.adopt_batch_limit_ops", {
                      count: legacyBatch.operations.length,
                      limit: MAX_UI_PLACEMENT_OPERATIONS,
                    })}
              </span>
            </div>
          )}

          <div className="uil-adopt-groups">
            {safeChanges.length > 0 && (
              <div className="uil-adopt-group" data-adopt-group="safe">
                <div className="uil-adopt-group-head">
                  {t("settings-ui-layout.adopt_group_safe", { count: safeChanges.length })}
                </div>
                <div className="uil-adopt-rows">
                  {safeChanges.map(renderRow)}
                </div>
              </div>
            )}

            {overrideChanges.length > 0 && (
              <div className="uil-adopt-group" data-adopt-group="override">
                <div className="uil-adopt-group-head uil-adopt-group-head-override">
                  {t("settings-ui-layout.adopt_group_override", { count: overrideChanges.length })}
                </div>
                <div className="uil-adopt-rows">
                  {overrideChanges.map(renderRow)}
                </div>
              </div>
            )}
          </div>

          <div className="uil-restore-reassurance">
            <Icon name="info" size={12} className="shrink-0" />
            <span>{t("settings-ui-layout.adopt_reassurance")}</span>
          </div>
        </div>

        <div className="uil-copy-dialog-footer">
          <span className="uil-adopt-selected-note" data-testid="uil-adopt-selected-count">
            {t("settings-ui-layout.adopt_selected_count", {
              selected: selectedCount,
              total: plan.changes.length,
            })}
          </span>
          <div className="uil-copy-dialog-actions">
            {onDismiss && (
              <button
                type="button"
                className="uil-subtle-btn"
                data-testid="uil-adopt-dismiss"
                disabled={busy}
                onClick={onDismiss}
              >
                {t("settings-ui-layout.overall_adopt_dismiss_btn")}
              </button>
            )}
            <button
              type="button"
              className="uil-subtle-btn"
              data-testid="uil-adopt-cancel"
              onClick={onCancel}
            >
              {t("settings-ui-layout.nav_group_cancel")}
            </button>
            <button
              type="button"
              className="uil-copy-confirm-btn"
              data-testid="uil-adopt-confirm"
              disabled={!canApply}
              onClick={() => onConfirm?.(plan, selected)}
            >
              {t("settings-ui-layout.adopt_apply_selected", { count: selectedCount })}
            </button>
          </div>
        </div>
      </div>
    </div>,
    document.body,
  );
}
