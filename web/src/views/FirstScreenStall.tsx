import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { t } from "../i18n";
import { appSocketReady, getState, isOpen } from "../lib/store";
import {
  FirstScreenWatchdog,
  firstScreenPhase,
  newAnonymousNavigationID,
  type FirstScreenPhase,
} from "../lib/first-screen-watchdog-engine";

const POLL_MS = 250;
let timer: ReturnType<typeof setInterval> | null = null;
let watchdog: FirstScreenWatchdog | null = null;
let navigationKey = "";
let removeBanner: (() => void) | null = null;

function StallBanner({ phase, onRetry }: { phase: FirstScreenPhase; onRetry: () => void }) {
  return (
    <div
      role="status"
      data-first-screen-stall=""
      data-phase={phase}
      className="flex shrink-0 items-center justify-between gap-3 border-b border-line bg-inset px-3 py-2 text-xs text-ink-2"
    >
      <span className="min-w-0">{t("pageboundary.error_title")}</span>
      <button
        type="button"
        data-ui-placement="core/devices.connection-details"
        onClick={onRetry}
        className="shrink-0 rounded-control border border-line bg-surface px-3 py-1 text-xs font-medium text-ink"
      >
        {t("pageboundary.reload")}
      </button>
    </div>
  );
}

/** Adds a non-destructive status row above the page; only its button reloads. Returns a remover for tests. */
export function mountFirstScreenStallBanner(
  phase: FirstScreenPhase,
  onRetry: () => void = () => location.reload(),
): () => void {
  const host = document.createElement("div");
  document.querySelector("main")?.prepend(host);
  const root: Root = createRoot(host);
  flushSync(() => root.render(<StallBanner phase={phase} onRetry={onRetry} />));
  return () => {
    root.unmount();
    host.remove();
  };
}

function setStall(phase: FirstScreenPhase | null): void {
  if (phase && !removeBanner) removeBanner = mountFirstScreenStallBanner(phase);
  else if (!phase && removeBanner) {
    removeBanner();
    removeBanner = null;
  }
}

function sync(): void {
  const routeKey = `${location.pathname}${location.search}`;
  if (navigationKey !== routeKey) {
    watchdog?.dispose();
    setStall(null);
    navigationKey = routeKey;
    watchdog = new FirstScreenWatchdog({
      navigationId: newAnonymousNavigationID(),
      visible: document.visibilityState === "visible",
      onStall: (phase, id) => {
        setStall(phase);
        void import("../lib/diagnostic-report-queue").then((m) => {
          m.sharedDiagnosticReportQueue().enqueue(
            { reason: "first_screen_stall", phase, nav_id: id },
            `first_screen_stall:${id}`,
          );
        });
      },
    });
  }
  watchdog?.setVisible(document.visibilityState === "visible");
  const readiness = {
    routeReady: Boolean(document.querySelector("[data-fs-content]")),
    socketOpen: isOpen(),
    helloReceived: appSocketReady(),
    criticalDataReady: getState().loaded,
  };
  watchdog?.update(readiness);
  if (firstScreenPhase(readiness) === null) setStall(null);
}

/** Starts the post-mount controller once. Its code and UI stay out of the startup chunk. */
export function startFirstScreenController(): void {
  if (timer !== null) return;
  document.addEventListener("visibilitychange", () => watchdog?.setVisible(document.visibilityState === "visible"));
  timer = setInterval(sync, POLL_MS);
  sync();
}
