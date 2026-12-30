import {
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { appSocketReady, isOpen, onAppSocket, onAppSocketOpen } from "../lib/store";
import {
  clearFirstScreenStall,
  firstScreenPhase,
  firstScreenStallSnapshot,
  newAnonymousNavigationID,
  publishFirstScreenStall,
  subscribeFirstScreenStall,
  type FirstScreenPhase,
} from "../lib/first-screen-watchdog";
import type { FirstScreenWatchdog } from "../lib/first-screen-watchdog-engine";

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

  const watchdogRef = useRef<FirstScreenWatchdog | null>(null);
  const latestReadiness = useRef({ navigationID, routeReady: false, socketOpen: false, helloReceived: false, criticalDataReady });
  const previousNavigation = useRef(navigationID);

  const socket = useSyncExternalStore(subscribeSocket, socketSnapshot, socketSnapshot);
  const stall = useSyncExternalStore(subscribeFirstScreenStall, firstScreenStallSnapshot, firstScreenStallSnapshot);
  const socketOpen = socket.startsWith("open:");
  const helloReceived = socket.endsWith(":hello");
  const routeReady = committedNavigation === navigationID;
  const readiness = { navigationID, routeReady, socketOpen, helloReceived, criticalDataReady };
  latestReadiness.current = readiness;

  useLayoutEffect(() => {
    let live = true;
    void import("../lib/first-screen-watchdog-engine").then(({ FirstScreenWatchdog: Engine }) => {
      if (!live) return;
      const watchdog = new Engine({
        navigationId: latestReadiness.current.navigationID,
        visible: document.visibilityState === "visible",
        onStall: (phase, id) => {
          publishFirstScreenStall({ navigationID: id, phase });
          void import("../lib/diagnostic-report-queue").then((m) => {
            m.sharedDiagnosticReportQueue().enqueue(
              { reason: "first_screen_stall", phase, nav_id: id },
              `first_screen_stall:${id}`,
            );
          });
        },
      });
      watchdogRef.current = watchdog;
      watchdog.update(latestReadiness.current);
    });
    return () => {
      live = false;
      watchdogRef.current?.setVisible(false);
      watchdogRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    const onVisibility = () => watchdogRef.current?.setVisible(document.visibilityState === "visible");
    document.addEventListener("visibilitychange", onVisibility);
    return () => document.removeEventListener("visibilitychange", onVisibility);
  }, []);

  useLayoutEffect(() => {
    if (previousNavigation.current !== navigationID) {
      previousNavigation.current = navigationID;
      clearFirstScreenStall();
    }
    watchdogRef.current?.setNavigation(navigationID);
    watchdogRef.current?.update({ routeReady, socketOpen, helloReceived, criticalDataReady });
    if (firstScreenPhase({ routeReady, socketOpen, helloReceived, criticalDataReady }) === null) clearFirstScreenStall(navigationID);
  }, [navigationID, routeReady, socketOpen, helloReceived, criticalDataReady]);

  return {
    navigationID,
    contentRef: onContent,
    stalledPhase: stall?.navigationID === navigationID ? stall.phase : null,
  };
}
