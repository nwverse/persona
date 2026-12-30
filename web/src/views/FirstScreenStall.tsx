import { appSocketReady, getState, isOpen } from "../lib/store";
import { FIRST_SCREEN_STALL_EVENT, type FirstScreenPhase } from "../lib/first-screen-watchdog";
import { FirstScreenWatchdog, firstScreenPhase, newAnonymousNavigationID } from "../lib/first-screen-watchdog-engine";

const POLL_MS = 250;
let timer: ReturnType<typeof setInterval> | null = null;
let watchdog: FirstScreenWatchdog | null = null;
let navigationKey = "";

function setStall(phase: FirstScreenPhase | null): void {
  if (phase) document.documentElement.dataset.fsStall = phase;
  else delete document.documentElement.dataset.fsStall;
  window.dispatchEvent(new Event(FIRST_SCREEN_STALL_EVENT));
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
  if (firstScreenPhase(readiness) === null) setFirstScreenStall(null);
}

/** Starts the post-mount controller once. Its bundle stays out of the startup chunk. */
export function startFirstScreenController(): void {
  if (timer !== null) return;
  const onVisibility = () => watchdog?.setVisible(document.visibilityState === "visible");
  document.addEventListener("visibilitychange", onVisibility);
  timer = setInterval(sync, POLL_MS);
  sync();
}
