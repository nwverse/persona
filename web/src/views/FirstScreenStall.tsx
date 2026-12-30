import {
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { appSocketReady, isOpen, onAppSocket, onAppSocketOpen } from "../lib/store";
import {
  FirstScreenWatchdog,
  clearFirstScreenStall,
  firstScreenPhase,
  firstScreenStallSnapshot,
  newAnonymousNavigationID,
  publishFirstScreenStall,
  subscribeFirstScreenStall,
  type FirstScreenPhase,
} from "../lib/first-screen-watchdog";

function subscribeSocket(listener: () => void): () => void {
  const offHello = onAppSocket(() => listener());
  const offOpen = onAppSocketOpen(listener);
  return () => {
    offHello();
    offOpen();
  };
}

function socketSnapshot(): string {
  return `${isOpen() ? "open" : "closed"}:${appSocketReady() ? "hello" : "waiting"}`;
}

/**
 * Drives the main-route watchdog. `contentRef` goes on the keyed content wrapper inside the existing Suspense
 * boundary: it commits only when the lazy route content commits, so a suspended chunk keeps routeReady false.
 * The visible retry action lives in the already-registered connection pill.
 */
export function useFirstScreenWatchdog({
  navigationKey,
  criticalDataReady,
}: {
  /** Opaque route address used only to detect a new navigation; it is never reported. */
  navigationKey: string;
  criticalDataReady: boolean;
}): {
  navigationID: string;
  contentRef: (node: HTMLDivElement | null) => void;
  stalledPhase: FirstScreenPhase | null;
} {
  const navigation = useRef<{ key: string; id: string } | null>(null);
  if (!navigation.current || navigation.current.key !== navigationKey) {
    navigation.current = { key: navigationKey, id: newAnonymousNavigationID() };
  }
  const navigationID = navigation.current.id;
  const [committedNavigation, setCommittedNavigation] = useState<string | null>(null);
  const onContent = useCallback((node: HTMLDivElement | null) => {
    if (node) setCommittedNavigation(navigationID);
  }, [navigationID]);

  const [watchdog] = useState(() => new FirstScreenWatchdog({
    navigationId: navigationID,
    visible: typeof document === "undefined" || document.visibilityState === "visible",
    onStall: (phase, id) => {
      publishFirstScreenStall({ navigationID: id, phase });
      void import("../lib/diagnostic-report-queue").then((m) => {
        m.sharedDiagnosticReportQueue().enqueue(
          { reason: "first_screen_stall", phase, nav_id: id },
          `first_screen_stall:${id}`,
        );
      });
    },
  }));

  const socket = useSyncExternalStore(subscribeSocket, socketSnapshot, socketSnapshot);
  const stall = useSyncExternalStore(subscribeFirstScreenStall, firstScreenStallSnapshot, firstScreenStallSnapshot);
  const socketOpen = socket.startsWith("open:");
  const helloReceived = socket.endsWith(":hello");
  const routeReady = committedNavigation === navigationID;

  useLayoutEffect(() => {
    const onVisibility = () => watchdog.setVisible(document.visibilityState === "visible");
    watchdog.setVisible(document.visibilityState === "visible");
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      document.removeEventListener("visibilitychange", onVisibility);
      watchdog.setVisible(false);
    };
  }, [watchdog]);

  useLayoutEffect(() => {
    clearFirstScreenStall();
    watchdog.setNavigation(navigationID);
    const readiness = { routeReady, socketOpen, helloReceived, criticalDataReady };
    watchdog.update(readiness);
    if (firstScreenPhase(readiness) === null) clearFirstScreenStall(navigationID);
  }, [watchdog, navigationID, routeReady, socketOpen, helloReceived, criticalDataReady]);

  return {
    navigationID,
    contentRef: onContent,
    stalledPhase: stall?.navigationID === navigationID ? stall.phase : null,
  };
}
