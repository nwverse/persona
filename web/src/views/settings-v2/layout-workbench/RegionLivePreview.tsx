// 1:1 native-scale Single-Region Live Micro Preview for the Scheme A two-pane workspace (#39408).
// Renders strictly at 100% scale (zero transform scaling) with clear visual separation between
// directly exposed controls ("Visible") and tucked overflow controls ("In More"), supporting
// explicit Composer left/right + bottom-bar slots (#39209), limit spillover (#39145/#39259),
// module-gated resolved entries, and instant click-to-focus.
import { t } from "../../../i18n";
import { uIPlacementSlotID } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import type { ResolvedWorkbenchItem, ResolvedWorkbenchRegion } from "../interface-layout-model";
import { activeDestinationOf } from "./EntryPresentationControls";
import { navPagePlacementId } from "./preview/previewShared";
import type { WorkbenchController } from "./useWorkbenchController";

export interface RegionLivePreviewProps {
  controller: WorkbenchController;
  isPrivate: boolean;
  resolved: ResolvedWorkbenchRegion;
  focusedItemId: string | null;
  onFocusItem: (itemId: string) => void;
}

interface PartitionedEntry {
  entry: ResolvedWorkbenchItem;
  spilled?: boolean;
}

function renderEntryChipContent(entry: ResolvedWorkbenchItem) {
  const { item, variant } = entry;
  const label = t(item.titleKey);

  // Entry-variant faithful 1:1 micro rendering
  if (item.id === "core/composer.context-meter") {
    if (variant === "ring") {
      return (
        <>
          <svg width={13} height={13} viewBox="0 0 16 16" fill="none" aria-hidden="true" className="uil-meter-glyph-ring">
            <circle cx="8" cy="8" r="5.5" strokeWidth="2" className="uil-meter-glyph-ring-track" />
            <circle
              cx="8"
              cy="8"
              r="5.5"
              strokeWidth="2"
              strokeLinecap="round"
              strokeDasharray="34.56"
              strokeDashoffset="14"
              className="uil-meter-glyph-ring-arc"
            />
          </svg>
          <span className="uil-lp-chip-label">62%</span>
        </>
      );
    }
    if (variant === "percent") {
      return <span className="uil-lp-chip-label uil-lp-mono">62%</span>;
    }
    return (
      <>
        <span className="uil-meter-glyph-bar" aria-hidden="true">
          <span className="uil-meter-glyph-bar-fill" />
        </span>
        <span className="uil-lp-chip-label">62%</span>
      </>
    );
  }

  if (item.id === "core/message.turn-usage") {
    return (
      <span className="uil-lp-chip-label" data-turn-usage-variant={variant ?? "summary"}>
        {variant === "compact" ? "$0.04" : `${label} · $0.04`}
      </span>
    );
  }

  if (item.id === "core/navigation.sidebar-usage") {
    if (variant === "icon") {
      return <Icon name={item.icon} size={13} stroke={1.85} />;
    }
    return (
      <>
        <Icon name={item.icon} size={13} stroke={1.85} />
        <span className="uil-lp-chip-label">{variant === "compact" ? "50% · +1" : `${label} · 50%`}</span>
      </>
    );
  }

  if (item.id === "core/navigation.sidebar-spaces") {
    if (variant === "icon") {
      return <Icon name={item.icon} size={13} stroke={1.85} />;
    }
    if (variant === "icon-badge") {
      return (
        <>
          <Icon name={item.icon} size={13} stroke={1.85} />
          <span className="uil-lp-chip-count">2</span>
        </>
      );
    }
  }

  if (
    variant === "icon" ||
    (variant === "compact" &&
      (item.id === "core/composer.permission-mode" || item.id === "core/composer.status-workspace"))
  ) {
    return <Icon name={item.icon} size={13} stroke={1.85} />;
  }

  return (
    <>
      <Icon name={item.icon} size={13} stroke={1.85} />
      <span className="uil-lp-chip-label">{label}</span>
    </>
  );
}

interface PartitionResult {
  exposed: PartitionedEntry[];
  more: PartitionedEntry[];
  hiddenCount: number;
  hasSlotSplit: boolean;
  hasLeftRightSlots: boolean;
  inComposerLeft: PartitionedEntry[];
  inComposerRight: PartitionedEntry[];
  inComposer: PartitionedEntry[];
  bottomBar: PartitionedEntry[];
}

function partitionRegionEntries(resolved: ResolvedWorkbenchRegion): PartitionResult {
  const { region, items, limit } = resolved;
  const hasSlotSplit =
    region.containerKind === "ordered_with_more" &&
    items.some((e) => (e.entryChoices?.slots?.length ?? 0) > 0);

  if (hasSlotSplit) {
    const hasLeftRightSlots = items.some(
      (e) =>
        e.entryChoices?.slots?.includes(uIPlacementSlotID("in-composer-left")) ||
        e.entryChoices?.slots?.includes(uIPlacementSlotID("in-composer-right")),
    );
    const inComposerLeft: PartitionedEntry[] = [];
    const inComposerRight: PartitionedEntry[] = [];
    const inComposer: PartitionedEntry[] = [];
    const bottomBar: PartitionedEntry[] = [];
    const more: PartitionedEntry[] = [];
    let hiddenCount = 0;

    for (const entry of items) {
      const dest = activeDestinationOf(entry);
      if (dest === "hidden") {
        hiddenCount += 1;
      } else if (dest === "more") {
        more.push({ entry });
      } else if (dest === "bottom-bar") {
        bottomBar.push({ entry });
      } else if (hasLeftRightSlots) {
        const goesLeft =
          dest === "in-composer-left" ||
          (dest !== "in-composer-right" &&
            (entry.item.id === "core/composer.open-attachments" ||
              entry.item.id === "core/composer.permission-mode"));
        if (goesLeft) inComposerLeft.push({ entry });
        else inComposerRight.push({ entry });
      } else {
        inComposer.push({ entry });
      }
    }
    return {
      exposed: hasLeftRightSlots
        ? [...inComposerLeft, ...inComposerRight, ...bottomBar]
        : [...inComposer, ...bottomBar],
      more,
      hiddenCount,
      hasSlotSplit: true,
      hasLeftRightSlots,
      inComposerLeft,
      inComposerRight,
      inComposer,
      bottomBar,
    };
  }

  const exposed: PartitionedEntry[] = [];
  const more: PartitionedEntry[] = [];
  let hiddenCount = 0;
  let editableExposed = 0;
  // Zero first in limitConfig.options (e.g. core/conversation.header) means "all exposed move to More";
  // zero last (e.g. sidebar-conversations) means "unlimited / All".
  const zeroMeansNoneExposed = region.limitConfig?.options[0] === 0;
  const applyOverflowLimit =
    region.containerKind === "ordered_with_more" &&
    limit !== undefined &&
    (limit > 0 || (limit === 0 && zeroMeansNoneExposed));

  for (const entry of items) {
    if (entry.visibility === "hidden") {
      hiddenCount += 1;
      continue;
    }
    if (entry.visibility === "more") {
      more.push({ entry });
      continue;
    }
    // Pinned / exposed item
    if (entry.source === "protected" || entry.item.hostProtected) {
      // Skip the synthetic "More" button itself from exposed bar since we render the explicit More zone right below.
      if (entry.item.id === "protected/header.more") continue;
      exposed.push({ entry });
      continue;
    }
    if (applyOverflowLimit && limit !== undefined) {
      if (editableExposed >= limit) {
        more.push({ entry, spilled: true });
        continue;
      }
      editableExposed += 1;
    }
    exposed.push({ entry });
  }

  return {
    exposed,
    more,
    hiddenCount,
    hasSlotSplit: false,
    hasLeftRightSlots: false,
    inComposerLeft: [],
    inComposerRight: [],
    inComposer: [],
    bottomBar: [],
  };
}

export function RegionLivePreview({
  controller,
  isPrivate,
  resolved,
  focusedItemId,
  onFocusItem,
}: RegionLivePreviewProps) {
  const { layout, sidebar } = controller;
  const { privateResolved, assistantName } = layout;
  const { navArrangement, sharedOmittedEntries, localHiddenPageEntries } = sidebar;

  // ── Case 1: Assistant-private Saved Prompts ──
  if (isPrivate) {
    const pinned = privateResolved.items.filter((e) => e.visibility === "pinned");
    const inMore = privateResolved.items.filter((e) => e.visibility === "more");
    const hiddenCount = privateResolved.items.filter((e) => e.visibility === "hidden").length;
    const allHidden = privateResolved.items.length > 0 && pinned.length === 0 && inMore.length === 0;

    return (
      <div className="uil-lp-well" data-testid="uil-live-preview" data-preview-region={COMPOSER_SAVED_PROMPTS_REGION}>
        <div className="uil-lp-head">
          <span className="uil-lp-title">{t("settings-ui-layout.live_preview_title")}</span>
          {hiddenCount > 0 && (
            <span className="uil-lp-hidden-note">
              <Icon name="eyeOff" size={11} />
              <span>{t("settings-ui-layout.live_preview_hidden_count", { count: hiddenCount })}</span>
            </span>
          )}
        </div>

        {privateResolved.items.length === 0 ? (
          <div className="uil-lp-empty" data-preview-empty="no-items">
            <Icon name="spark" size={13} className="text-ink-3" />
            <span>{t("settings-ui-layout.private_empty", { assistant: assistantName })}</span>
          </div>
        ) : allHidden ? (
          <div className="uil-lp-empty" data-preview-empty="all-hidden">
            <Icon name="eyeOff" size={14} className="text-ink-3" />
            <span>{t("settings-ui-layout.live_preview_all_hidden")}</span>
          </div>
        ) : (
          <div className="uil-lp-zones">
            <div className="uil-lp-zone" data-preview-zone="exposed">
              <div className="uil-lp-zone-label">
                <span>{t("settings-ui-layout.live_preview_exposed")}</span>
                <span className="uil-lp-zone-count">{pinned.length}</span>
              </div>
              {pinned.length === 0 ? (
                <p className="uil-lp-zone-empty">{t("settings-ui-layout.live_preview_exposed_empty")}</p>
              ) : (
                <div className="uil-lp-bar">
                  {pinned.map((entry) => {
                    const label = entry.name ? `/${entry.name}` : entry.promptId;
                    const focused = focusedItemId === entry.id;
                    return (
                      <button
                        key={entry.id}
                        type="button"
                        className="uil-lp-chip"
                        data-preview-item={entry.id}
                        data-focused={focused ? "true" : undefined}
                        onClick={() => onFocusItem(entry.id)}
                      >
                        <Icon name="spark" size={12} stroke={1.9} />
                        <span className="uil-lp-chip-label">{label}</span>
                      </button>
                    );
                  })}
                </div>
              )}
            </div>

            <div className="uil-lp-zone uil-lp-zone-more" data-preview-zone="more">
              <div className="uil-lp-zone-label">
                <Icon name="more" size={12} />
                <span>{t("settings-ui-layout.live_preview_in_more", { count: inMore.length })}</span>
              </div>
              {inMore.length === 0 ? (
                <p className="uil-lp-zone-empty">{t("settings-ui-layout.live_preview_more_empty")}</p>
              ) : (
                <div className="uil-lp-bar">
                  {inMore.map((entry) => {
                    const label = entry.name ? `/${entry.name}` : entry.promptId;
                    const focused = focusedItemId === entry.id;
                    return (
                      <button
                        key={entry.id}
                        type="button"
                        className="uil-lp-chip uil-lp-chip-more"
                        data-preview-item={entry.id}
                        data-focused={focused ? "true" : undefined}
                        onClick={() => onFocusItem(entry.id)}
                      >
                        <Icon name="spark" size={12} stroke={1.8} />
                        <span className="uil-lp-chip-label">{label}</span>
                      </button>
                    );
                  })}
                </div>
              )}
            </div>
          </div>
        )}
      </div>
    );
  }

  const { region, items, limit } = resolved;

  // ── Case 2: Grouped Sidebar Navigation (`core/navigation.sidebar-pages`) ──
  if (region.containerKind === "grouped_nav") {
    const exposedTotal =
      navArrangement.top.length +
      navArrangement.groups.reduce((sum, g) => sum + g.pages.length, 0);
    const hiddenTotal = sharedOmittedEntries.length + localHiddenPageEntries.length;

    return (
      <div className="uil-lp-well" data-testid="uil-live-preview" data-preview-region={region.id}>
        <div className="uil-lp-head">
          <span className="uil-lp-title">{t("settings-ui-layout.live_preview_title")}</span>
          {hiddenTotal > 0 && (
            <span className="uil-lp-hidden-note">
              <Icon name="eyeOff" size={11} />
              <span>{t("settings-ui-layout.live_preview_hidden_count", { count: hiddenTotal })}</span>
            </span>
          )}
        </div>

        <div className="uil-lp-zones">
          <div className="uil-lp-zone" data-preview-zone="exposed">
            <div className="uil-lp-zone-label">
              <span>{t("settings-ui-layout.live_preview_exposed")}</span>
              <span className="uil-lp-zone-count">{exposedTotal}</span>
            </div>
            <div className="uil-lp-nav-groups">
              {navArrangement.top.length > 0 && (
                <div className="uil-lp-bar">
                  {navArrangement.top.map((page) => {
                    const pid = navPagePlacementId(page.k);
                    return (
                      <button
                        key={page.k}
                        type="button"
                        className="uil-lp-chip"
                        data-preview-item={pid}
                        data-focused={focusedItemId === pid ? "true" : undefined}
                        onClick={() => onFocusItem(pid)}
                      >
                        <Icon name={page.icon} size={13} stroke={1.85} />
                        <span className="uil-lp-chip-label">{page.label}</span>
                      </button>
                    );
                  })}
                </div>
              )}
              {navArrangement.groups.map((grp) =>
                grp.pages.length > 0 ? (
                  <div key={grp.id} className="uil-lp-nav-group-row" data-preview-nav-group={grp.id}>
                    <span className="uil-lp-nav-group-tag">{grp.title}</span>
                    <div className="uil-lp-bar">
                      {grp.pages.map((page) => {
                        const pid = navPagePlacementId(page.k);
                        return (
                          <button
                            key={page.k}
                            type="button"
                            className="uil-lp-chip"
                            data-preview-item={pid}
                            data-focused={focusedItemId === pid ? "true" : undefined}
                            onClick={() => onFocusItem(pid)}
                          >
                            <Icon name={page.icon} size={13} stroke={1.85} />
                            <span className="uil-lp-chip-label">{page.label}</span>
                          </button>
                        );
                      })}
                    </div>
                  </div>
                ) : null,
              )}
            </div>
          </div>

          <div className="uil-lp-zone uil-lp-zone-more" data-preview-zone="more">
            <div className="uil-lp-zone-label">
              <Icon name="more" size={12} />
              <span>{t("settings-ui-layout.live_preview_in_more", { count: navArrangement.more.length })}</span>
            </div>
            {navArrangement.more.length === 0 ? (
              <p className="uil-lp-zone-empty">{t("settings-ui-layout.live_preview_more_empty")}</p>
            ) : (
              <div className="uil-lp-bar">
                {navArrangement.more.map((page) => {
                  const pid = navPagePlacementId(page.k);
                  return (
                    <button
                      key={page.k}
                      type="button"
                      className="uil-lp-chip uil-lp-chip-more"
                      data-preview-item={pid}
                      data-focused={focusedItemId === pid ? "true" : undefined}
                      onClick={() => onFocusItem(pid)}
                    >
                      <Icon name={page.icon} size={13} stroke={1.8} />
                      <span className="uil-lp-chip-label">{page.label}</span>
                    </button>
                  );
                })}
              </div>
            )}
          </div>
        </div>
      </div>
    );
  }

  // ── Case 3: Style-only / no-items region ──
  if (items.length === 0) {
    const activeVariant = region.variants.find((v) => v.id === resolved.variant) ?? region.variants[0];
    return (
      <div className="uil-lp-well" data-testid="uil-live-preview" data-preview-region={region.id}>
        <div className="uil-lp-head">
          <span className="uil-lp-title">{t("settings-ui-layout.live_preview_title")}</span>
        </div>
        <div className="uil-lp-style-summary" data-preview-zone="style">
          <Icon name={region.icon} size={15} className="text-accent-ink" />
          <div className="min-w-0 flex-1">
            <div className="uil-lp-style-name">{activeVariant ? t(activeVariant.titleKey) : t(region.titleKey)}</div>
            <div className="uil-lp-style-desc">{activeVariant ? t(activeVariant.descKey) : t(region.descKey)}</div>
          </div>
        </div>
      </div>
    );
  }

  // ── Case 4: Standard, Slot-Split Composer (#39209 L/R + bottom-bar), Overview Cards, and Process Blocks ──
  const {
    exposed,
    more,
    hiddenCount,
    hasSlotSplit,
    hasLeftRightSlots,
    inComposerLeft,
    inComposerRight,
    inComposer,
    bottomBar,
  } = partitionRegionEntries(resolved);
  const allHidden = exposed.length === 0 && more.length === 0;
  const isOverviewCards = region.containerKind === "overview_cards";
  const isProcessBlocks = region.id === "core/message.process-blocks";
  const showMoreZone = more.length > 0 || (region.containerKind === "ordered_with_more" && !allHidden);

  const renderChip = ({ entry, spilled }: PartitionedEntry, variantTone: "exposed" | "more") => {
    const isFocused = focusedItemId === entry.item.id;
    const isProtected = entry.source === "protected" || Boolean(entry.item.hostProtected);
    const label = t(entry.item.titleKey);
    return (
      <button
        key={entry.item.id}
        type="button"
        className={`uil-lp-chip${variantTone === "more" ? " uil-lp-chip-more" : ""}${isOverviewCards ? " uil-lp-card-chip" : ""}${isProcessBlocks ? " uil-lp-block-chip" : ""}`}
        data-preview-item={entry.item.id}
        data-focused={isFocused ? "true" : undefined}
        data-protected={isProtected ? "true" : undefined}
        data-spilled={spilled ? "true" : undefined}
        title={spilled ? `${label} · ${t("settings-ui-layout.live_preview_overflow_hint")}` : label}
        onClick={() => onFocusItem(entry.item.id)}
      >
        {renderEntryChipContent(entry)}
        {isProtected && <Icon name="lock" size={10} className="uil-lp-lock-icon" />}
        {spilled && <span className="uil-lp-spill-tag">{t("settings-ui-layout.live_preview_overflow_tag")}</span>}
      </button>
    );
  };

  return (
    <div className="uil-lp-well" data-testid="uil-live-preview" data-preview-region={region.id}>
      <div className="uil-lp-head">
        <span className="uil-lp-title">{t("settings-ui-layout.live_preview_title")}</span>
        <div className="uil-lp-head-meta">
          {region.limitConfig && limit !== undefined && limit > 0 && (
            <span className="uil-lp-meta-pill">
              {t("settings-ui-layout.live_preview_limit_badge", { count: limit })}
            </span>
          )}
          {hiddenCount > 0 && (
            <span className="uil-lp-hidden-note" data-testid="uil-live-preview-hidden-count">
              <Icon name="eyeOff" size={11} />
              <span>{t("settings-ui-layout.live_preview_hidden_count", { count: hiddenCount })}</span>
            </span>
          )}
        </div>
      </div>

      {allHidden ? (
        <div className="uil-lp-empty" data-preview-empty="all-hidden">
          <Icon name="eyeOff" size={14} className="text-ink-3" />
          <span>{t("settings-ui-layout.live_preview_all_hidden")}</span>
        </div>
      ) : hasSlotSplit ? (
        <div className="uil-lp-zones">
          {hasLeftRightSlots ? (
            <div className="uil-lp-slot-pair">
              <div className="uil-lp-zone" data-preview-zone="exposed" data-preview-slot="in-composer-left">
                <div className="uil-lp-zone-label">
                  <span>{t("settings-ui-layout.dest_in_composer_left")}</span>
                  <span className="uil-lp-zone-count">{inComposerLeft.length}</span>
                </div>
                {inComposerLeft.length === 0 ? (
                  <p className="uil-lp-zone-empty">{t("settings-ui-layout.live_preview_exposed_empty")}</p>
                ) : (
                  <div className="uil-lp-bar">{inComposerLeft.map((p) => renderChip(p, "exposed"))}</div>
                )}
              </div>

              <div className="uil-lp-zone" data-preview-zone="exposed-right" data-preview-slot="in-composer-right">
                <div className="uil-lp-zone-label">
                  <span>{t("settings-ui-layout.dest_in_composer_right")}</span>
                  <span className="uil-lp-zone-count">{inComposerRight.length}</span>
                </div>
                {inComposerRight.length === 0 ? (
                  <p className="uil-lp-zone-empty">{t("settings-ui-layout.live_preview_exposed_empty")}</p>
                ) : (
                  <div className="uil-lp-bar">{inComposerRight.map((p) => renderChip(p, "exposed"))}</div>
                )}
              </div>
            </div>
          ) : (
            <div className="uil-lp-zone" data-preview-zone="exposed" data-preview-slot="in-composer">
              <div className="uil-lp-zone-label">
                <span>{t("settings-ui-layout.dest_in_composer")}</span>
                <span className="uil-lp-zone-count">{inComposer.length}</span>
              </div>
              {inComposer.length === 0 ? (
                <p className="uil-lp-zone-empty">{t("settings-ui-layout.live_preview_exposed_empty")}</p>
              ) : (
                <div className="uil-lp-bar">{inComposer.map((p) => renderChip(p, "exposed"))}</div>
              )}
            </div>
          )}

          <div className="uil-lp-zone" data-preview-zone="exposed-bottom" data-preview-slot="bottom-bar">
            <div className="uil-lp-zone-label">
              <span>{t("settings-ui-layout.dest_bottom_bar")}</span>
              <span className="uil-lp-zone-count">{bottomBar.length}</span>
            </div>
            {bottomBar.length === 0 ? (
              <p className="uil-lp-zone-empty">{t("settings-ui-layout.live_preview_exposed_empty")}</p>
            ) : (
              <div className="uil-lp-bar">{bottomBar.map((p) => renderChip(p, "exposed"))}</div>
            )}
          </div>

          <div className="uil-lp-zone uil-lp-zone-more" data-preview-zone="more">
            <div className="uil-lp-zone-label">
              <Icon name="plus" size={11} stroke={2.1} />
              <span>{t("settings-ui-layout.live_preview_in_plus", { count: more.length })}</span>
            </div>
            {more.length === 0 ? (
              <p className="uil-lp-zone-empty">{t("settings-ui-layout.live_preview_more_empty")}</p>
            ) : (
              <div className="uil-lp-bar">{more.map((p) => renderChip(p, "more"))}</div>
            )}
          </div>
        </div>
      ) : (
        <div className="uil-lp-zones">
          <div className="uil-lp-zone" data-preview-zone="exposed">
            <div className="uil-lp-zone-label">
              <span>{t("settings-ui-layout.live_preview_exposed")}</span>
              <span className="uil-lp-zone-count">{exposed.length}</span>
            </div>
            {exposed.length === 0 ? (
              <p className="uil-lp-zone-empty">{t("settings-ui-layout.live_preview_exposed_empty")}</p>
            ) : (
              <div
                className={
                  isOverviewCards
                    ? "uil-lp-cards-grid"
                    : isProcessBlocks
                      ? "uil-lp-blocks-stack"
                      : "uil-lp-bar"
                }
              >
                {exposed.map((p) => renderChip(p, "exposed"))}
              </div>
            )}
          </div>

          {showMoreZone && (
            <div className="uil-lp-zone uil-lp-zone-more" data-preview-zone="more">
              <div className="uil-lp-zone-label">
                <Icon name="more" size={12} />
                <span>{t("settings-ui-layout.live_preview_in_more", { count: more.length })}</span>
              </div>
              {more.length === 0 ? (
                <p className="uil-lp-zone-empty">{t("settings-ui-layout.live_preview_more_empty")}</p>
              ) : (
                <div className="uil-lp-bar">{more.map((p) => renderChip(p, "more"))}</div>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
