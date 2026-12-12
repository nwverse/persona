import { useMemo, useSyncExternalStore } from "react";
import { useShownManager } from "../../../lib/manager-choice";
import { currentRoster, managerOf, onRoster } from "../../../lib/managers";
import { useOverviewPrefs } from "../../../lib/overview-cards";
import { useSavedPromptRowSnapshot } from "../../../lib/saved-prompt-rows";
import { chosen, useSidebarPrefs } from "../../../lib/sidebar-pages";
import {
  usePrivateUIPlacements,
  usePrivateUIPlacementsReadOnly,
  usePublicUIPlacements,
  usePublicUIPlacementsReadOnly,
} from "../../../lib/ui-placements-client";
import { hasRecommendedPrivateSavedPrompts, resolvePrivateSavedPromptsRegion } from "../interface-layout-model";
import { createWorkbenchProjection, selectFeedDomains, withNavigationPreferences } from "./projection";
import type { WorkbenchNavigation } from "./useWorkbenchNavigation";

export function useWorkbenchLayout({
  formFactor, scopeMode, effectiveScope, activeRegionId, feedFilter,
}: WorkbenchNavigation) {
  const snapshot = usePublicUIPlacements();
  const readOnlyReason = usePublicUIPlacementsReadOnly();
  const privateSnapshot = usePrivateUIPlacements();
  const privateReadOnlyReason = usePrivateUIPlacementsReadOnly();
  const sidebarPrefs = useSidebarPrefs();
  const overviewPrefs = useOverviewPrefs();
  const roster = useSyncExternalStore(onRoster, currentRoster);
  const shownManagerId = useShownManager();
  const assistantName = managerOf(roster, shownManagerId)?.name || "Persona";
  const explicitPatchScope = scopeMode === "client" ? undefined : scopeMode;

  const publicWritable = !readOnlyReason && Boolean(snapshot);
  const privateWritable =
    !privateReadOnlyReason &&
    Boolean(privateSnapshot) &&
    privateSnapshot?.layout.owner.manager_id === shownManagerId;

  const hasPrivateRecommendations = useMemo(
    () => hasRecommendedPrivateSavedPrompts(privateSnapshot, effectiveScope, shownManagerId),
    [privateSnapshot, effectiveScope, shownManagerId],
  );
  const savedPromptCatalog = useSavedPromptRowSnapshot(hasPrivateRecommendations);
  const privateResolved = useMemo(
    () => resolvePrivateSavedPromptsRegion(privateSnapshot, effectiveScope, savedPromptCatalog, shownManagerId),
    [privateSnapshot, effectiveScope, savedPromptCatalog, shownManagerId],
  );
  const previewPinnedSavedPrompts = useMemo(
    () =>
      privateResolved.items
        .filter((entry) => entry.visibility === "pinned")
        .map((entry) => ({ id: entry.id, name: entry.name || entry.promptId })),
    [privateResolved.items],
  );

  const sidebarNavModified = useMemo(() => chosen(sidebarPrefs), [sidebarPrefs]);

  const projectScope = useMemo(() => createWorkbenchProjection(snapshot), [snapshot]);
  const projected = projectScope(effectiveScope, formFactor);
  const projection = useMemo(
    () => withNavigationPreferences(projected, overviewPrefs, sidebarNavModified),
    [projected, overviewPrefs, sidebarNavModified],
  );
  const { resolvedRegions, regionsById, overviewModified } = projection;
  const activeResolved = projection.activeRegion(activeRegionId);
  const activeRegion = activeResolved.region;

  // Aggregate counts for topbar & feed filters.
  const privateHiddenCount = useMemo(
    () => privateResolved.items.filter((entry) => entry.visibility === "hidden").length,
    [privateResolved.items],
  );

  const totalHiddenCount = useMemo(
    () =>
      resolvedRegions.reduce(
        (sum, res) => sum + res.items.filter((entry) => entry.visibility === "hidden").length,
        0,
      ) + privateHiddenCount,
    [privateHiddenCount, resolvedRegions],
  );

  const modifiedRegionCount = useMemo(
    () => resolvedRegions.filter((res) => res.modified).length + (privateResolved.modified ? 1 : 0),
    [privateResolved.modified, resolvedRegions],
  );

  const feedDomains = useMemo(() => selectFeedDomains(resolvedRegions, feedFilter), [feedFilter, resolvedRegions]);

  const showPrivateSavedPromptsInFeed =
    feedFilter === "all" ||
    feedFilter === "chat" ||
    (feedFilter === "modified" && privateResolved.modified) ||
    (feedFilter === "hidden" && privateHiddenCount > 0);

  return {
    snapshot, privateSnapshot, sidebarPrefs, overviewPrefs, shownManagerId, assistantName,
    formFactor, effectiveScope, explicitPatchScope, readOnlyReason, privateReadOnlyReason,
    publicWritable, privateWritable, sidebarNavModified, overviewModified,
    resolvedRegions, regionsById, activeResolved, activeRegion, privateResolved, previewPinnedSavedPrompts,
    totalHiddenCount, modifiedRegionCount, feedDomains, showPrivateSavedPromptsInFeed,
  };
}

export type WorkbenchLayout = ReturnType<typeof useWorkbenchLayout>;
