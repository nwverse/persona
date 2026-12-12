import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../../i18n";
import { getOverviewPrefs } from "../../../lib/overview-cards";
import { getSidebarPrefs } from "../../../lib/sidebar-pages";
import {
  patchPrivateUIPlacements,
  patchPublicUIPlacements,
  type PrivatePlacementPatchResult,
  type PublicPlacementPatchResult,
} from "../../../lib/ui-placements-client";
import type { UIPlacementEdit } from "../../../lib/ui-placements-edits";
import type { UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import { uIPlacementScope, type UIPlacementScope } from "../../../lib/ui-placements-wire";
import { toast } from "../../../ui/atoms";
import {
  captureLayoutHistoryPayload,
  fingerprintLayoutPayload,
  layoutHistoryStore,
  type LayoutHistoryPayload,
} from "../interface-layout-history";
import { applyOptimisticPlacementEdits } from "../interface-layout-model";
import type { PendingPublicPreview, WorkbenchLayout } from "./useWorkbenchLayout";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export function useWorkbenchPersistence(
  {
    snapshot, privateSnapshot, sidebarPrefs, overviewPrefs, shownManagerId, assistantName,
    effectiveScope, formFactor, explicitPatchScope, readOnlyReason, privateReadOnlyReason,
  }: WorkbenchLayout,
  onPendingPreview?: (preview: PendingPublicPreview | null) => void,
) {
  const [saving, setSaving] = useState(false);
  const [conflictNotice, setConflictNotice] = useState<string | null>(null);
  const [privateSaving, setPrivateSaving] = useState(false);
  const [privateConflictNotice, setPrivateConflictNotice] = useState<string | null>(null);

  useEffect(() => {
    setPrivateConflictNotice(null);
  }, [shownManagerId]);

  // Local Layout History snapshot, fingerprint, and anti-churn session lifecycle (per scope).
  const currentPayload = useMemo(
    () =>
      captureLayoutHistoryPayload({
        publicSnapshot: snapshot,
        privateSnapshot,
        scope: effectiveScope,
        managerId: shownManagerId,
        sidebarPrefs,
        overviewPrefs,
      }),
    [effectiveScope, overviewPrefs, privateSnapshot, shownManagerId, sidebarPrefs, snapshot],
  );
  const currentPayloadFingerprint = useMemo(
    () => fingerprintLayoutPayload(currentPayload),
    [currentPayload],
  );
  const historyEntries = useSyncExternalStore(
    layoutHistoryStore.subscribe,
    () => layoutHistoryStore.getEntries(effectiveScope),
    () => layoutHistoryStore.getEntries(effectiveScope),
  );
  const latestSessionRef = useRef<{ scope: string; payload: LayoutHistoryPayload }>({
    scope: effectiveScope,
    payload: currentPayload,
  });

  useEffect(() => {
    const prev = latestSessionRef.current;
    if (prev.scope !== effectiveScope) {
      layoutHistoryStore.sealSession(prev.scope, prev.payload, "settled");
    }
    latestSessionRef.current = { scope: effectiveScope, payload: currentPayload };
    if (layoutHistoryStore.hasActiveSession(effectiveScope)) {
      layoutHistoryStore.updatePending(effectiveScope, currentPayload);
    }
  }, [currentPayload, currentPayloadFingerprint, effectiveScope]);

  useEffect(() => {
    const sealCurrent = () => {
      const cur = latestSessionRef.current;
      layoutHistoryStore.sealSession(cur.scope, cur.payload, "settled");
    };
    window.addEventListener("pagehide", sealCurrent);
    return () => {
      window.removeEventListener("pagehide", sealCurrent);
      sealCurrent();
    };
  }, []);

  const applyLocalEdit = useCallback(
    (edit: () => void) => {
      const preEditPayload = latestSessionRef.current.payload;
      edit();
      const postPayload = captureLayoutHistoryPayload({
        publicSnapshot: snapshot,
        privateSnapshot,
        scope: effectiveScope,
        managerId: shownManagerId,
        sidebarPrefs: getSidebarPrefs(),
        overviewPrefs: getOverviewPrefs(),
      });
      layoutHistoryStore.recordEdit(effectiveScope, preEditPayload, postPayload);
    },
    [effectiveScope, privateSnapshot, shownManagerId, snapshot],
  );

  // Submit real atomic PATCH operations via ui-placements-client.ts (never fakes a write).
  const runPlacementPatch = useCallback(
    async (
      operations: readonly UIPlacementEdit[],
      opts?: {
        scope?: "global" | UIPlacementFormFactor | UIPlacementScope;
        successToast?: string;
        skipHistory?: boolean;
      },
    ): Promise<PublicPlacementPatchResult | null> => {
      if (!operations.length) return null;
      if (!snapshot || readOnlyReason) {
        toast(
          t(
            readOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
          ),
          "info",
        );
        return null;
      }
      const preEditPayload = latestSessionRef.current.payload;
      const targetScope = opts?.scope !== undefined ? opts.scope : effectiveScope;
      const preTargetPayload =
        targetScope === effectiveScope
          ? preEditPayload
          : captureLayoutHistoryPayload({
              publicSnapshot: snapshot,
              privateSnapshot,
              scope: uIPlacementScope(targetScope),
              managerId: shownManagerId,
              sidebarPrefs,
              overviewPrefs,
            });
      if (onPendingPreview && targetScope === effectiveScope) {
        onPendingPreview({
          baseSnapshot: snapshot,
          scope: effectiveScope,
          snapshot: applyOptimisticPlacementEdits(snapshot, effectiveScope, operations),
        });
      }
      setSaving(true);
      setConflictNotice(null);
      try {
        const result = await patchPublicUIPlacements({
          base: snapshot,
          formFactor,
          scope: opts?.scope !== undefined ? opts.scope : explicitPatchScope,
          operations,
        });
        if (result.status === "saved") {
          if (!opts?.skipHistory) {
            layoutHistoryStore.recordEdit(targetScope, preTargetPayload);
          }
          if (opts?.successToast) toast(opts.successToast, "ok");
        } else if (result.status === "conflict") {
          onPendingPreview?.(null);
          const msg = t(
            result.reason === "outcome_unknown"
              ? "settings-ui-layout.save_failed_reverted"
              : "settings-ui-layout.conflict_refreshed",
          );
          setConflictNotice(msg);
          toast(msg, result.reason === "outcome_unknown" ? "error" : "info");
        } else if (result.status === "read_only") {
          onPendingPreview?.(null);
          toast(
            t(
              result.reason === "owner_unavailable"
                ? "settings-ui-layout.readonly_offline_short"
                : "settings-ui-layout.readonly_unsupported_short",
            ),
            "info",
          );
        }
        return result;
      } catch {
        onPendingPreview?.(null);
        const msg = t("settings-ui-layout.save_failed_reverted");
        setConflictNotice(msg);
        toast(msg, "error");
        return null;
      } finally {
        setSaving(false);
      }
    },
    [
      effectiveScope,
      explicitPatchScope,
      formFactor,
      onPendingPreview,
      overviewPrefs,
      privateSnapshot,
      readOnlyReason,
      shownManagerId,
      sidebarPrefs,
      snapshot,
    ],
  );

  // Submit real atomic PATCH operations for the active assistant's private placements (isolated from public layout).
  const runPrivatePlacementPatch = useCallback(
    async (
      operations: readonly UIPlacementEdit[],
      opts?: { successToast?: string; skipHistory?: boolean },
    ): Promise<PrivatePlacementPatchResult | null> => {
      if (!operations.length) return null;
      if (!privateSnapshot || privateReadOnlyReason || privateSnapshot.layout.owner.manager_id !== shownManagerId) {
        toast(
          t(
            privateReadOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.private_readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
            { assistant: assistantName },
          ),
          "info",
        );
        return null;
      }
      const preEditPayload = latestSessionRef.current.payload;
      setPrivateSaving(true);
      setPrivateConflictNotice(null);
      try {
        const result = await patchPrivateUIPlacements({
          base: privateSnapshot,
          formFactor,
          scope: explicitPatchScope,
          operations,
        });
        if (result.status === "saved") {
          if (!opts?.skipHistory) {
            layoutHistoryStore.recordEdit(effectiveScope, preEditPayload);
          }
          if (opts?.successToast) toast(opts.successToast, "ok");
        } else if (result.status === "conflict") {
          const msg = t("settings-ui-layout.private_conflict_refreshed", { assistant: assistantName });
          setPrivateConflictNotice(msg);
          toast(msg, "info");
        } else if (result.status === "read_only") {
          toast(
            t(
              result.reason === "owner_unavailable"
                ? "settings-ui-layout.private_readonly_offline_short"
                : "settings-ui-layout.readonly_unsupported_short",
              { assistant: assistantName },
            ),
            "info",
          );
        }
        return result;
      } finally {
        setPrivateSaving(false);
      }
    },
    [assistantName, effectiveScope, explicitPatchScope, formFactor, privateReadOnlyReason, privateSnapshot, shownManagerId],
  );

  const clearHistory = () => {
    layoutHistoryStore.clearScope(effectiveScope);
    toast(t("settings-ui-layout.history_cleared", { scope: scopeLabelFor(effectiveScope) }), "info");
  };

  return {
    saving, privateSaving, conflictNotice, setConflictNotice, privateConflictNotice, setPrivateConflictNotice,
    runPlacementPatch, runPrivatePlacementPatch, applyLocalEdit,
    currentPayload, currentPayloadFingerprint, historyEntries, clearHistory,
    removeHistoryEntry: (entryId: string) => layoutHistoryStore.removeEntry(effectiveScope, entryId),
  };
}

export type WorkbenchPersistence = ReturnType<typeof useWorkbenchPersistence>;
