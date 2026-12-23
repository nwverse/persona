// Domain-grouped left region directory + narrow-screen (<768px) collapsible region selector (#39408).
import { useState } from "react";
import { t } from "../../../i18n";
import { Icon, type IconName } from "../../../ui/icons";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import { WORKBENCH_DOMAINS, type WorkbenchDomainDef } from "../interface-layout-catalog";
import type { ResolvedWorkbenchRegion } from "../interface-layout-model";
import type { FeedFilter } from "./projection";
import type { WorkbenchController } from "./useWorkbenchController";
import type { SearchEntry } from "./workbenchSearchIndex";

export interface DirectoryRegionRow {
  id: string;
  title: string;
  icon: IconName;
  modified: boolean;
  hiddenCount: number;
  isPrivate?: boolean;
  matchedItems: readonly SearchEntry[];
}

export interface DirectoryDomainGroup {
  id: string;
  title: string;
  rows: DirectoryRegionRow[];
}

export function buildDirectoryGroups({
  visibleRegions,
  privateModified,
  privateHiddenCount,
  assistantName,
  feedFilter,
  retainedRegionIds,
  searchQuery,
  matchedEntriesByRegion,
}: {
  visibleRegions: readonly ResolvedWorkbenchRegion[];
  privateModified: boolean;
  privateHiddenCount: number;
  assistantName: string;
  feedFilter: FeedFilter;
  retainedRegionIds: ReadonlySet<string>;
  searchQuery: string;
  matchedEntriesByRegion: ReadonlyMap<string, readonly SearchEntry[]>;
}): DirectoryDomainGroup[] {
  const trimmed = searchQuery.trim();
  const hasSearch = trimmed.length > 0;

  const passesFilter = (regionId: string, modified: boolean, hiddenCount: number) => {
    if (hasSearch && !matchedEntriesByRegion.has(regionId)) return false;
    if (feedFilter === "modified") return modified || retainedRegionIds.has(regionId);
    if (feedFilter === "hidden") return hiddenCount > 0 || retainedRegionIds.has(regionId);
    if (feedFilter === "all") return true;
    const region = visibleRegions.find((r) => r.region.id === regionId);
    if (region) return region.region.domain === feedFilter;
    return regionId === COMPOSER_SAVED_PROMPTS_REGION && feedFilter === "chat";
  };

  const groups: DirectoryDomainGroup[] = [];

  for (const domain of WORKBENCH_DOMAINS as readonly WorkbenchDomainDef[]) {
    const rows: DirectoryRegionRow[] = [];
    for (const resolved of visibleRegions) {
      if (resolved.region.domain !== domain.id) continue;
      const hiddenCount = resolved.items.filter((e) => e.visibility === "hidden").length;
      if (!passesFilter(resolved.region.id, resolved.modified, hiddenCount)) continue;
      const matches = (matchedEntriesByRegion.get(resolved.region.id) ?? []).filter(
        (m) => m.kind !== "region",
      );
      rows.push({
        id: resolved.region.id,
        title: t(resolved.region.titleKey),
        icon: resolved.region.icon,
        modified: resolved.modified,
        hiddenCount,
        matchedItems: matches,
      });
    }
    if (rows.length > 0) {
      groups.push({ id: domain.id, title: t(domain.titleKey), rows });
    }
  }

  if (passesFilter(COMPOSER_SAVED_PROMPTS_REGION, privateModified, privateHiddenCount)) {
    const privateMatches = (matchedEntriesByRegion.get(COMPOSER_SAVED_PROMPTS_REGION) ?? []).filter(
      (m) => m.kind !== "region",
    );
    groups.push({
      id: "assistant-private",
      title: t("settings-ui-layout.private_domain_title", { assistant: assistantName }),
      rows: [
        {
          id: COMPOSER_SAVED_PROMPTS_REGION,
          title: t("settings-ui-layout.slot_composer_saved_prompts"),
          icon: "spark",
          modified: privateModified,
          hiddenCount: privateHiddenCount,
          isPrivate: true,
          matchedItems: privateMatches,
        },
      ],
    });
  }

  return groups;
}

export interface RegionDirectoryProps {
  controller: WorkbenchController;
  groups: readonly DirectoryDomainGroup[];
  activeRegionId: string;
  searchQuery: string;
  onSelectRegion: (regionId: string) => void;
  onSelectMatchedItem: (regionId: string, itemId: string) => void;
  onClearFilters: () => void;
}

export function RegionDirectory({
  groups,
  activeRegionId,
  searchQuery,
  onSelectRegion,
  onSelectMatchedItem,
  onClearFilters,
}: RegionDirectoryProps) {
  const [mobileOpen, setMobileOpen] = useState(false);

  const allRows = groups.flatMap((g) => g.rows);
  const activeRow = allRows.find((r) => r.id === activeRegionId) ?? allRows[0] ?? null;
  const activeGroup = groups.find((g) => g.rows.some((r) => r.id === activeRow?.id)) ?? groups[0] ?? null;

  const handleChooseRegion = (regionId: string) => {
    onSelectRegion(regionId);
    setMobileOpen(false);
  };

  const handleChooseItem = (regionId: string, itemId: string) => {
    onSelectMatchedItem(regionId, itemId);
    setMobileOpen(false);
  };

  const renderGroupList = (prefix: "desktop" | "mobile") => {
    if (groups.length === 0) {
      return (
        <div className="uil-dir-empty" data-testid={prefix === "desktop" ? "uil-dir-empty" : undefined}>
          <p className="uil-dir-empty-text">
            {searchQuery.trim()
              ? t("settings-ui-layout.search_no_results", { query: searchQuery.trim() })
              : t("settings-ui-layout.filter_empty")}
          </p>
          <button type="button" className="uil-subtle-btn" onClick={onClearFilters}>
            {t("settings-ui-layout.dir_clear_filters")}
          </button>
        </div>
      );
    }

    return (
      <div className="uil-dir-groups">
        {groups.map((group) => (
          <div
            key={group.id}
            className="uil-dir-group"
            data-dir-domain={prefix === "desktop" ? group.id : undefined}
          >
            <div className="uil-dir-group-head">
              <span className="uil-dir-group-title">{group.title}</span>
              <span className="uil-dir-group-count">{group.rows.length}</span>
            </div>
            <div className="uil-dir-list" role="listbox" aria-label={group.title}>
              {group.rows.map((row) => {
                const selected = row.id === activeRegionId;
                return (
                  <div key={row.id} className="uil-dir-entry-wrap">
                    <button
                      type="button"
                      role="option"
                      aria-selected={selected}
                      className="uil-dir-item"
                      data-dir-region={prefix === "desktop" ? row.id : undefined}
                      data-mobile-dir-region={prefix === "mobile" ? row.id : undefined}
                      data-active={selected ? "true" : undefined}
                      onClick={() => handleChooseRegion(row.id)}
                    >
                      <Icon name={row.icon} size={13} stroke={1.85} className="uil-dir-item-icon" />
                      <span className="uil-dir-item-label">{row.title}</span>
                      <span className="uil-dir-item-meta">
                        {row.modified && (
                          <span
                            className="uil-modified-dot"
                            title={t("settings-ui-layout.feed_modified_badge")}
                          />
                        )}
                        {row.hiddenCount > 0 && (
                          <span
                            className="uil-dir-hidden-badge"
                            title={t("settings-ui-layout.live_preview_hidden_count", { count: row.hiddenCount })}
                          >
                            <Icon name="eyeOff" size={10} />
                            <span>{row.hiddenCount}</span>
                          </span>
                        )}
                      </span>
                    </button>

                    {searchQuery.trim().length > 0 && row.matchedItems.length > 0 && (
                      <div className="uil-dir-match-chips">
                        {row.matchedItems.slice(0, 4).map((match) => (
                          <button
                            key={match.key}
                            type="button"
                            className="uil-dir-match-chip"
                            data-dir-match-item={prefix === "desktop" ? match.itemId : undefined}
                            onClick={() => {
                              if (match.itemId) handleChooseItem(row.id, match.itemId);
                              else handleChooseRegion(row.id);
                            }}
                          >
                            <span className="truncate">{match.title}</span>
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          </div>
        ))}
      </div>
    );
  };

  return (
    <>
      {/* Mobile (<768px) compact collapsible region selector */}
      <div className="uil-mobile-dir" data-testid="uil-mobile-region-picker">
        <button
          type="button"
          className="uil-mobile-dir-trigger"
          aria-expanded={mobileOpen}
          aria-label={t("settings-ui-layout.mobile_picker_aria")}
          onClick={() => setMobileOpen((v) => !v)}
        >
          {activeRow && (
            <Icon name={activeRow.icon} size={14} stroke={1.9} className="shrink-0 text-accent-ink" />
          )}
          <span className="uil-mobile-dir-copy">
            <span className="uil-mobile-dir-title">
              {activeRow ? activeRow.title : t("settings-ui-layout.mobile_picker_empty")}
            </span>
            {activeGroup && <span className="uil-mobile-dir-domain">{activeGroup.title}</span>}
          </span>
          <span className="uil-mobile-dir-count">{allRows.length}</span>
          <Icon name={mobileOpen ? "chevronUp" : "chevron"} size={12} stroke={2} className="shrink-0 text-ink-3" />
        </button>

        {mobileOpen && (
          <div className="uil-mobile-dir-drawer" data-testid="uil-mobile-region-drawer">
            {renderGroupList("mobile")}
          </div>
        )}
      </div>

      {/* Desktop (>=768px) sticky left domain-grouped directory */}
      <nav
        className="uil-dir-pane"
        data-testid="uil-region-directory"
        aria-label={t("settings-ui-layout.dir_aria")}
      >
        {renderGroupList("desktop")}
      </nav>
    </>
  );
}
