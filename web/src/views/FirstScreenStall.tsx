import { appSocketReady, isOpen } from "../lib/store";
import { setFirstScreenStall } from "../lib/first-screen-watchdog";
import { FirstScreenWatchdog, firstScreenPhase, newAnonymousNavigationID } from "../lib/first-screen-watchdog-engine";

const POLL_MS = 250;
let timer: ReturnType<typeof setInterval> | null = null;
let watchdog: FirstScreenWatchdog | null = null;
let navigationKey = "";

function sync(): void {
  const host = document.querySelector<HTMLElement>("[data-first-screen-route]");
  const routeKey = host?.dataset.firstScreenRoute ?? "";
  if (navigationKey !== routeKey) {
    watchdog?.dispose();
    setFirstScreenStall(null);
    navigationKey = routeKey;
    watchdog = new FirstScreenWatchdog({
      navigationId: newAnonymousNavigationID(),
      visible: document.visibilityState === "visible",
      onStall: (phase, id) => {
        setFirstScreenStall({ navigationID: id, phase });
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
    routeReady: Boolean(host?.querySelector("[data-first-screen-content]")),
    socketOpen: isOpen(),
    helloReceived: appSocketReady(),
    criticalDataReady: host?.dataset.criticalReady === "true",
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
