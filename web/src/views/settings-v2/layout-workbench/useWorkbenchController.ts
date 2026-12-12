import { useCallback, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { getOverviewPrefs, saveOverview } from "../../../lib/overview-cards";
import { resetSidebarPrefs } from "../../../lib/sidebar-pages";
import {
  uIPlacementID,
  uIPlacementRegionID,
  type UIPlacementScope,
  type UIPlacementVisibility,
} from "../../../lib/ui-placements-wire";
import { toast } from "../../../ui/atoms";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import { OVERVIEW_SECTION_BY_PLACEMENT_ID, type WorkbenchRegionDef } from "../interface-layout-catalog";
import {
  buildAdoptAndReorderOps,
  buildAdoptEntryOps,
  buildEntryDestinationOps,
  buildEntryVariantOps,
  buildOverviewMovePrefs,
  buildOverviewResetPrefs,
  buildOverviewStepPrefs,
  buildOverviewVisibilityPrefs,
  buildReorderOps,
  buildResetEntryOps,
  buildResetRegionOps,
  buildSetVariantOp,
  type ComposerDestination,
  type ResolvedSavedPromptPlacement,
  type ResolvedWorkbenchItem,
  type ResolvedWorkbenchRegion,
} from "../interface-layout-model";
import { reorderableOrderOf } from "./projection";
import { planCopyScopeDiff, type CopyScopeDiffPlan } from "./scope-diff";
import { useWorkbenchLayout, type PendingPublicPreview } from "./useWorkbenchLayout";
import { scopeLabelFor, useWorkbenchNavigation, type InterfaceLayoutPageProps } from "./useWorkbenchNavigation";
import { useWorkbenchPersistence } from "./useWorkbenchPersistence";
import { useWorkbenchRestore } from "./useWorkbenchRestore";
import { useWorkbenchSidebar } from "./useWorkbenchSidebar";

export function useWorkbenchController(props: InterfaceLayoutPageProps = {}) {
  const [pendingPreview, setPendingPreview] = useState<PendingPublicPreview | null>(null);
  const navigation = useWorkbenchNavigation(props);
  const layout = useWorkbenchLayout(navigation, pendingPreview);
  const persistence = useWorkbenchPersistence(layout, setPendingPreview);
  const sidebar = useWorkbenchSidebar(layout.sidebarPrefs, persistence.applyLocalEdit);
  const restore = useWorkbenchRestore(layout, persistence, navigation.toolbar);
  const {
    snapshot, displaySnapshot, privateSnapshot, effectiveScope, resolvedRegions, privateResolved, publicWritable, privateWritable,
  } = layout;
  const { runPlacementPatch, runPrivatePlacementPatch, applyLocalEdit, saving, privateSaving } = persistence;
  const { restoringAll, restoringHistoryId } = restore;
  const { closeMenu, setConfirmClearHistory } = navigation.toolbar;
  const { pendingCopyTarget, setPendingCopyTarget } = navigation;
  const restoring = restoringAll || restoringHistoryId !== null;
  const canWritePlacements = publicWritable && !saving && !restoring;
  const canWritePrivate = privateWritable && !privateSaving && !restoring;
  const canResetRegion = ({ region, modified }: ResolvedWorkbenchRegion) =>
    modified && (region.owner === "navigation" || canWritePlacements);
  const canResetEntry = (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem) =>
    Boolean(
      canWritePlacements &&
      displaySnapshot &&
      entry.overridden &&
      buildResetEntryOps(uIPlacementRegionID(region.id), uIPlacementID(entry.item.id), displaySnapshot, effectiveScope).length > 0,
    );

  const handleVisibilityChange = useCallback(
    (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem, visibility: UIPlacementVisibility) => {
      if (entry.source === "protected" || entry.source === "bundled" || entry.item.visibilityLocked || !snapshot) return;
      const region_id = uIPlacementRegionID(region.id);
      const id = uIPlacementID(entry.item.id);
      if (entry.source === "adoptable") {
        void runPlacementPatch(buildAdoptEntryOps(snapshot, region_id, id, visibility));
        return;
      }
      void runPlacementPatch([{ op: "set_visibility", target: { region_id, id }, visibility }]);
    },
    [runPlacementPatch, snapshot],
  );

  const handleEntryDestinationChange = useCallback(
    (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem, destination: ComposerDestination) => {
      if (!snapshot) return;
      const ops = buildEntryDestinationOps(snapshot, uIPlacementRegionID(region.id), entry, destination, effectiveScope);
      if (!ops.length) return;
      void runPlacementPatch(ops);
    },
    [effectiveScope, runPlacementPatch, snapshot],
  );

  const handleEntryVariantChange = useCallback(
    (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem, variantId: string) => {
      if (!snapshot) return;
      const ops = buildEntryVariantOps(snapshot, uIPlacementRegionID(region.id), entry, variantId);
      if (!ops.length) return;
      void runPlacementPatch(ops);
    },
    [runPlacementPatch, snapshot],
  );

  const handleResetEntry = useCallback(
    (region: WorkbenchRegionDef, entry: ResolvedWorkbenchItem) => {
      if (!snapshot) return;
      const ops = buildResetEntryOps(uIPlacementRegionID(region.id), uIPlacementID(entry.item.id), snapshot, effectiveScope);
      if (!ops.length) return;
      void runPlacementPatch(ops, {
        successToast: t("settings-ui-layout.reset_entry_done", { item: t(entry.item.titleKey) }),
      });
    },
    [effectiveScope, runPlacementPatch, snapshot],
  );

  const handleReorder = useCallback(
    (resolved: ResolvedWorkbenchRegion, itemId: string, direction: -1 | 1) => {
      const regionId = uIPlacementRegionID(resolved.region.id);
      const targetId = uIPlacementID(itemId);
      const pos = direction > 0 ? "after" : "before";
      const liveIds = resolved.liveEntryIds;
      const liveIdx = liveIds.indexOf(targetId);
      const liveNextIdx = liveIdx + direction;
      // When moving a live entry within live entries, emit pure move_before without adopting unrelated entries.
      if (liveIdx >= 0 && liveNextIdx >= 0 && liveNextIdx < liveIds.length) {
        const ops = buildReorderOps(regionId, liveIds, liveIds[liveIdx]!, liveIds[liveNextIdx]!, pos);
        if (ops.length) void runPlacementPatch(ops);
        return;
      }
      const { order, adoptable } = reorderableOrderOf(resolved);
      const idx = order.indexOf(targetId);
      const nextIdx = idx + direction;
      if (idx < 0 || nextIdx < 0 || nextIdx >= order.length || !snapshot) return;
      const ops = buildAdoptAndReorderOps(snapshot, regionId, order, adoptable, order[idx]!, order[nextIdx]!, pos);
      if (ops.length) void runPlacementPatch(ops);
    },
    [runPlacementPatch, snapshot],
  );

  const handleMoveItem = useCallback(
    (resolved: ResolvedWorkbenchRegion, fromId: string, toId: string, pos: "before" | "after") => {
      const regionId = uIPlacementRegionID(resolved.region.id);
      const fromPid = uIPlacementID(fromId);
      const toPid = uIPlacementID(toId);
      if (resolved.liveEntryIds.includes(fromPid) && resolved.liveEntryIds.includes(toPid)) {
        const ops = buildReorderOps(regionId, resolved.liveEntryIds, fromPid, toPid, pos);
        if (ops.length) void runPlacementPatch(ops);
        return;
      }
      const { order, adoptable } = reorderableOrderOf(resolved);
      if (!snapshot) return;
      const ops = buildAdoptAndReorderOps(snapshot, regionId, order, adoptable, fromPid, toPid, pos);
      if (ops.length) void runPlacementPatch(ops);
    },
    [runPlacementPatch, snapshot],
  );

  const handleLimitChange = useCallback(
    (region: WorkbenchRegionDef, limit: number) => {
      void runPlacementPatch([{ op: "set_limit", target: { region_id: uIPlacementRegionID(region.id) }, limit }]);
    },
    [runPlacementPatch],
  );

  const handleVariantChange = useCallback(
    (region: WorkbenchRegionDef, variantId: string) => {
      void runPlacementPatch([buildSetVariantOp(uIPlacementRegionID(region.id), variantId)]);
    },
    [runPlacementPatch],
  );

  // Overview cards single-writer handlers (exclusively delegates to overview-cards.ts / `/navigation.overview`, zero ui_placements writes).
  const handleOverviewVisibilityChange = useCallback(
    (itemId: string, visibility: UIPlacementVisibility) => {
      const section = OVERVIEW_SECTION_BY_PLACEMENT_ID[itemId];
      if (!section) return;
      applyLocalEdit(() => saveOverview(buildOverviewVisibilityPrefs(getOverviewPrefs(), section, visibility === "hidden")));
    },
    [applyLocalEdit],
  );

  const handleOverviewReorder = useCallback(
    (itemId: string, direction: -1 | 1) => {
      const section = OVERVIEW_SECTION_BY_PLACEMENT_ID[itemId];
      if (!section) return;
      applyLocalEdit(() => saveOverview(buildOverviewStepPrefs(getOverviewPrefs(), section, direction)));
    },
    [applyLocalEdit],
  );

  const handleOverviewMoveItem = useCallback(
    (fromId: string, toId: string, pos: "before" | "after") => {
      const fromSection = OVERVIEW_SECTION_BY_PLACEMENT_ID[fromId];
      const toSection = OVERVIEW_SECTION_BY_PLACEMENT_ID[toId];
      if (!fromSection || !toSection || fromSection === toSection) return;
      applyLocalEdit(() => saveOverview(buildOverviewMovePrefs(getOverviewPrefs(), fromSection, toSection, pos)));
    },
    [applyLocalEdit],
  );

  const handleResetRegion = useCallback(
    (resolved: ResolvedWorkbenchRegion) => {
      const { region } = resolved;
      if (region.id === "core/navigation.sidebar-pages") {
        applyLocalEdit(() => resetSidebarPrefs());
        toast(t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }), "ok");
        return;
      }
      if (region.id === "core/overview.cards-and-sections") {
        applyLocalEdit(() => saveOverview(buildOverviewResetPrefs(getOverviewPrefs())));
        toast(t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }), "ok");
        return;
      }
      if (!snapshot) return;
      const recognized = new Set(region.items.filter((i) => !i.hostProtected).map((i) => i.id as string));
      const ops = buildResetRegionOps(uIPlacementRegionID(region.id), snapshot, effectiveScope, recognized);
      if (!ops.length) return;
      void runPlacementPatch(ops, {
        successToast: t("settings-ui-layout.reset_slot_done", { area: t(region.titleKey) }),
      });
    },
    [effectiveScope, applyLocalEdit, runPlacementPatch, snapshot],
  );

  const copyDiffPlan = useMemo<CopyScopeDiffPlan | null>(() => {
    if (!pendingCopyTarget || !snapshot) return null;
    return planCopyScopeDiff(snapshot, resolvedRegions, effectiveScope, pendingCopyTarget);
  }, [effectiveScope, pendingCopyTarget, resolvedRegions, snapshot]);

  const handleRequestCopyToScope = useCallback(
    (targetScope: UIPlacementScope) => {
      closeMenu("copy");
      if (!snapshot || targetScope === effectiveScope) return;
      setPendingCopyTarget(targetScope);
    },
    [closeMenu, effectiveScope, setPendingCopyTarget, snapshot],
  );

  const handleCancelCopyToScope = useCallback(() => {
    setPendingCopyTarget(null);
  }, [setPendingCopyTarget]);

  const handleConfirmCopyToScope = useCallback(async () => {
    if (!copyDiffPlan || !snapshot) return;
    const { targetScope, operations } = copyDiffPlan;
    if (!operations.length) {
      setPendingCopyTarget(null);
      toast(t("settings-ui-layout.copy_scope_noop", { target: scopeLabelFor(targetScope) }), "info");
      return;
    }
    const result = await runPlacementPatch(operations, {
      scope: targetScope,
      successToast: t("settings-ui-layout.copy_scope_done", { target: scopeLabelFor(targetScope) }),
    });
    if (result?.status === "saved") {
      setPendingCopyTarget(null);
    }
  }, [copyDiffPlan, runPlacementPatch, setPendingCopyTarget, snapshot]);

  // Alias kept for direct controller callers; opens confirmation diff dialog first (#28869 Phase 12-5).
  const handleCopyToScope = handleRequestCopyToScope;

  const handlePrivateVisibilityChange = useCallback(
    (entry: ResolvedSavedPromptPlacement, visibility: UIPlacementVisibility) => {
      if (!privateSnapshot) return;
      if (entry.source === "adoptable") {
        void runPrivatePlacementPatch(
          buildAdoptEntryOps(privateSnapshot, COMPOSER_SAVED_PROMPTS_REGION, entry.id, visibility),
        );
        return;
      }
      void runPrivatePlacementPatch([
        { op: "set_visibility", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, id: entry.id }, visibility },
      ]);
    },
    [privateSnapshot, runPrivatePlacementPatch],
  );

  const handlePrivateReorder = useCallback(
    (itemId: string, direction: -1 | 1) => {
      const liveIds = privateResolved.liveEntryIds;
      const idx = liveIds.indexOf(uIPlacementID(itemId));
      const nextIdx = idx + direction;
      if (idx < 0 || nextIdx < 0 || nextIdx >= liveIds.length) return;
      const ops = buildReorderOps(
        COMPOSER_SAVED_PROMPTS_REGION,
        liveIds,
        liveIds[idx]!,
        liveIds[nextIdx]!,
        direction > 0 ? "after" : "before",
      );
      if (ops.length) void runPrivatePlacementPatch(ops);
    },
    [privateResolved.liveEntryIds, runPrivatePlacementPatch],
  );

  const handlePrivateMoveItem = useCallback(
    (fromId: string, toId: string, pos: "before" | "after") => {
      const ops = buildReorderOps(
        COMPOSER_SAVED_PROMPTS_REGION,
        privateResolved.liveEntryIds,
        uIPlacementID(fromId),
        uIPlacementID(toId),
        pos,
      );
      if (ops.length) void runPrivatePlacementPatch(ops);
    },
    [privateResolved.liveEntryIds, runPrivatePlacementPatch],
  );

  const handleResetPrivateSavedPrompts = useCallback(() => {
    if (!privateSnapshot) return;
    const recognized = new Set(privateResolved.items.map((item) => item.id as string));
    const ops = buildResetRegionOps(COMPOSER_SAVED_PROMPTS_REGION, privateSnapshot, effectiveScope, recognized);
    if (!ops.length) return;
    void runPrivatePlacementPatch(ops, {
      successToast: t("settings-ui-layout.reset_slot_done", {
        area: t("settings-ui-layout.slot_composer_saved_prompts"),
      }),
    });
  }, [effectiveScope, privateResolved.items, privateSnapshot, runPrivatePlacementPatch]);

  return {
    navigation, layout, sidebar, restore,
    status: {
      canWritePlacements, canWritePrivate, canResetRegion, canResetEntry,
      canResetPrivate: canWritePrivate && privateResolved.modified,
      busy: saving || privateSaving || restoring,
      conflictNotice: persistence.conflictNotice,
      dismissConflict: () => persistence.setConflictNotice(null),
      privateConflictNotice: persistence.privateConflictNotice,
      dismissPrivateConflict: () => persistence.setPrivateConflictNotice(null),
    },
    history: {
      historyEntries: persistence.historyEntries,
      currentPayloadFingerprint: persistence.currentPayloadFingerprint,
      removeHistoryEntry: persistence.removeHistoryEntry,
      clearHistory: () => {
        persistence.clearHistory();
        setConfirmClearHistory(false);
      },
    },
    copyDiff: {
      plan: copyDiffPlan,
      requestCopy: handleRequestCopyToScope,
      cancelCopy: handleCancelCopyToScope,
      confirmCopy: handleConfirmCopyToScope,
    },
    edits: {
      handleVisibilityChange, handleEntryDestinationChange, handleEntryVariantChange, handleResetEntry,
      handleReorder, handleMoveItem, handleLimitChange, handleVariantChange,
      handleOverviewVisibilityChange, handleOverviewReorder, handleOverviewMoveItem, handleResetRegion, handleCopyToScope,
      handlePrivateVisibilityChange, handlePrivateReorder, handlePrivateMoveItem, handleResetPrivateSavedPrompts,
    },
  };
}

export type WorkbenchController = ReturnType<typeof useWorkbenchController>;
