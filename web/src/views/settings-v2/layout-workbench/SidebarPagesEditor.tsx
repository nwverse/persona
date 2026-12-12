// Grouped Sidebar Navigation editor (`core/navigation.sidebar-pages`) backed by sidebar-pages.ts.
import { useState } from "react";
import { t } from "../../../i18n";
import { Icon } from "../../../ui/icons";
import { MORE_GROUP } from "../../SidebarPageList";
import { SIDEBAR_PAGE_MANAGEMENT, type WorkbenchManagementLink } from "../interface-layout-catalog";
import { navPagePlacementId } from "./preview/previewShared";
import type { WorkbenchController } from "./useWorkbenchController";
import { formatManagementLinkText, formatManagementLinkTitle } from "./workbenchFormatters";

export interface SidebarPagesEditorProps {
  regionId: string;
  compact: boolean;
  assistantName: string;
  focusedItemId: string | null;
  sidebar: WorkbenchController["sidebar"];
  syncCanvasToRegion: (regionId: string) => void;
  jumpToManagement: (link: WorkbenchManagementLink, sourceLabel: string) => void;
}

export function SidebarPagesEditor({
  regionId,
  compact,
  assistantName,
  focusedItemId,
  sidebar,
  syncCanvasToRegion,
  jumpToManagement,
}: SidebarPagesEditorProps) {
  const {
    navArrangement,
    navGroupOptions,
    navPageGroupOf,
    creatingGroup,
    setCreatingGroup,
    newGroupName,
    setNewGroupName,
    renamingGroupId,
    setRenamingGroupId,
    renameGroupValue,
    setRenameGroupValue,
    handlePlaceNavPage,
    handleStepNavPage,
    handleCreateNavGroup,
    handleCommitRenameGroup,
    handleDeleteNavGroup,
  } = sidebar;

  const [dragId, setDragId] = useState<string | null>(null);
  const [dropTarget, setDropTarget] = useState<{ id: string; pos: "before" | "after" } | null>(null);
  const [dropGroupId, setDropGroupId] = useState<string | null>(null);

  return (
    <div className="uil-list-section" data-testid="uil-placements-section">
      {creatingGroup && (
        <form
          className="uil-new-group-bar"
          data-testid="uil-new-group-form"
          onSubmit={(e) => {
            e.preventDefault();
            syncCanvasToRegion(regionId);
            handleCreateNavGroup();
          }}
        >
          <input
            type="text"
            className="uil-new-group-input"
            data-testid="uil-new-group-input"
            autoFocus
            value={newGroupName}
            placeholder={t("settings-ui-layout.nav_new_group_placeholder")}
            onChange={(e) => setNewGroupName(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Escape") {
                e.stopPropagation();
                setCreatingGroup(false);
                setNewGroupName("");
              }
            }}
          />
          <button
            type="submit"
            className="uil-new-group-submit"
            data-testid="uil-new-group-submit"
            disabled={!newGroupName.trim()}
          >
            {t("settings-ui-layout.nav_group_create")}
          </button>
          <button
            type="button"
            className="uil-subtle-btn"
            onClick={() => {
              setCreatingGroup(false);
              setNewGroupName("");
            }}
          >
            {t("settings-ui-layout.nav_group_cancel")}
          </button>
        </form>
      )}

      <div className="uil-list-head">
        <span className="uil-block-label">{t("settings-ui-layout.deck_placements_title")}</span>
        <button
          type="button"
          className="uil-subtle-btn uil-new-group-trigger"
          data-testid="uil-new-group-btn"
          onClick={() => {
            syncCanvasToRegion(regionId);
            setCreatingGroup((v) => !v);
          }}
        >
          <Icon name="plus" size={11} stroke={2.2} />
          <span>{t("settings-ui-layout.nav_new_group")}</span>
        </button>
      </div>

      <div className="uil-nav-groups" data-testid="uil-nav-groups">
        {[
          { id: "", label: t("settings-ui-layout.nav_group_top"), custom: false, pages: navArrangement.top },
          ...navArrangement.groups.map((g) => ({
            id: g.id,
            label: g.title || g.id,
            custom: g.id.startsWith("u:"),
            pages: g.pages,
          })),
          { id: MORE_GROUP, label: t("settings-ui-layout.nav_group_more"), custom: false, pages: navArrangement.more },
        ].map((group) => (
          <div
            key={group.id || "__top__"}
            className="uil-nav-group-sec"
            data-nav-group-section={group.id || "top"}
            data-group-drop={dropGroupId === group.id ? "true" : undefined}
            onDragOver={(e) => {
              if (!dragId) return;
              e.preventDefault();
              e.dataTransfer.dropEffect = "move";
              if (dropGroupId !== group.id) setDropGroupId(group.id);
            }}
            onDragLeave={(e) => {
              if (e.currentTarget.contains(e.relatedTarget as Node | null)) return;
              if (dropGroupId === group.id) setDropGroupId(null);
            }}
            onDrop={(e) => {
              e.preventDefault();
              const sourceKey = dragId || e.dataTransfer.getData("text/plain");
              if (sourceKey && !dropTarget) {
                syncCanvasToRegion(regionId);
                handlePlaceNavPage(sourceKey, { to: group.id, first: true });
              }
              setDragId(null);
              setDropTarget(null);
              setDropGroupId(null);
            }}
          >
            <div className="uil-nav-group-head">
              {renamingGroupId === group.id ? (
                <form
                  className="flex flex-1 items-center gap-1.5"
                  onSubmit={(e) => {
                    e.preventDefault();
                    handleCommitRenameGroup(group.id);
                  }}
                >
                  <input
                    type="text"
                    className="uil-new-group-input h-5"
                    autoFocus
                    value={renameGroupValue}
                    onChange={(e) => setRenameGroupValue(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Escape") {
                        e.stopPropagation();
                        setRenamingGroupId(null);
                      }
                    }}
                  />
                  <button type="submit" className="uil-subtle-btn">
                    {t("settings-ui-layout.nav_group_save")}
                  </button>
                </form>
              ) : (
                <>
                  <span className="uil-nav-group-name">{group.label}</span>
                  <span className="uil-nav-group-count">{group.pages.length}</span>
                  {group.custom && (
                    <div className="ml-auto flex items-center gap-0.5">
                      <button
                        type="button"
                        className="uil-nav-group-action"
                        data-rename-group={group.id}
                        aria-label={t("settings-ui-layout.nav_group_rename")}
                        title={t("settings-ui-layout.nav_group_rename")}
                        onClick={() => {
                          setRenamingGroupId(group.id);
                          setRenameGroupValue(group.label);
                        }}
                      >
                        <Icon name="pencil" size={11} />
                      </button>
                      <button
                        type="button"
                        className="uil-nav-group-del"
                        data-delete-group={group.id}
                        aria-label={t("settings-ui-layout.nav_group_delete")}
                        title={t("settings-ui-layout.nav_group_delete")}
                        onClick={() => {
                          syncCanvasToRegion(regionId);
                          handleDeleteNavGroup(group.id);
                        }}
                      >
                        <Icon name="trash" size={12} />
                      </button>
                    </div>
                  )}
                </>
              )}
            </div>

            {group.pages.length === 0 ? (
              <div className="uil-nav-group-empty">{t("settings-ui-layout.nav_group_empty")}</div>
            ) : (
              <div className="uil-linear-list" role="list">
                {group.pages.map((page) => {
                  const itemId = navPagePlacementId(page.k);
                  const management = SIDEBAR_PAGE_MANAGEMENT[page.k];
                  const isFocused = focusedItemId === itemId;
                  const isDragging = dragId === page.k;
                  const dropPos = dropTarget?.id === page.k ? dropTarget.pos : undefined;
                  const currentGroup = navPageGroupOf(page.k);

                  return (
                    <div
                      key={page.k}
                      role="listitem"
                      draggable
                      className="uil-linear-row uil-linear-nav-row"
                      data-deck-row={itemId}
                      data-nav-page-key={page.k}
                      data-focused={isFocused ? "true" : undefined}
                      data-dragging={isDragging ? "true" : undefined}
                      data-drop-pos={dropPos}
                      onDragStart={(e) => {
                        setDragId(page.k);
                        e.dataTransfer.effectAllowed = "move";
                        e.dataTransfer.setData("text/plain", page.k);
                      }}
                      onDragOver={(e) => {
                        if (!dragId || dragId === page.k) return;
                        e.preventDefault();
                        e.stopPropagation();
                        e.dataTransfer.dropEffect = "move";
                        const rect = e.currentTarget.getBoundingClientRect();
                        const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
                        setDropTarget((prev) => (prev && prev.id === page.k && prev.pos === pos ? prev : { id: page.k, pos }));
                        if (dropGroupId !== group.id) setDropGroupId(group.id);
                      }}
                      onDrop={(e) => {
                        e.preventDefault();
                        e.stopPropagation();
                        const sourceKey = dragId || e.dataTransfer.getData("text/plain");
                        if (sourceKey && sourceKey !== page.k) {
                          syncCanvasToRegion(regionId);
                          handlePlaceNavPage(sourceKey, { near: page.k, after: dropPos === "after" });
                        }
                        setDragId(null);
                        setDropTarget(null);
                        setDropGroupId(null);
                      }}
                      onDragEnd={() => {
                        setDragId(null);
                        setDropTarget(null);
                        setDropGroupId(null);
                      }}
                    >
                      <div className="uil-linear-main" title={page.label}>
                        <button
                          type="button"
                          className="uil-drag-handle"
                          aria-label={t("settings-ui-layout.drag_reorder_hint")}
                          title={t("settings-ui-layout.drag_reorder_hint")}
                          onKeyDown={(e) => {
                            if (e.key === "ArrowUp") {
                              e.preventDefault();
                              syncCanvasToRegion(regionId);
                              handleStepNavPage(page.k, -1);
                            } else if (e.key === "ArrowDown") {
                              e.preventDefault();
                              syncCanvasToRegion(regionId);
                              handleStepNavPage(page.k, 1);
                            }
                          }}
                        >
                          <Icon name="grip" size={12} />
                        </button>
                        <span className="uil-linear-icon">
                          <Icon name={page.icon} size={14} stroke={1.85} />
                        </span>
                        <span className="uil-linear-name">{page.label}</span>
                      </div>

                      <div className="uil-linear-state">
                        <select
                          className="uil-group-select"
                          data-group-select={page.k}
                          aria-label={`${page.label} · ${t("settings-ui-layout.nav_move_group_aria")}`}
                          value={currentGroup}
                          onChange={(e) => {
                            syncCanvasToRegion(regionId);
                            handlePlaceNavPage(page.k, { to: e.target.value });
                          }}
                        >
                          {navGroupOptions.map((opt) => (
                            <option key={opt.id || "__top__"} value={opt.id}>
                              {opt.label}
                            </option>
                          ))}
                        </select>
                      </div>

                      <div className="uil-setting-col">
                        {management && (
                          <button
                            type="button"
                            className="uil-setting-link"
                            data-jump-setting={management.route.category}
                            title={formatManagementLinkTitle(management, assistantName)}
                            onClick={() => jumpToManagement(management, page.label)}
                          >
                            <span>{formatManagementLinkText(management, assistantName, compact)}</span>
                            <Icon name="arrowUpRight" size={11} stroke={2} />
                          </button>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        ))}
      </div>
    </div>
  );
}
