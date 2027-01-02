import { lazy, Suspense } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { activityOf } from "../../lib/format";
import { isPureBackgroundWait } from "../../lib/conversation-subtask-status";
import { hasBlockingBackgroundCommand } from "../../lib/workflow-reads";
import { stateName } from "../../lib/state-labels";
import type { Session } from "../../lib/types";
import { useStore } from "../../lib/store";
import { OverlayBoundary } from "../LazyOverlay";

// Keep the execution query and tooltip out of the shared startup bundle.
const Badge = lazy(() => import("./MainRuntimeBadge").then((m) => ({ default: m.MainRuntimeBadge })));
const StatusPill = lazy(() => import("./MainRuntimeBadge").then((m) => ({ default: m.RuntimeStatusPill })));
const RotationNotice = lazy(() => import("./MainRotationNotice").then((m) => ({ default: m.MainRotationNotice })));
const SectionNotice = lazy(() => import("./SectionNotice").then((m) => ({ default: m.SectionNotice })));

export function MainRuntimeSlot({ portal, ...props }: { sid?: string; starting?: boolean; inline?: boolean; portal?: Element | null }) {
  const content = <OverlayBoundary open onClose={() => {}} ownNotice><Suspense fallback={null}><Badge {...props} /></Suspense></OverlayBoundary>;
  if (portal !== undefined) return portal ? createPortal(content, portal) : null;
  return content;
}

/** Concise active status for non-main assistant conversations. Idle, offline, and unknown stay hidden. */
export function directionRuntimeSummary(session: Session, foregroundActive = false): string {
  if (session.starting) return t("main-runtime.active_starting");
  const state = activityOf(session);
  if (state === "idle" || state === "offline" || state === "unknown") return "";
  // A supervision-only wait is not foreground work once the turn is over; while a new turn is active, keep Working.
  if (!foregroundActive && state === "working" && isPureBackgroundWait(session) && !hasBlockingBackgroundCommand(session)) return "";
  return stateName(state);
}

/** Only the main chat can rotate into a separate archive. Other assistant chats keep their previous sections in place. */
export function MainRotationSlot({ sid, manager }: { sid?: string; manager?: string }) {
  const rotated = useStore((s) => Boolean(s.assistant?.main_rotated_from && (s.assistant.main || undefined) === sid));
  return rotated ? <Suspense fallback={null}><RotationNotice sid={sid} manager={manager} /></Suspense> : null;
}

/** Main execution has a dedicated report. Non-main assistant chats show their own live state while active. */
export function PersistentAssistantStatus({ sid, manager, direction, section, showRuntime, runtimePortal, foregroundActive = false }: {
  sid: string; manager?: string; direction?: Session; section?: number; showRuntime: boolean; runtimePortal?: Element | null; foregroundActive?: boolean;
}) {
  if (!direction) return <MainRotationSlot sid={sid} manager={manager} />;
  if (direction.session_id !== sid) return null;
  const runtime = showRuntime ? directionRuntimeSummary(direction, foregroundActive) : "";
  if (!runtime && !section) return null;
  const inlineMode = runtimePortal !== undefined;
  const inlineRuntime = inlineMode && runtimePortal && runtime
    ? createPortal(<Suspense fallback={null}><StatusPill summary={runtime} inline /></Suspense>, runtimePortal)
    : null;
  const notice = section ? <Suspense fallback={null}><SectionNotice number={section} /></Suspense> : null;
  if (inlineMode && !section) return inlineRuntime;
  return (
    <>
      {inlineRuntime}
      {notice}
      {!inlineMode && runtime && <span data-main-runtime className="text-label font-medium text-ink-2">{runtime}</span>}
    </>
  );
}
