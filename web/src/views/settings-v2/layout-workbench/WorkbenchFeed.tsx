// Default Scheme A non-fullscreen two-pane workspace for Settings > Interface Layout (#39408).
// Consolidates the single-row TwoPaneToolbar, left domain-grouped RegionDirectory, and right focused
// RegionWorkspace (with 1:1 native-scale RegionLivePreview), while keeping sticky filter retention (#38854).
import { useCallback, useEffect, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { Icon } from "../../../ui/icons";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import { WORKBENCH_DOMAINS } from "../interface-layout-catalog";
import type { ResolvedWorkbenchRegion } from "../interface-layout-model";
import { visibleWorkbenchRegions } from "./projection";
import {
  RegionDirectory,
  type DirectoryDomainGroup,
  type DirectoryRegionRow,
} from "./RegionDirectory";
import { RegionWorkspace } from "./RegionWorkspace";
import { TwoPaneToolbar } from "./TwoPaneToolbar";
import type { WorkbenchController } from "./useWorkbenchController";
import {
  buildWorkbenchSearchEntries,
  collectServerHostsByEntry,
  scoreSearchEntry,
  type SearchEntry,
} from "./workbenchSearchIndex";

const EMPTY_REGION_IDS: ReadonlySet<string> = new Set();
const EMPTY_ITEMS_BY_REGION: ReadonlyMap<string, ReadonlySet<string>> = new Map();

export interface WorkbenchFeedProps {
  controller: WorkbenchController;
}

export function WorkbenchFeed({ controller }: WorkbenchFeedProps) {
  const { navigation, layout, sidebar, edits } = controller;
  const {
    previewHost,
    effectiveScope,
    feedFilter,
    setFeedFilter,
    searchQuery,
    setSearchQuery,
    activeRegionId,
    focusRegion,
    focusControlInWorkspace,
  } = navigation;
  const {
    snapshot,
    assistantName,
    resolvedRegions,
    visibleRegions,
    regionsById,
    activeResolved,
    privateResolved,
    privateHiddenCount,
    feedDomains: baseFeedDomains,
    showPrivateSavedPromptsInFeed: baseShowPrivateSavedPromptsInFeed,
  } = layout;
  const {
    handleResetRegion: commitResetRegion,
    handleResetPrivateSavedPrompts: commitResetPrivateSavedPrompts,
  } = edits;

  // Keep regions and rows edited during an active Hidden / Modified filter in place until the user
  // switches feedFilter or effectiveScope, so misclicks can be reversed immediately (#38854).
  const isRetainingFilter = feedFilter === "hidden" || feedFilter === "modified";
  const retentionKey = `${feedFilter}\0${effectiveScope}`;
  const [retention, setRetention] = useState<{
    key: string;
    regionIds: ReadonlySet<string>;
    itemsByRegion: ReadonlyMap<string, ReadonlySet<string>>;
  }>({
    key: retentionKey,
    regionIds: EMPTY_REGION_IDS,
    itemsByRegion: EMPTY_ITEMS_BY_REGION,
  });
  if (retention.key !== retentionKey) {
    setRetention({
      key: retentionKey,
      regionIds: EMPTY_REGION_IDS,
      itemsByRegion: EMPTY_ITEMS_BY_REGION,
    });
  }

  const activeRetainedRegions = retention.key === retentionKey ? retention.regionIds : EMPTY_REGION_IDS;
  const activeRetainedItemsByRegion = retention.key === retentionKey ? retention.itemsByRegion : EMPTY_ITEMS_BY_REGION;

  const retainFeedRegion = useCallback(
    (regionId: string, itemIds?: readonly string[]) => {
      if (!isRetainingFilter) return;
      setRetention((prev) => {
        const baseRegions = prev.key === retentionKey ? prev.regionIds : EMPTY_REGION_IDS;
        const baseItems = prev.key === retentionKey ? prev.itemsByRegion : EMPTY_ITEMS_BY_REGION;
        const hasRegion = baseRegions.has(regionId);
        const existingItems = baseItems.get(regionId);
        const hasAllItems = !itemIds?.length || itemIds.every((id) => existingItems?.has(id));
        if (prev.key === retentionKey && hasRegion && hasAllItems) return prev;

        const nextRegions = hasRegion ? baseRegions : new Set(baseRegions).add(regionId);
        let nextItems = baseItems;
        if (itemIds?.length) {
          const merged = new Set(existingItems);
          for (const id of itemIds) merged.add(id);
          const updated = new Map(baseItems);
          updated.set(regionId, merged);
          nextItems = updated;
        }
        return { key: retentionKey, regionIds: nextRegions, itemsByRegion: nextItems };
      });
    },
    [isRetainingFilter, retentionKey],
  );

  const handleResetRegion = useCallback(
    (resolved: ResolvedWorkbenchRegion) => {
      if (isRetainingFilter) {
        const hiddenIds =
          feedFilter === "hidden"
            ? resolved.items.filter((e) => e.visibility === "hidden").map((e) => e.item.id)
            : undefined;
        retainFeedRegion(resolved.region.id, hiddenIds);
      }
      commitResetRegion(resolved);
    },
    [commitResetRegion, feedFilter, isRetainingFilter, retainFeedRegion],
  );

  const handleResetPrivateSavedPrompts = useCallback(() => {
    if (isRetainingFilter) {
      const hiddenIds =
        feedFilter === "hidden"
          ? privateResolved.items.filter((e) => e.visibility === "hidden").map((e) => e.id)
          : undefined;
      retainFeedRegion(COMPOSER_SAVED_PROMPTS_REGION, hiddenIds);
    }
    commitResetPrivateSavedPrompts();
  }, [commitResetPrivateSavedPrompts, feedFilter, isRetainingFilter, privateResolved.items, retainFeedRegion]);

  const feedDomains = useMemo(() => {
    if (!isRetainingFilter || activeRetainedRegions.size === 0) return baseFeedDomains;
    const allVisible = visibleWorkbenchRegions(resolvedRegions);
    return WORKBENCH_DOMAINS.map((domain) => ({
      domain,
      regions: allVisible.filter((resolved) => {
        if (resolved.region.domain !== domain.id) return false;
        if (activeRetainedRegions.has(resolved.region.id)) return true;
        if (feedFilter === "modified") return resolved.modified;
        return resolved.items.some((entry) => entry.visibility === "hidden");
      }),
    })).filter((group) => group.regions.length > 0);
  }, [activeRetainedRegions, baseFeedDomains, feedFilter, isRetainingFilter, resolvedRegions]);

  const showPrivateSavedPromptsInFeed =
    baseShowPrivateSavedPromptsInFeed ||
    (isRetainingFilter && activeRetainedRegions.has(COMPOSER_SAVED_PROMPTS_REGION));

  // Real-time search matching across all regions, controls, aliases, and sidebar pages
  const serverHostsByEntry = useMemo(() => collectServerHostsByEntry(snapshot), [snapshot]);
  const searchEntries = useMemo(
    () =>
      searchQuery.trim().length > 0
        ? buildWorkbenchSearchEntries({ layout, sidebar, previewHost, serverHostsByEntry })
        : [],
    [layout, previewHost, searchQuery, serverHostsByEntry, sidebar],
  );

  const matchedEntriesByRegion = useMemo(() => {
    const map = new Map<string, SearchEntry[]>();
    const trimmed = searchQuery.trim().toLowerCase();
    if (!trimmed) return map;
    const tokens = trimmed.split(/\s+/).filter(Boolean);
    const scored: { entry: SearchEntry; score: number }[] = [];
    for (const entry of searchEntries) {
      const score = scoreSearchEntry(entry, tokens);
      if (score >= 0) scored.push({ entry, score });
    }
    scored.sort((a, b) => b.score - a.score || a.entry.title.localeCompare(b.entry.title));
    for (const { entry } of scored) {
      const bucket = map.get(entry.regionId);
      if (bucket) bucket.push(entry);
      else map.set(entry.regionId, [entry]);
    }
    return map;
  }, [searchEntries, searchQuery]);

  const directoryGroups = useMemo<DirectoryDomainGroup[]>(() => {
    const hasSearch = searchQuery.trim().length > 0;
    const groups: DirectoryDomainGroup[] = [];

    for (const group of feedDomains) {
      const rows: DirectoryRegionRow[] = [];
      for (const resolved of group.regions) {
        if (hasSearch && !matchedEntriesByRegion.has(resolved.region.id)) continue;
        const hiddenCount = resolved.items.filter((e) => e.visibility === "hidden").length;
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
        groups.push({ id: group.domain.id, title: t(group.domain.titleKey), rows });
      }
    }

    if (
      showPrivateSavedPromptsInFeed &&
      (!hasSearch || matchedEntriesByRegion.has(COMPOSER_SAVED_PROMPTS_REGION))
    ) {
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
            modified: privateResolved.modified,
            hiddenCount: privateHiddenCount,
            isPrivate: true,
            matchedItems: privateMatches,
          },
        ],
      });
    }

    return groups;
  }, [
    assistantName,
    feedDomains,
    matchedEntriesByRegion,
    privateHiddenCount,
    privateResolved.modified,
    searchQuery,
    showPrivateSavedPromptsInFeed,
  ]);

  const flatDirectoryRows = useMemo(
    () => directoryGroups.flatMap((g) => g.rows),
    [directoryGroups],
  );

  // Keep right workspace populated whenever filters or search exclude the currently selected region.
  const firstAvailableRegionId = flatDirectoryRows[0]?.id ?? null;
  const activeRegionInDirectory = flatDirectoryRows.some((row) => row.id === activeRegionId);
  const displayedRegionId = activeRegionInDirectory
    ? activeRegionId
    : firstAvailableRegionId ?? activeRegionId;

  useEffect(() => {
    if (firstAvailableRegionId && !activeRegionInDirectory) {
      focusRegion(firstAvailableRegionId);
    }
  }, [activeRegionInDirectory, firstAvailableRegionId, focusRegion]);

  const displayedIsPrivate = displayedRegionId === COMPOSER_SAVED_PROMPTS_REGION;
  const displayedResolved = displayedIsPrivate
    ? activeResolved
    : regionsById.get(displayedRegionId) ?? activeResolved;

  const highlightedItemIds = useMemo(() => {
    const matches = matchedEntriesByRegion.get(displayedRegionId);
    if (!matches?.length) return undefined;
    const ids = new Set<string>();
    for (const m of matches) {
      if (m.itemId) ids.add(m.itemId);
    }
    return ids.size > 0 ? ids : undefined;
  }, [displayedRegionId, matchedEntriesByRegion]);

  const handleClearFilters = useCallback(() => {
    setSearchQuery("");
    setFeedFilter("all");
  }, [setFeedFilter, setSearchQuery]);

  const handleSearchEnter = useCallback(() => {
    const firstRow = flatDirectoryRows[0];
    if (!firstRow) return;
    const firstItem = firstRow.matchedItems.find((m) => m.itemId);
    if (firstItem?.itemId) {
      focusControlInWorkspace(firstRow.id, firstItem.itemId);
    } else {
      focusRegion(firstRow.id);
    }
  }, [flatDirectoryRows, focusControlInWorkspace, focusRegion]);

  return (
    <>
      <TwoPaneToolbar
        controller={controller}
        totalRegionCount={visibleRegions.length + 1}
        onSearchEnter={handleSearchEnter}
      />
      <div className="uil-two-pane" data-testid="uil-two-pane">
        <RegionDirectory
          controller={controller}
          groups={directoryGroups}
          activeRegionId={displayedRegionId}
          searchQuery={searchQuery}
          onSelectRegion={(regionId) => focusRegion(regionId)}
          onSelectMatchedItem={(regionId, itemId) => focusControlInWorkspace(regionId, itemId)}
          onClearFilters={handleClearFilters}
        />
        {flatDirectoryRows.length === 0 ? (
          <div className="uil-tp-empty" data-testid="uil-two-pane-empty">
            <Icon name="search" size={18} className="text-ink-3" />
            <p className="uil-tp-empty-text">
              {searchQuery.trim()
                ? t("settings-ui-layout.search_no_results", { query: searchQuery.trim() })
                : feedFilter === "modified"
                  ? t("settings-ui-layout.feed_empty_modified")
                  : t("settings-ui-layout.filter_empty")}
            </p>
            <button
              type="button"
              className="uil-subtle-btn uil-tp-empty-reset"
              onClick={handleClearFilters}
            >
              {t("settings-ui-layout.dir_clear_filters")}
            </button>
          </div>
        ) : (
          <RegionWorkspace
            controller={controller}
            isPrivate={displayedIsPrivate}
            resolved={displayedResolved}
            onlyHidden={feedFilter === "hidden"}
            externalRetainedItemIds={activeRetainedItemsByRegion.get(displayedRegionId)}
            highlightedItemIds={highlightedItemIds}
            onFilterInteraction={retainFeedRegion}
            onResetRegion={handleResetRegion}
            onResetPrivate={handleResetPrivateSavedPrompts}
          />
        )}
      </div>
    </>
  );
}
