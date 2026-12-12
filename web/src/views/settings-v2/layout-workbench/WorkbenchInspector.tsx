// Fullscreen right 340px Inspector panel for the Interface Layout workbench.
import { t } from "../../../i18n";
import { Icon } from "../../../ui/icons";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import { WORKBENCH_REGIONS } from "../interface-layout-catalog";
import { PrivateSavedPromptsEditor } from "./PrivateSavedPromptsEditor";
import { RegionEditorBody } from "./RegionEditorBody";
import type { WorkbenchController } from "./useWorkbenchController";
import { formatClients } from "./workbenchFormatters";

export interface WorkbenchInspectorProps {
  controller: WorkbenchController;
}

export function WorkbenchInspector({ controller }: WorkbenchInspectorProps) {
  const { navigation, layout, status, edits } = controller;
  const { deckTab, setDeckTab, openInfoRegionId, setOpenInfoRegionId, activeRegionId, focusRegion } = navigation;
  const { assistantName, activeResolved, activeRegion } = layout;
  const { canResetRegion, canResetPrivate } = status;
  const { handleResetRegion, handleResetPrivateSavedPrompts } = edits;

  const isPrivateActive = activeRegionId === COMPOSER_SAVED_PROMPTS_REGION;
  const activePlatformHint = isPrivateActive
    ? t("settings-ui-layout.slot_composer_saved_prompts_hint", { assistant: assistantName })
    : t("settings-ui-layout.platforms_hint", {
        platforms: formatClients(activeRegion.clients),
      });
  const canResetActive = isPrivateActive ? canResetPrivate : canResetRegion(activeResolved);

  return (
    <section
      className="uil-inspector uil-inspector-side"
      data-testid="uil-control-deck"
      aria-label={t(isPrivateActive ? "settings-ui-layout.slot_composer_saved_prompts" : activeRegion.titleKey)}
    >
      <div className="uil-inspector-head" data-private-head={isPrivateActive ? "true" : undefined}>
        <div className="uil-inspector-title-wrap">
          <Icon name={isPrivateActive ? "spark" : activeRegion.icon} size={15} stroke={1.9} />
          <h2 className="uil-inspector-title">
            {t(isPrivateActive ? "settings-ui-layout.slot_composer_saved_prompts" : activeRegion.titleKey)}
          </h2>
          {isPrivateActive && (
            <span className="uil-private-badge" data-testid="uil-private-owner-badge">
              {t("settings-ui-layout.private_owner_badge", { assistant: assistantName })}
            </span>
          )}
          <div className="uil-info-wrap">
            <button
              type="button"
              className="uil-info-btn"
              data-testid="uil-platform-info"
              aria-label={activePlatformHint}
              title={activePlatformHint}
              aria-expanded={openInfoRegionId === activeRegionId}
              onClick={() => setOpenInfoRegionId((cur) => (cur === activeRegionId ? null : activeRegionId))}
            >
              <Icon name="info" size={13} />
            </button>
            {openInfoRegionId === activeRegionId && (
              <div className="uil-info-pop" role="tooltip">
                {activePlatformHint}
              </div>
            )}
          </div>
        </div>

        <div className="uil-inspector-head-actions">
          <button
            type="button"
            className="uil-subtle-btn"
            onClick={() => setDeckTab((tab) => (tab === "all" ? "current" : "all"))}
          >
            {t(deckTab === "all" ? "settings-ui-layout.deck_back_area" : "settings-ui-layout.deck_all_areas")}
          </button>
          <button
            type="button"
            className="uil-subtle-btn"
            data-testid="uil-reset-slot"
            disabled={!canResetActive}
            onClick={() => (isPrivateActive ? handleResetPrivateSavedPrompts() : handleResetRegion(activeResolved))}
          >
            {t("settings-ui-layout.reset_slot")}
          </button>
        </div>
      </div>

      <div className="uil-inspector-body">
        {deckTab === "current" ? (
          isPrivateActive ? (
            <PrivateSavedPromptsEditor compact controller={controller} />
          ) : (
            <RegionEditorBody resolved={activeResolved} compact controller={controller} />
          )
        ) : (
          <div className="uil-all-list" data-testid="uil-all-regions-grid">
            {WORKBENCH_REGIONS.map((region) => (
              <button
                key={region.id}
                type="button"
                className="uil-all-row"
                data-active={region.id === activeRegionId ? "true" : undefined}
                onClick={() => focusRegion(region.id)}
              >
                <Icon name={region.icon} size={14} />
                <span className="uil-all-row-name">{t(region.titleKey)}</span>
                <span className="uil-all-row-desc">{t(region.descKey)}</span>
                {region.id === activeRegionId && <Icon name="check" size={13} />}
              </button>
            ))}
            <button
              type="button"
              className="uil-all-row"
              data-active={isPrivateActive ? "true" : undefined}
              onClick={() => focusRegion(COMPOSER_SAVED_PROMPTS_REGION)}
            >
              <Icon name="spark" size={14} />
              <span className="uil-all-row-name">{t("settings-ui-layout.slot_composer_saved_prompts")}</span>
              <span className="uil-all-row-desc">
                {t("settings-ui-layout.private_owner_badge", { assistant: assistantName })}
              </span>
              {isPrivateActive && <Icon name="check" size={13} />}
            </button>
          </div>
        )}
      </div>
    </section>
  );
}
