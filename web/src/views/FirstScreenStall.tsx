import {
  Suspense,
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react";
import { t } from "../i18n";
import { appSocketReady, isOpen, onAppSocket, onAppSocketOpen } from "../lib/store";
import { reloadPage } from "../lib/chunk-recovery";
import {
  FirstScreenWatchdog,
  newAnonymousNavigationID,
  type FirstScreenPhase,
} from "../lib/first-screen-watchdog";
import { sharedDiagnosticReportQueue } from "../lib/diagnostic-report-queue";
import { Button, PageLoading } from "../ui/atoms";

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

/** Marks the first committed content of a navigation; a suspended lazy chunk never reaches this effect. */
function RouteCommitProbe({
  navigationID,
  onCommitted,
  children,
}: {
  navigationID: string;
  onCommitted: (navigationID: string) => void;
  children: ReactNode;
}) {
  useLayoutEffect(() => {
    onCommitted(navigationID);
  }, [navigationID, onCommitted]);
  return children;
}

export function FirstScreenStallNotice({
  phase,
  onRetry = reloadPage,
}: {
  phase: FirstScreenPhase;
  onRetry?: () => void;
}) {
  return (
    <div
      role="status"
      data-first-screen-stall=""
      data-phase={phase}
      className="flex shrink-0 items-center justify-between gap-3 border-b border-line bg-inset px-3 py-2 text-xs text-ink-2"
    >
      <span className="min-w-0">{t("app.first_screen_stall")}</span>
      <Button tone="secondary" size="sm" icon="retry" onClick={onRetry} className="shrink-0">
        {t("app.retry")}
      </Button>
    </div>
  );
}

/**
 * Tracks the visible main-content wait at the route boundary. The notice takes a row above the page instead of
 * replacing it, so drafts, scroll position and partially rendered content stay untouched. Retry is always manual.
 */
export function FirstScreenMain({
  navigationKey,
  criticalDataReady,
  hideNotice = false,
  children,
}: {
  /** Opaque route address used only to detect a new navigation; it is never reported. */
  navigationKey: string;
  criticalDataReady: boolean;
  /** The full-page offline state already offers its own retry action. */
  hideNotice?: boolean;
  children: ReactNode;
}) {
  const navigation = useRef<{ key: string; id: string } | null>(null);
  if (!navigation.current || navigation.current.key !== navigationKey) {
    navigation.current = { key: navigationKey, id: newAnonymousNavigationID() };
  }
  const navigationID = navigation.current.id;
  const [committedNavigation, setCommittedNavigation] = useState<string | null>(null);
  const [stall, setStall] = useState<{ navigationID: string; phase: FirstScreenPhase } | null>(null);
  const onCommitted = useCallback((id: string) => setCommittedNavigation(id), []);

  const [watchdog] = useState(() => new FirstScreenWatchdog({
    navigationId: navigationID,
    visible: typeof document === "undefined" || document.visibilityState === "visible",
    onStall: (phase, id) => {
      setStall({ navigationID: id, phase });
      sharedDiagnosticReportQueue().enqueue(
        { reason: "first_screen_stall", phase, nav_id: id },
        `first_screen_stall:${id}`,
      );
    },
  }));

  const socket = useSyncExternalStore(subscribeSocket, socketSnapshot, socketSnapshot);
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
    watchdog.setNavigation(navigationID);
    watchdog.update({ routeReady, socketOpen, helloReceived, criticalDataReady });
  }, [watchdog, navigationID, routeReady, socketOpen, helloReceived, criticalDataReady]);

  const stalledPhase = stall?.navigationID === navigationID ? stall.phase : null;

  return (
    <div className="flex h-full min-h-0 flex-col">
      {stalledPhase && !hideNotice && <FirstScreenStallNotice phase={stalledPhase} />}
      <div className="relative min-h-0 flex-1">
        <Suspense fallback={<PageLoading />}>
          <RouteCommitProbe navigationID={navigationID} onCommitted={onCommitted}>
            {children}
          </RouteCommitProbe>
        </Suspense>
      </div>
    </div>
  );
}
