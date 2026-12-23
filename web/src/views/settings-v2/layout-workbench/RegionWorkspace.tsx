// Focused single-region right workspace pane for Scheme A two-pane Interface Layout (#39408).
// Shows region header + location description + reset/manage actions, 1:1 native-scale live micro preview,
// and the full control checklist (reusing RegionEditorBody / PrivateSavedPromptsEditor with all main capabilities).
import { t } from "../../../i18n";
import { Icon } from "../../../ui/icons";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import type { ResolvedWorkbenchRegion } from "../interface-layout-model";
import { PrivateSavedPromptsEditor } from "./PrivateSavedPromptsEditor";
import { RegionEditorBody } from "./RegionEditorBody";
import { RegionLivePreview } from "./RegionLivePreview";
import type { WorkbenchController } from "./useWorkbenchController";
import {
  formatClients,
  formatManagementLinkText,
  formatManagementLinkTitle,
  SAVED_PROMPTS_MANAGEMENT_LINK,
} from "./workbenchFormatters";

export interface RegionWorkspaceProps {
  controller: WorkbenchController;
  isPrivate: boolean;
  resolved: ResolvedWorkbenchRegion;
  onlyHidden: boolean;
  externalRetainedItemIds?: ReadonlySet<string>;
  highlightedItemIds?: ReadonlySet<string>;
  onFilterInteraction: (regionId: string, itemIds?: readonly string[]) => void;
  onResetRegion: (resolved: ResolvedWorkbenchRegion) => void;
  onResetPrivate: () => void;
}

export function RegionWorkspace({
  controller,
  isPrivate,
  resolved,
  onlyHidden,
  externalRetainedItemIds,
  highlightedItemIds,
  onFilterInteraction,
  onResetRegion,
  onResetPrivate,
}: RegionWorkspaceProps) {
  const { navigation, layout, status } = controller;
  const { selection, focusedItemId, selectControl, focusControlInWorkspace, jumpToManagement } = navigation;
  const { assistantName, shownManagerId, privateResolved } = layout;
  const { canResetRegion, canResetPrivate } = status;

  const { region, modified } = resolved;
  const targetRegionId = isPrivate ? COMPOSER_SAVED_PROMPTS_REGION : region.id;
  const regionTitle = isPrivate
    ? t("settings-ui-layout.slot_composer_saved_prompts")
    : t(region.titleKey);
  const regionDesc = isPrivate
    ? t("settings-ui-layout.slot_composer_saved_prompts_hint", { assistant: assistantName })
    : t(region.descKey);
  const regionPlatformHint = isPrivate
    ? t("settings-ui-layout.platforms_hint", { platforms: formatClients(["web"]) })
    : t("settings-ui-layout.platforms_hint", { platforms: formatClients(region.clients) });

  const canResetCurrent = isPrivate ? canResetPrivate : canResetRegion(resolved);

  return (
    <section
      className="uil-ws-pane"
      data-testid="uil-region-workspace"
      data-feed-slot={targetRegionId}
      data-active="true"
      data-owner-kind={isPrivate ? "assistant_private" : undefined}
      data-owner-manager={isPrivate ? shownManagerId : undefined}
      data-selected-item={selection.regionId === targetRegionId && selection.itemId ? selection.itemId : undefined}
      aria-label={regionTitle}
    >
      {/* Region Header */}
      <header className="uil-ws-head" data-private-head={isPrivate ? "true" : undefined}>
        <div className="uil-ws-head-main">
          <div className="uil-ws-title-row">
            <span className="uil-ws-icon">
              <Icon name={isPrivate ? "spark" : region.icon} size={15} stroke={1.9} />
            </span>
            <h3 className="uil-ws-title">{regionTitle}</h3>
            {isPrivate && (
              <span className="uil-private-badge" data-testid="uil-private-owner-badge">
                <Icon name="lock" size={10} />
                <span>{t("settings-ui-layout.private_owner_badge", { assistant: assistantName })}</span>
              </span>
            )}
            {(isPrivate ? privateResolved.modified : modified) && (
              <span className="uil-modified-dot" title={t("settings-ui-layout.feed_modified_badge")} />
            )}
          </div>
          <p className="uil-ws-desc">{regionDesc}</p>
          <div className="uil-ws-meta-row">
            <span className="uil-ws-platforms" data-testid="uil-platform-info">
              {regionPlatformHint}
            </span>
          </div>
        </div>

        <div className="uil-ws-head-actions">
          {isPrivate && (
            <button
              type="button"
              className="uil-setting-link"
              data-testid="uil-manage-saved-prompts"
              data-jump-setting="skills"
              title={formatManagementLinkTitle(SAVED_PROMPTS_MANAGEMENT_LINK, assistantName)}
              onClick={() => jumpToManagement(SAVED_PROMPTS_MANAGEMENT_LINK, regionTitle)}
            >
              <span>{formatManagementLinkText(SAVED_PROMPTS_MANAGEMENT_LINK, assistantName, false)}</span>
              <Icon name="arrowUpRight" size={11} stroke={2} />
            </button>
          )}
          <button
            type="button"
            className="uil-subtle-btn uil-ws-reset-btn"
            data-testid={isPrivate ? "uil-private-reset" : undefined}
            data-feed-reset={targetRegionId}
            disabled={!canResetCurrent}
            onClick={() => (isPrivate ? onResetPrivate() : onResetRegion(resolved))}
          >
            <Icon name="rotateLeft" size={12} stroke={1.9} />
            <span>{t("settings-ui-layout.reset_slot")}</span>
          </button>
        </div>
      </header>

      {/* 1:1 Native-Scale Single-Region Live Micro Preview */}
      <RegionLivePreview
        controller={controller}
        isPrivate={isPrivate}
        resolved={resolved}
        focusedItemId={focusedItemId}
        onFocusItem={(itemId) => focusControlInWorkspace(targetRegionId, itemId)}
      />

      {/* Direct Controls & Reorder Checklist (reuses RegionEditorBody / PrivateSavedPromptsEditor) */}
      <div
        className="uil-ws-editor"
        onClick={(e) => {
          const row = (e.target as HTMLElement | null)?.closest<HTMLElement>("[data-deck-row]");
          const rowId = row?.getAttribute("data-deck-row");
          if (rowId && (selection.regionId !== targetRegionId || selection.itemId !== rowId)) {
            selectControl(targetRegionId, rowId, { surface: "feed", syncCanvas: false });
          }
        }}
      >
        {isPrivate ? (
          <div data-testid="uil-private-saved-prompts-section">
            <PrivateSavedPromptsEditor
              compact={false}
              onlyHidden={onlyHidden}
              controller={controller}
              externalRetainedItemIds={externalRetainedItemIds}
              highlightedItemIds={highlightedItemIds}
              onFilterInteraction={(rid) => onFilterInteraction(rid)}
            />
          </div>
        ) : (
          <RegionEditorBody
            resolved={resolved}
            compact={false}
            onlyHidden={onlyHidden}
            controller={controller}
            externalRetainedItemIds={externalRetainedItemIds}
            highlightedItemIds={highlightedItemIds}
            onFilterInteraction={(rid) => onFilterInteraction(rid)}
          />
        )}
      </div>
    </section>
  );
}
