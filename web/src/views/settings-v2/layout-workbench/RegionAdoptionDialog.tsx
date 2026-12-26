// Lazy-loaded Single-Region Grouped Recommendation Preview & Adoption Dialog (#35732 / #28869 / #42204).
// Renders server-computed diff plans (`ui_placements_plan_v1`) and submits opaque keys via `apply_plan`.
import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import { defaultSelectedPlanKeys, isPlanChangeDefaultSelected } from "../../../lib/ui-placements-edits";
import type { UIPlacementPlan } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { useModalBackground } from "../../../ui/modal-background";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import type { WorkbenchItemDef } from "../interface-layout-catalog";
import type { ResolvedWorkbenchRegion } from "../interface-layout-model";
import { ServerPlanChangeRow } from "./ServerPlanChangeList";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export interface RegionAdoptionDialogProps {
  serverPlan: UIPlacementPlan;
  resolved: ResolvedWorkbenchRegion;
  canWrite: boolean;
  busy: boolean;
  conflictNotice?: string | null;
  onConfirmServerPlan: (plan: UIPlacementPlan, selectedKeys: ReadonlySet<string>) => void;
  onCancel: () => void;
  onDismiss?: () => void;
}

export function RegionAdoptionDialog({
  serverPlan,
  resolved,
  canWrite,
  busy,
  conflictNotice = null,
  onConfirmServerPlan,
  onCancel,
  onDismiss,
}: RegionAdoptionDialogProps) {
  const [selected, setSelected] = useState<Set<string>>(() => defaultSelectedPlanKeys(serverPlan));
  const dialog = useRef<HTMLDivElement>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  useEscapeClose(true, onCancel);
  useModalFocus(dialog);
  useModalBackground(backdrop, dialog);

  const planKey = `${resolved.region.id}|${serverPlan.scope}|${serverPlan.revision}|${serverPlan.plan_digest}`;
  useEffect(() => {
    setSelected(defaultSelectedPlanKeys(serverPlan));
  }, [planKey]); // eslint-disable-line react-hooks/exhaustive-deps

  const catalogById = useMemo(
    () => new Map<string, WorkbenchItemDef>(resolved.region.items.map((item) => [item.id as string, item])),
    [resolved.region.items],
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
  const safeChanges = serverPlan.changes.filter(isPlanChangeDefaultSelected);
  const overrideChanges = serverPlan.changes.filter((c) => c.state === "overrides");
  const dormantChanges = serverPlan.changes.filter((c) => c.state === "dormant");
  const selectedCount = serverPlan.changes.filter((c) => selected.has(c.key)).length;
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
              onClick={() => onConfirmServerPlan(serverPlan, selected)}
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
