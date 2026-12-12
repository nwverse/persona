import { useCallback, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { getOverviewPrefs, saveOverview } from "../../../lib/overview-cards";
import { getSidebarPrefs, resetSidebarPrefs, restoreSidebarPrefs } from "../../../lib/sidebar-pages";
import { toast } from "../../../ui/atoms";
import { WORKBENCH_REGIONS } from "../interface-layout-catalog";
import { buildOverviewResetPrefs, buildScopeResetPlan } from "../interface-layout-model";
import {
  buildPrivateRollbackOps,
  buildRollbackOps,
  canonicalizeOverviewPrefs,
  canonicalizeSidebarPrefs,
  layoutHistoryStore,
  type LayoutHistoryEntry,
} from "../interface-layout-history";
import type { WorkbenchLayout } from "./useWorkbenchLayout";
import { scopeLabelFor, type WorkbenchNavigation } from "./useWorkbenchNavigation";
import type { WorkbenchPersistence } from "./useWorkbenchPersistence";

const PUBLIC_WORKBENCH_REGION_IDS = new Set<string>(
  WORKBENCH_REGIONS.filter((region) => region.owner === "ui_placements").map((region) => region.id),
);

export function useWorkbenchRestore(
  layout: WorkbenchLayout,
  persistence: WorkbenchPersistence,
  { toggleMenu, closeMenu }: WorkbenchNavigation["toolbar"],
) {
  const {
    snapshot, privateSnapshot, shownManagerId, assistantName, effectiveScope, privateResolved,
    publicWritable, privateWritable, readOnlyReason, privateReadOnlyReason, sidebarNavModified, overviewModified,
  } = layout;
  const {
    currentPayload, currentPayloadFingerprint, runPlacementPatch, runPrivatePlacementPatch, saving, privateSaving,
  } = persistence;
  const [restoringHistoryId, setRestoringHistoryId] = useState<string | null>(null);
  const [restoreIncludePrivate, setRestoreIncludePrivate] = useState(false);
  const [restoreIncludeSidebar, setRestoreIncludeSidebar] = useState(false);
  const [restoreIncludeOverview, setRestoreIncludeOverview] = useState(false);
  const [restoringAll, setRestoringAll] = useState(false);

  const resetPlan = useMemo(
    () =>
      buildScopeResetPlan({
        regions: WORKBENCH_REGIONS,
        publicSnapshot: snapshot,
        canWritePublic: publicWritable,
        privateSnapshot,
        canWritePrivate: privateWritable,
        privateItemIds: privateResolved.items.map((item) => item.id),
        scope: effectiveScope,
        sidebarCustomized: sidebarNavModified,
        overviewCustomized: overviewModified,
      }),
    [
      effectiveScope,
      overviewModified,
      privateResolved.items,
      privateSnapshot,
      privateWritable,
      publicWritable,
      sidebarNavModified,
      snapshot,
    ],
  );

  const openRestoreDialog = useCallback(() => {
    if (!resetPlan.hasAnyCustomized) return;
    const onlyExtrasCustomized = resetPlan.publicOps.length === 0;
    setRestoreIncludePrivate(onlyExtrasCustomized && resetPlan.privateOps.length > 0);
    setRestoreIncludeSidebar(onlyExtrasCustomized && resetPlan.sidebarCustomized);
    setRestoreIncludeOverview(onlyExtrasCustomized && resetPlan.overviewCustomized);
    toggleMenu("restore");
  }, [resetPlan, toggleMenu]);

  const canConfirmRestoreAll =
    !restoringAll &&
    !saving &&
    !privateSaving &&
    (resetPlan.publicOps.length > 0 ||
      (restoreIncludePrivate && resetPlan.privateOps.length > 0) ||
      (restoreIncludeSidebar && resetPlan.sidebarCustomized) ||
      (restoreIncludeOverview && resetPlan.overviewCustomized));

  const handleConfirmRestoreAll = useCallback(async () => {
    const doPublic = resetPlan.publicOps.length > 0;
    const doPrivate = restoreIncludePrivate && resetPlan.privateOps.length > 0 && privateWritable;
    const doSidebar = restoreIncludeSidebar && resetPlan.sidebarCustomized;
    const doOverview = restoreIncludeOverview && resetPlan.overviewCustomized;
    if (!doPublic && !doPrivate && !doSidebar && !doOverview) return;

    setRestoringAll(true);
    try {
      // Seal/capture current state first so the user can undo back with one click from Layout History.
      layoutHistoryStore.captureBeforeAction(effectiveScope, currentPayload, "before_restore");

      if (doPublic) {
        const pubResult = await runPlacementPatch(resetPlan.publicOps, { skipHistory: true });
        if (!pubResult || pubResult.status !== "saved") return;
      }

      if (doPrivate) {
        const privResult = await runPrivatePlacementPatch(resetPlan.privateOps, { skipHistory: true });
        if (!privResult || privResult.status !== "saved") return;
      }

      if (doSidebar) {
        resetSidebarPrefs();
      }
      if (doOverview) {
        saveOverview(buildOverviewResetPrefs(getOverviewPrefs()));
      }

      closeMenu("restore");
      toast(t("settings-ui-layout.restore_all_done", { scope: scopeLabelFor(effectiveScope) }), "ok");
    } finally {
      setRestoringAll(false);
    }
  }, [
    closeMenu,
    currentPayload,
    effectiveScope,
    privateWritable,
    resetPlan,
    restoreIncludeOverview,
    restoreIncludePrivate,
    restoreIncludeSidebar,
    runPlacementPatch,
    runPrivatePlacementPatch,
  ]);

  const handleRollbackSnapshot = useCallback(
    async (entry: LayoutHistoryEntry) => {
      if (entry.fingerprint === currentPayloadFingerprint) {
        toast(t("settings-ui-layout.history_rollback_noop"), "info");
        return;
      }

      const publicOps = snapshot
        ? buildRollbackOps(snapshot, effectiveScope, entry.payload.publicOverrides, PUBLIC_WORKBENCH_REGION_IDS)
        : [];
      const privateApplicable = Boolean(
        entry.payload.privateSavedPrompts &&
          entry.payload.privateSavedPrompts.managerId === shownManagerId &&
          privateSnapshot &&
          privateSnapshot.layout.owner.manager_id === shownManagerId,
      );
      const privateOps = privateApplicable
        ? buildPrivateRollbackOps(privateSnapshot!, effectiveScope, entry.payload.privateSavedPrompts!.override)
        : [];

      const targetSidebarCanon = canonicalizeSidebarPrefs(entry.payload.sidebarPrefs);
      const currentSidebarCanon = canonicalizeSidebarPrefs(getSidebarPrefs());
      const sidebarChanged = JSON.stringify(targetSidebarCanon ?? null) !== JSON.stringify(currentSidebarCanon ?? null);

      const targetOverviewCanon = canonicalizeOverviewPrefs(entry.payload.overviewPrefs);
      const currentOverviewCanon = canonicalizeOverviewPrefs(getOverviewPrefs());
      const overviewChanged = JSON.stringify(targetOverviewCanon ?? null) !== JSON.stringify(currentOverviewCanon ?? null);

      if (!publicOps.length && !privateOps.length && !sidebarChanged && !overviewChanged) {
        toast(t("settings-ui-layout.history_rollback_noop"), "info");
        return;
      }

      if (publicOps.length > 0 && !publicWritable) {
        toast(
          t(
            readOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
          ),
          "info",
        );
        return;
      }
      if (privateOps.length > 0 && !privateWritable) {
        toast(
          t(
            privateReadOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.private_readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
            { assistant: assistantName },
          ),
          "info",
        );
        return;
      }

      setRestoringHistoryId(entry.id);
      try {
        // Record current state first so rollback itself is reversible.
        layoutHistoryStore.captureBeforeAction(effectiveScope, currentPayload, "before_rollback");

        if (publicOps.length > 0) {
          let pubResult = await runPlacementPatch(publicOps, { skipHistory: true });
          if (pubResult?.status === "conflict" && pubResult.latest) {
            const retryOps = buildRollbackOps(
              pubResult.latest,
              effectiveScope,
              entry.payload.publicOverrides,
              PUBLIC_WORKBENCH_REGION_IDS,
            );
            if (retryOps.length > 0) {
              pubResult = await runPlacementPatch(retryOps, { skipHistory: true, baseOverride: pubResult.latest });
            } else {
              pubResult = { status: "saved", revision: pubResult.latest.layout.revision };
            }
          }
          if (!pubResult || pubResult.status !== "saved") return;
        }

        if (privateOps.length > 0) {
          let privResult = await runPrivatePlacementPatch(privateOps, { skipHistory: true });
          if (privResult?.status === "conflict" && privResult.latest) {
            const retryPrivateOps = buildPrivateRollbackOps(
              privResult.latest,
              effectiveScope,
              entry.payload.privateSavedPrompts!.override,
            );
            if (retryPrivateOps.length > 0) {
              privResult = await runPrivatePlacementPatch(retryPrivateOps, {
                skipHistory: true,
                baseOverride: privResult.latest,
              });
            } else {
              privResult = { status: "saved", revision: privResult.latest.layout.revision };
            }
          }
          if (!privResult || privResult.status !== "saved") return;
        }

        if (sidebarChanged) {
          if (targetSidebarCanon) restoreSidebarPrefs(targetSidebarCanon);
          else resetSidebarPrefs();
        }
        if (overviewChanged) {
          saveOverview(targetOverviewCanon ? [...targetOverviewCanon] : []);
        }

        closeMenu("history");
        toast(t("settings-ui-layout.history_rollback_done", { scope: scopeLabelFor(effectiveScope) }), "ok");
      } finally {
        setRestoringHistoryId(null);
      }
    },
    [
      assistantName,
      closeMenu,
      currentPayload,
      currentPayloadFingerprint,
      effectiveScope,
      privateReadOnlyReason,
      privateSnapshot,
      privateWritable,
      publicWritable,
      readOnlyReason,
      runPlacementPatch,
      runPrivatePlacementPatch,
      shownManagerId,
      snapshot,
    ],
  );

  return {
    resetPlan, restoringAll, restoringHistoryId, openRestoreDialog, canConfirmRestoreAll,
    restoreIncludePrivate, setRestoreIncludePrivate, restoreIncludeSidebar, setRestoreIncludeSidebar,
    restoreIncludeOverview, setRestoreIncludeOverview, handleConfirmRestoreAll, handleRollbackSnapshot,
  };
}
