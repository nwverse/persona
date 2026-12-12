// Two-row studio workbench topbar (Region Picker, Scene rail, Scope/Copy/History/Restore, Zoom & X-Ray).
import { t } from "../../../i18n";
import type { UIPlacementScope } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { setTheme } from "../../theme";
import { WORKBENCH_DOMAINS } from "../interface-layout-catalog";
import { COPY_TARGET_OPTIONS, resolveEffectiveScope } from "../interface-layout-model";
import { HistoryPopover } from "./HistoryPopover";
import { RestoreAllDialog } from "./RestoreAllDialog";
import { MAX_SCALE, MIN_SCALE } from "./useStageScale";
import type { WorkbenchController } from "./useWorkbenchController";
import { scopeLabelFor } from "./useWorkbenchNavigation";

const WORKBENCH_SCENES = ["chat", "files", "terminal", "inbox", "overview", "tasks", "agents"] as const;

export interface WorkbenchToolbarProps {
  controller: WorkbenchController;
  previewDark: boolean;
  effectiveScale: number;
  zoomPercent: number;
  isViewModified: boolean;
  onStepZoom: (direction: -1 | 1) => void;
  onResetView: () => void;
}

export function WorkbenchToolbar({
  controller,
  previewDark,
  effectiveScale,
  zoomPercent,
  isViewModified,
  onStepZoom,
  onResetView,
}: WorkbenchToolbarProps) {
  const { navigation, layout, restore, status, history, edits } = controller;
  const {
    formFactor,
    setFormFactor,
    scopeMode,
    selectScope,
    effectiveScope,
    scene,
    setScene,
    fullscreen,
    setFullscreen,
    inspectorOpen,
    setInspectorOpen,
    showHidden,
    setShowHidden,
    focusRegion,
  } = navigation;
  const {
    toggleMenu,
    closeMenu,
    locateRef,
    scopeRef,
    copyRef,
    historyRef,
    restoreRef,
    locateOpen,
    scopeMenuOpen,
    copyMenuOpen,
    historyOpen,
    historyAlignRight,
    confirmClearHistory,
    setConfirmClearHistory,
    restoreOpen,
    restoreAlignRight,
  } = navigation.toolbar;
  const { assistantName, activeRegion, visibleRegions, totalHiddenCount } = layout;
  const {
    resetPlan,
    openRestoreDialog,
    canConfirmRestoreAll,
    restoreIncludePrivate,
    setRestoreIncludePrivate,
    restoreIncludeSidebar,
    setRestoreIncludeSidebar,
    restoreIncludeOverview,
    setRestoreIncludeOverview,
    handleConfirmRestoreAll,
    handleRollbackSnapshot,
  } = restore;
  const { canWritePlacements, busy } = status;
  const { historyEntries, currentPayloadFingerprint, clearHistory, removeHistoryEntry } = history;
  const { handleCopyToScope } = edits;

  const copyTargets = COPY_TARGET_OPTIONS.filter((opt) => opt.scope !== effectiveScope);

  return (
    <div className="uil-workbench-topbar" data-testid="uil-workbench-topbar">
      {/* Row 1 — Primary Navigation & Canvas Entry */}
      <div className="uil-topbar-row uil-topbar-row-primary" data-testid="uil-topbar-row-primary">
        <div className="uil-topbar-primary-left">
          {/* Active Region Picker */}
          <div className="uil-locate-wrap" ref={locateRef}>
            <button
              type="button"
              className="uil-region-trigger"
              data-testid="uil-locate-trigger"
              aria-expanded={locateOpen}
              aria-haspopup="listbox"
              onClick={() => toggleMenu("locate")}
            >
              <Icon name={activeRegion.icon} size={13} stroke={1.9} />
              <span className="uil-region-trigger-label">{t(activeRegion.titleKey)}</span>
              <span className="uil-region-trigger-count">{visibleRegions.length}</span>
              <Icon name="chevron" size={11} stroke={2} />
            </button>
            {locateOpen && (
              <div className="uil-locate-menu" role="listbox" aria-label={t("settings-ui-layout.locate_area")}>
                {WORKBENCH_DOMAINS.map((domain) => {
                  const domainRegions = visibleRegions.filter(({ region }) => region.domain === domain.id);
                  if (!domainRegions.length) return null;
                  return (
                    <div key={domain.id} className="uil-locate-group">
                      <div className="uil-locate-group-label">{t(domain.titleKey)}</div>
                      {domainRegions.map(({ region }) => {
                        const isCurrent = region.id === activeRegion.id;
                        return (
                          <button
                            key={region.id}
                            type="button"
                            role="option"
                            aria-selected={isCurrent}
                            data-active={isCurrent ? "true" : undefined}
                            data-locate-slot={region.id}
                            className="uil-locate-item"
                            onClick={() => focusRegion(region.id, { scrollFeed: true })}
                          >
                            <Icon name={region.icon} size={13} stroke={1.8} />
                            <span className="uil-locate-item-label">{t(region.titleKey)}</span>
                            {isCurrent && <Icon name="check" size={12} stroke={2.2} />}
                          </button>
                        );
                      })}
                    </div>
                  );
                })}
              </div>
            )}
          </div>

          <span className="uil-divider" aria-hidden="true" />

          {/* Scene switcher rail */}
          <div className="uil-scene-tabs" role="group" aria-label={t("settings-ui-layout.scene_group_aria")}>
            {WORKBENCH_SCENES.map((sc) => (
              <button
                key={sc}
                type="button"
                className="uil-scene-tab"
                data-scene-btn={sc}
                aria-pressed={scene === sc}
                onClick={() => setScene(sc)}
              >
                {t(`settings-ui-layout.scene_${sc}`)}
              </button>
            ))}
          </div>
        </div>

        <div className="uil-topbar-primary-right">
          {/* Live theme toggle */}
          <button
            type="button"
            className="uil-icon-btn"
            data-testid="uil-theme-toggle"
            aria-label={t(previewDark ? "settings-ui-layout.theme_preview_dark" : "settings-ui-layout.theme_preview_light")}
            title={t(previewDark ? "settings-ui-layout.theme_preview_dark" : "settings-ui-layout.theme_preview_light")}
            onClick={() => setTheme(previewDark ? "light" : "dark")}
          >
            <Icon name={previewDark ? "sun" : "moon"} size={14} />
          </button>

          {/* Fullscreen right inspector collapse/expand toggle */}
          {fullscreen && (
            <button
              type="button"
              className="uil-icon-btn"
              data-testid="uil-inspector-toggle"
              data-active={inspectorOpen ? "true" : undefined}
              aria-pressed={inspectorOpen}
              aria-label={t("settings-ui-layout.inspector_toggle")}
              title={t("settings-ui-layout.inspector_toggle")}
              onClick={() => setInspectorOpen((v) => !v)}
            >
              <Icon name="sidebar" size={14} />
            </button>
          )}

          {/* Fullscreen workbench toggle */}
          <button
            type="button"
            className="uil-fullscreen-btn"
            data-testid="uil-fullscreen-toggle"
            data-active={fullscreen ? "true" : undefined}
            onClick={() => setFullscreen((f) => !f)}
          >
            <Icon name={fullscreen ? "x" : "expand"} size={13} />
            <span>{t(fullscreen ? "settings-ui-layout.fullscreen_exit" : "settings-ui-layout.fullscreen_enter")}</span>
          </button>
        </div>
      </div>

      {/* Row 2 — Scope Context & Canvas Inspection */}
      <div className="uil-topbar-row uil-topbar-row-secondary" data-testid="uil-topbar-row-secondary">
        <div className="uil-topbar-secondary-left">
          <div className="uil-topbar-scope-group">
            {/* Form-factor perspective switch */}
            <div className="uil-seg" role="group" aria-label={t("settings-ui-layout.form_factor_aria")}>
              <button
                type="button"
                className="uil-seg-btn"
                data-form-btn="regular"
                aria-pressed={formFactor === "regular"}
                onClick={() => setFormFactor("regular")}
              >
                <Icon name="monitor" size={12} />
                <span>{t("settings-ui-layout.form_desktop")}</span>
              </button>
              <button
                type="button"
                className="uil-seg-btn"
                data-form-btn="compact"
                aria-pressed={formFactor === "compact"}
                onClick={() => setFormFactor("compact")}
              >
                <Icon name="phone" size={12} />
                <span>{t("settings-ui-layout.form_phone")}</span>
              </button>
            </div>

            {/* Option A Active Scope Selector */}
            <div className="uil-locate-wrap" ref={scopeRef}>
              <button
                type="button"
                className="uil-scope-trigger"
                data-testid="uil-scope-trigger"
                data-active-scope={effectiveScope}
                aria-expanded={scopeMenuOpen}
                aria-haspopup="listbox"
                title={t("settings-ui-layout.scope_hint")}
                onClick={() => toggleMenu("scope")}
              >
                <Icon name="layers" size={12} />
                <span>{scopeLabelFor(effectiveScope)}</span>
                <Icon name="chevron" size={10} stroke={2} />
              </button>
              {scopeMenuOpen && (
                <div className="uil-locate-menu uil-scope-menu" role="listbox" aria-label={t("settings-ui-layout.scope_menu_aria")}>
                  <div className="uil-locate-group-label">{t("settings-ui-layout.scope_menu_title")}</div>
                  {[
                    { mode: "client" as const, label: scopeLabelFor(resolveEffectiveScope(formFactor, "client")), sub: t("settings-ui-layout.scope_client_sub") },
                    { mode: "regular" as const, label: t("settings-ui-layout.scope_all_regular"), sub: t("settings-ui-layout.scope_regular_sub") },
                    { mode: "compact" as const, label: t("settings-ui-layout.scope_all_compact"), sub: t("settings-ui-layout.scope_compact_sub") },
                    { mode: "global" as const, label: t("settings-ui-layout.scope_global"), sub: t("settings-ui-layout.scope_global_sub") },
                  ].map((opt) => {
                    const selected = scopeMode === opt.mode;
                    return (
                      <button
                        key={opt.mode}
                        type="button"
                        role="option"
                        aria-selected={selected}
                        data-scope-option={opt.mode}
                        data-active={selected ? "true" : undefined}
                        className="uil-locate-item uil-scope-item"
                        onClick={() => selectScope(opt.mode)}
                      >
                        <span className="uil-scope-item-copy">
                          <span className="uil-locate-item-label">{opt.label}</span>
                          <span className="uil-scope-item-sub">{opt.sub}</span>
                        </span>
                        {selected && <Icon name="check" size={12} stroke={2.2} />}
                      </button>
                    );
                  })}
                </div>
              )}
            </div>
          </div>

          <span className="uil-divider uil-topbar-secondary-divider" aria-hidden="true" />

          <div className="uil-topbar-actions-group">
            {/* Copy to other device scope action */}
            <div className="uil-locate-wrap" ref={copyRef}>
              <button
                type="button"
                className="uil-subtle-btn uil-copy-scope-btn"
                data-testid="uil-copy-scope-trigger"
                disabled={!canWritePlacements}
                aria-expanded={copyMenuOpen}
                aria-haspopup="menu"
                title={t("settings-ui-layout.copy_scope_title")}
                onClick={() => toggleMenu("copy")}
              >
                <Icon name="copy" size={12} />
                <span>{t("settings-ui-layout.copy_scope_short")}</span>
              </button>
              {copyMenuOpen && (
                <div className="uil-locate-menu uil-scope-menu" role="menu" aria-label={t("settings-ui-layout.copy_scope_title")}>
                  <div className="uil-locate-group-label">
                    {t("settings-ui-layout.copy_scope_from", { source: scopeLabelFor(effectiveScope) })}
                  </div>
                  {copyTargets.map((opt) => (
                    <button
                      key={opt.scope}
                      type="button"
                      role="menuitem"
                      data-copy-target={opt.scope}
                      className="uil-locate-item"
                      onClick={() => handleCopyToScope(opt.scope as UIPlacementScope)}
                    >
                      <span className="uil-locate-item-label">{scopeLabelFor(opt.scope)}</span>
                    </button>
                  ))}
                </div>
              )}
            </div>

            {/* Local Layout History popover */}
            <div className="uil-locate-wrap" ref={historyRef}>
              <button
                type="button"
                className="uil-subtle-btn uil-history-btn"
                data-testid="uil-history-trigger"
                data-active={historyOpen ? "true" : undefined}
                aria-expanded={historyOpen}
                aria-haspopup="dialog"
                title={t("settings-ui-layout.history_title")}
                onClick={() => toggleMenu("history")}
              >
                <Icon name="history" size={12} />
                <span>{t("settings-ui-layout.history_trigger")}</span>
                {historyEntries.length > 0 && (
                  <span className="uil-toolbar-count" data-testid="uil-history-count">
                    {historyEntries.length}
                  </span>
                )}
              </button>
              {historyOpen && (
                <HistoryPopover
                  effectiveScope={effectiveScope}
                  alignRight={historyAlignRight}
                  historyEntries={historyEntries}
                  currentPayloadFingerprint={currentPayloadFingerprint}
                  confirmClearHistory={confirmClearHistory}
                  setConfirmClearHistory={setConfirmClearHistory}
                  busy={busy}
                  onClearHistory={clearHistory}
                  onRemoveEntry={removeHistoryEntry}
                  onRollbackSnapshot={(entry) => void handleRollbackSnapshot(entry)}
                  onClose={() => closeMenu("history")}
                />
              )}
            </div>

            {/* One-Click Restore All Defaults (Active Scope) */}
            <div className="uil-locate-wrap" ref={restoreRef}>
              <button
                type="button"
                className="uil-subtle-btn uil-restore-all-btn"
                data-testid="uil-restore-all-trigger"
                data-active={restoreOpen ? "true" : undefined}
                disabled={!resetPlan.hasAnyCustomized || busy}
                aria-expanded={restoreOpen}
                aria-haspopup="dialog"
                title={
                  resetPlan.hasAnyCustomized
                    ? t("settings-ui-layout.restore_all_title", { scope: scopeLabelFor(effectiveScope) })
                    : t("settings-ui-layout.restore_all_already_default")
                }
                onClick={openRestoreDialog}
              >
                <Icon name="rotateLeft" size={12} />
                <span>{t("settings-ui-layout.restore_all_trigger")}</span>
              </button>
              {restoreOpen && (
                <RestoreAllDialog
                  effectiveScope={effectiveScope}
                  assistantName={assistantName}
                  alignRight={restoreAlignRight}
                  resetPlan={resetPlan}
                  canConfirmRestoreAll={canConfirmRestoreAll}
                  restoreIncludePrivate={restoreIncludePrivate}
                  setRestoreIncludePrivate={setRestoreIncludePrivate}
                  restoreIncludeSidebar={restoreIncludeSidebar}
                  setRestoreIncludeSidebar={setRestoreIncludeSidebar}
                  restoreIncludeOverview={restoreIncludeOverview}
                  setRestoreIncludeOverview={setRestoreIncludeOverview}
                  onConfirmRestoreAll={() => void handleConfirmRestoreAll()}
                  onClose={() => closeMenu("restore")}
                />
              )}
            </div>
          </div>
        </div>

        <div className="uil-topbar-secondary-right">
          {/* Proportional Zoom Micro-Control */}
          <div className="uil-zoom-pill" data-testid="uil-zoom-control">
            <button
              type="button"
              className="uil-zoom-btn"
              data-testid="uil-zoom-out"
              aria-label={t("settings-ui-layout.zoom_out")}
              title={t("settings-ui-layout.zoom_out")}
              disabled={effectiveScale <= MIN_SCALE + 0.005}
              onClick={() => onStepZoom(-1)}
            >
              <Icon name="minus" size={11} stroke={2.2} />
            </button>
            <button
              type="button"
              className="uil-zoom-readout"
              data-testid="uil-zoom-reset"
              data-modified={isViewModified ? "true" : undefined}
              aria-label={t("settings-ui-layout.zoom_fit_aria", { percent: zoomPercent })}
              title={t("settings-ui-layout.zoom_fit")}
              onClick={onResetView}
            >
              {zoomPercent}%
            </button>
            <button
              type="button"
              className="uil-zoom-btn"
              data-testid="uil-zoom-in"
              aria-label={t("settings-ui-layout.zoom_in")}
              title={t("settings-ui-layout.zoom_in")}
              disabled={effectiveScale >= MAX_SCALE - 0.005}
              onClick={() => onStepZoom(1)}
            >
              <Icon name="plus" size={11} stroke={2.2} />
            </button>
          </div>

          {/* Show hidden X-Ray toggle */}
          <button
            type="button"
            className="uil-xray-btn"
            data-testid="uil-show-hidden-toggle"
            aria-pressed={showHidden}
            onClick={() => setShowHidden((v) => !v)}
          >
            <Icon name="eye" size={13} />
            <span>{t("settings-ui-layout.show_hidden_toggle", { count: totalHiddenCount })}</span>
          </button>
        </div>
      </div>
    </div>
  );
}
