// Clean single-row unified control bar for the default Scheme A two-pane Interface Layout workspace (#39408).
// Consolidates device/scope selector, real-time search, single All/Modified/Hidden filter pills,
// Layout Tools menu (Compact Focus preset / Copy to device / History / Restore defaults), and Visual Canvas entry.
import { Suspense, useEffect, useRef, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { t } from "../../../i18n";
import { lazyPage } from "../../../lib/lazy-page";
import { uIPlacementScope, type UIPlacementScope } from "../../../lib/ui-placements-wire";
import { Icon, type IconName } from "../../../ui/icons";
import { COPY_TARGET_OPTIONS } from "../interface-layout-model";
import { HistoryPopover } from "./HistoryPopover";
import { RestoreAllDialog } from "./RestoreAllDialog";
import type { WorkbenchController } from "./useWorkbenchController";
import { scopeLabelFor } from "./useWorkbenchNavigation";
import { isEditableTarget } from "./workbenchSearchIndex";

const CopyDiffDialog = lazyPage(() =>
  import("./CopyDiffDialog").then((m) => m.CopyDiffDialog),
);

const DEVICE_SCOPE_CHOICES: readonly UIPlacementScope[] = [
  uIPlacementScope("web:regular"),
  uIPlacementScope("web:compact"),
  uIPlacementScope("ios:compact"),
  uIPlacementScope("ios:regular"),
  uIPlacementScope("android:compact"),
  uIPlacementScope("harmony:compact"),
];

function scopeIconFor(scope: UIPlacementScope): IconName {
  const raw = scope as string;
  if (raw === "global") return "globe";
  if (raw === "compact" || raw.endsWith(":compact")) return "phone";
  return "monitor";
}

export interface TwoPaneToolbarProps {
  controller: WorkbenchController;
  totalRegionCount: number;
  onSearchEnter?: () => void;
}

export function TwoPaneToolbar({
  controller,
  totalRegionCount,
  onSearchEnter,
}: TwoPaneToolbarProps) {
  const { navigation, layout, restore, status, history, copyDiff, preset, edits } = controller;
  const {
    previewViewport,
    editingScope,
    selectEditingScope,
    effectiveScope,
    feedFilter,
    setFeedFilter,
    searchQuery,
    setSearchQuery,
    setFullscreen,
  } = navigation;
  const {
    toggleMenu,
    closeMenu,
    scopeRef,
    toolsRef,
    scopeMenuOpen,
    toolsMenuOpen,
    copyMenuOpen,
    historyOpen,
    historyAlignRight,
    confirmClearHistory,
    setConfirmClearHistory,
    restoreOpen,
    restoreAlignRight,
  } = navigation.toolbar;
  const { assistantName, totalHiddenCount, modifiedRegionCount } = layout;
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

  const searchWrapRef = useRef<HTMLDivElement>(null);
  const searchInputRef = useRef<HTMLInputElement>(null);

  // `/` keyboard shortcut focuses real-time search when outside editable inputs,
  // reclaiming focus if SettingsV2Shell's capture-phase listener moved focus away first.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "/" || e.metaKey || e.ctrlKey || e.altKey || e.isComposing) return;
      if (isEditableTarget(e.target)) return;
      const active = document.activeElement;
      const reclaimedFromShellSearch =
        e.defaultPrevented &&
        active instanceof HTMLInputElement &&
        active !== searchInputRef.current &&
        !searchWrapRef.current?.contains(active);
      if (isEditableTarget(active) && !reclaimedFromShellSearch) return;
      if (!searchInputRef.current) return;
      e.preventDefault();
      searchInputRef.current.focus();
      searchInputRef.current.select();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);

  const currentWebClientScope = uIPlacementScope(`web:${previewViewport}`);
  const isExtraCustomDeviceScope =
    editingScope !== "global" &&
    editingScope !== "regular" &&
    editingScope !== "compact" &&
    !DEVICE_SCOPE_CHOICES.includes(editingScope);

  const deviceScopeItems: {
    scope: UIPlacementScope;
    modeAttr?: string;
    label: string;
    icon: IconName;
  }[] = [
    ...DEVICE_SCOPE_CHOICES.map((scope) => ({
      scope,
      modeAttr: scope === currentWebClientScope ? "client" : undefined,
      label: scopeLabelFor(scope),
      icon: scopeIconFor(scope),
    })),
    ...(isExtraCustomDeviceScope
      ? [{ scope: editingScope, label: scopeLabelFor(editingScope), icon: scopeIconFor(editingScope) }]
      : []),
  ];

  const sharedScopeItems: {
    scope: UIPlacementScope;
    modeAttr: string;
    label: string;
    sub: string;
    icon: IconName;
  }[] = [
    {
      scope: uIPlacementScope("global"),
      modeAttr: "global",
      label: t("settings-ui-layout.scope_global"),
      sub: t("settings-ui-layout.scope_global_sub"),
      icon: "globe",
    },
    {
      scope: uIPlacementScope("regular"),
      modeAttr: "regular",
      label: t("settings-ui-layout.scope_all_regular"),
      sub: t("settings-ui-layout.scope_regular_sub"),
      icon: "monitor",
    },
    {
      scope: uIPlacementScope("compact"),
      modeAttr: "compact",
      label: t("settings-ui-layout.scope_all_compact"),
      sub: t("settings-ui-layout.scope_compact_sub"),
      icon: "phone",
    },
  ];

  const editingLabel = scopeLabelFor(editingScope);
  const copyTargets = COPY_TARGET_OPTIONS.filter((opt) => opt.scope !== effectiveScope);
  const toolsAnyOpen = toolsMenuOpen || copyMenuOpen || historyOpen || restoreOpen;

  const handleSearchKeyDown = (e: ReactKeyboardEvent<HTMLInputElement>) => {
    if (e.key === "Enter") {
      e.preventDefault();
      onSearchEnter?.();
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      if (searchQuery) setSearchQuery("");
      else searchInputRef.current?.blur();
    }
  };

  return (
    <div className="uil-tp-toolbar" data-testid="uil-workbench-topbar">
      {/* 1. Device / Editing Scope Selector */}
      <div className="uil-locate-wrap" ref={scopeRef}>
        <button
          type="button"
          className="uil-tp-scope-btn"
          data-testid="uil-scope-trigger"
          data-active-scope={effectiveScope}
          aria-expanded={scopeMenuOpen}
          aria-haspopup="listbox"
          title={t("settings-ui-layout.scope_hint")}
          onClick={() => toggleMenu("scope")}
        >
          <Icon name={scopeIconFor(editingScope)} size={13} stroke={1.85} />
          <span className="uil-tp-scope-label">{editingLabel}</span>
          <Icon name="chevron" size={11} stroke={2} />
        </button>

        {scopeMenuOpen && (
          <div
            className="uil-locate-menu uil-device-menu"
            role="dialog"
            data-testid="uil-device-scope-menu"
            aria-label={t("settings-ui-layout.scope_menu_aria")}
          >
            <div className="uil-locate-group" role="listbox" aria-label={t("settings-ui-layout.scope_group_devices")}>
              <div className="uil-locate-group-label">{t("settings-ui-layout.scope_group_devices")}</div>
              {deviceScopeItems.map((opt) => {
                const selected = editingScope === opt.scope;
                return (
                  <button
                    key={opt.scope}
                    type="button"
                    role="option"
                    aria-selected={selected}
                    data-scope-option={opt.modeAttr}
                    data-scope-value={opt.scope}
                    data-active={selected ? "true" : undefined}
                    className="uil-locate-item"
                    onClick={() => selectEditingScope(opt.scope)}
                  >
                    <Icon name={opt.icon} size={13} stroke={1.85} className="uil-menu-item-icon" />
                    <span className="uil-locate-item-label">{opt.label}</span>
                    {selected && <Icon name="check" size={12} stroke={2.2} />}
                  </button>
                );
              })}
            </div>

            <div className="uil-locate-group" role="listbox" aria-label={t("settings-ui-layout.scope_group_shared")}>
              <div className="uil-locate-group-label">{t("settings-ui-layout.scope_group_shared")}</div>
              {sharedScopeItems.map((opt) => {
                const selected = editingScope === opt.scope;
                return (
                  <button
                    key={opt.scope}
                    type="button"
                    role="option"
                    aria-selected={selected}
                    data-scope-option={opt.modeAttr}
                    data-scope-value={opt.scope}
                    data-active={selected ? "true" : undefined}
                    className="uil-locate-item uil-scope-item"
                    onClick={() => selectEditingScope(opt.scope)}
                  >
                    <Icon name={opt.icon} size={13} stroke={1.85} className="uil-menu-item-icon uil-scope-item-icon" />
                    <span className="uil-scope-item-copy">
                      <span className="uil-locate-item-label">{opt.label}</span>
                      <span className="uil-scope-item-sub">{opt.sub}</span>
                    </span>
                    {selected && <Icon name="check" size={12} stroke={2.2} />}
                  </button>
                );
              })}
            </div>
          </div>
        )}
      </div>

      {/* 2. Real-time Search Box */}
      <div className="uil-tp-search-wrap" ref={searchWrapRef} data-testid="uil-search-wrap">
        <div className="uil-search-field">
          <Icon name="search" size={13} stroke={1.9} className="uil-search-icon" />
          <input
            ref={searchInputRef}
            type="text"
            aria-label={t("settings-ui-layout.search_aria")}
            data-testid="uil-search-input"
            className="uil-search-input"
            value={searchQuery}
            placeholder={t("settings-ui-layout.search_placeholder")}
            onChange={(e) => setSearchQuery(e.target.value)}
            onKeyDown={handleSearchKeyDown}
          />
          {searchQuery ? (
            <button
              type="button"
              className="uil-search-clear"
              data-testid="uil-search-clear"
              aria-label={t("settings-ui-layout.search_clear")}
              onClick={() => {
                setSearchQuery("");
                searchInputRef.current?.focus();
              }}
            >
              <Icon name="x" size={11} stroke={2.2} />
            </button>
          ) : (
            <kbd className="uil-search-kbd" aria-hidden="true">/</kbd>
          )}
        </div>
      </div>

      {/* 3. Single Unified Quick-Filter Pills (All / Modified / Hidden) */}
      <div
        className="uil-tp-filters"
        data-testid="uil-feed-filters"
        role="group"
        aria-label={t("settings-ui-layout.feed_aria")}
      >
        <button
          type="button"
          className="uil-tp-filter-pill"
          data-feed-filter="all"
          aria-pressed={feedFilter === "all"}
          onClick={() => setFeedFilter("all")}
        >
          <span>{t("settings-ui-layout.filter_all")}</span>
          <span className="uil-tp-pill-count">{totalRegionCount}</span>
        </button>
        <button
          type="button"
          className="uil-tp-filter-pill"
          data-feed-filter="modified"
          aria-pressed={feedFilter === "modified"}
          onClick={() => setFeedFilter("modified")}
        >
          <span>{t("settings-ui-layout.filter_modified_label")}</span>
          {modifiedRegionCount > 0 && (
            <span className="uil-tp-pill-count">{modifiedRegionCount}</span>
          )}
        </button>
        <button
          type="button"
          className="uil-tp-filter-pill"
          data-feed-filter="hidden"
          aria-pressed={feedFilter === "hidden"}
          onClick={() => setFeedFilter("hidden")}
        >
          <span>{t("settings-ui-layout.filter_hidden_label")}</span>
          {totalHiddenCount > 0 && (
            <span className="uil-tp-pill-count">{totalHiddenCount}</span>
          )}
        </button>
      </div>

      <div className="uil-tp-toolbar-right">
        {/* 4. Layout Tools Menu (Compact Focus / Copy to device / History / Restore defaults) */}
        <div className="uil-locate-wrap" ref={toolsRef}>
          <button
            type="button"
            className="uil-tools-trigger"
            data-testid="uil-tools-trigger"
            data-active={toolsAnyOpen ? "true" : undefined}
            aria-expanded={toolsAnyOpen}
            aria-haspopup="menu"
            aria-label={t("settings-ui-layout.tools_menu_title")}
            title={t("settings-ui-layout.tools_menu_title")}
            onClick={() =>
              toggleMenu(
                toolsAnyOpen
                  ? toolsMenuOpen
                    ? "tools"
                    : copyMenuOpen
                      ? "copy"
                      : historyOpen
                        ? "history"
                        : "restore"
                  : "tools",
              )
            }
          >
            <Icon name="more" size={15} stroke={2} />
          </button>

          {toolsMenuOpen && (
            <div
              className="uil-locate-menu uil-tools-menu"
              role="menu"
              data-testid="uil-tools-menu"
              aria-label={t("settings-ui-layout.tools_menu_title")}
            >
              <div className="uil-locate-group-label">{t("settings-ui-layout.tools_menu_title")}</div>

              {preset.available && (
                <button
                  type="button"
                  role="menuitem"
                  className="uil-locate-item uil-tools-item"
                  data-testid="uil-preset-trigger"
                  data-preset-id={preset.plan.presetId}
                  disabled={!canWritePlacements || busy}
                  title={t("settings-ui-layout.preset_compact_focus_hint")}
                  onClick={() => {
                    closeMenu("tools");
                    preset.expand();
                  }}
                >
                  <Icon name="sparkles" size={13} stroke={1.85} className="uil-menu-item-icon" />
                  <span className="uil-locate-item-label">{t("settings-ui-layout.preset_compact_focus_trigger")}</span>
                </button>
              )}

              <button
                type="button"
                role="menuitem"
                className="uil-locate-item uil-tools-item"
                data-testid="uil-copy-scope-trigger"
                disabled={!canWritePlacements}
                title={t("settings-ui-layout.copy_scope_title")}
                onClick={() => toggleMenu("copy")}
              >
                <Icon name="copy" size={13} stroke={1.85} className="uil-menu-item-icon" />
                <span className="uil-locate-item-label">{t("settings-ui-layout.copy_scope_short")}</span>
                <Icon name="chevronRight" size={12} stroke={2} className="uil-trigger-caret" />
              </button>

              <button
                type="button"
                role="menuitem"
                className="uil-locate-item uil-tools-item"
                data-testid="uil-history-trigger"
                title={t("settings-ui-layout.history_title")}
                onClick={() => toggleMenu("history")}
              >
                <Icon name="history" size={13} stroke={1.85} className="uil-menu-item-icon" />
                <span className="uil-locate-item-label">{t("settings-ui-layout.history_trigger")}</span>
                {historyEntries.length > 0 && (
                  <span className="uil-toolbar-count" data-testid="uil-history-count">
                    {historyEntries.length}
                  </span>
                )}
              </button>

              <div className="uil-menu-sep" role="separator" />

              <button
                type="button"
                role="menuitem"
                className="uil-locate-item uil-tools-item uil-tools-item-danger uil-restore-all-btn"
                data-testid="uil-restore-all-trigger"
                disabled={!resetPlan.hasAnyCustomized || busy}
                title={
                  resetPlan.hasAnyCustomized
                    ? t("settings-ui-layout.restore_all_title", { scope: editingLabel })
                    : t("settings-ui-layout.restore_all_already_default")
                }
                onClick={openRestoreDialog}
              >
                <Icon name="rotateLeft" size={13} stroke={1.85} className="uil-menu-item-icon" />
                <span className="uil-locate-item-label">{t("settings-ui-layout.restore_all_trigger")}</span>
              </button>
            </div>
          )}

          {copyMenuOpen && (
            <div
              className="uil-locate-menu uil-tools-menu uil-copy-submenu"
              role="menu"
              data-testid="uil-copy-menu"
              aria-label={t("settings-ui-layout.copy_scope_title")}
            >
              <div className="uil-submenu-head">
                <button
                  type="button"
                  className="uil-submenu-back"
                  aria-label={t("settings-ui-layout.tools_menu_back")}
                  onClick={() => toggleMenu("tools")}
                >
                  <Icon name="chevronLeft" size={12} stroke={2.1} />
                </button>
                <span className="uil-submenu-title">
                  {t("settings-ui-layout.copy_scope_from", { source: editingLabel })}
                </span>
              </div>
              <div className="uil-submenu-list">
                {copyTargets.map((opt) => (
                  <button
                    key={opt.scope}
                    type="button"
                    role="menuitem"
                    data-copy-target={opt.scope}
                    className="uil-locate-item"
                    onClick={() => handleCopyToScope(opt.scope as UIPlacementScope)}
                  >
                    <Icon name={scopeIconFor(opt.scope)} size={13} stroke={1.85} className="uil-menu-item-icon" />
                    <span className="uil-locate-item-label">{scopeLabelFor(opt.scope)}</span>
                  </button>
                ))}
              </div>
            </div>
          )}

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

        {/* 5. Visual Canvas (Fullscreen Workbench) Entry Button */}
        <button
          type="button"
          className="uil-tp-canvas-btn"
          data-testid="uil-fullscreen-toggle"
          aria-label={t("settings-ui-layout.visual_canvas_btn")}
          title={t("settings-ui-layout.visual_canvas_hint")}
          onClick={() => setFullscreen(true)}
        >
          <Icon name="expand" size={13} stroke={1.9} />
          <span>{t("settings-ui-layout.visual_canvas_btn")}</span>
        </button>
      </div>

      {/* Copy Diff Preview Dialog */}
      {copyDiff.plan && (
        <Suspense fallback={null}>
          <CopyDiffDialog
            plan={copyDiff.plan}
            busy={busy}
            onConfirm={() => void copyDiff.confirmCopy()}
            onCancel={copyDiff.cancelCopy}
          />
        </Suspense>
      )}
    </div>
  );
}
