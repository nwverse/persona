import { appSocketReady, isOpen } from "../lib/store";
import {
  clearFirstScreenStall,
  firstScreenInput,
  newAnonymousNavigationID,
  publishFirstScreenStall,
} from "../lib/first-screen-watchdog";
import { FirstScreenWatchdog } from "../lib/first-screen-watchdog-engine";

const POLL_MS = 250;
let timer: ReturnType<typeof setInterval> | null = null;
let watchdog: FirstScreenWatchdog | null = null;
let navigationKey = "";

function sync(): void {
  const input = firstScreenInput;
  if (navigationKey !== input.navigationKey) {
    watchdog?.dispose();
    clearFirstScreenStall();
    navigationKey = input.navigationKey;
    watchdog = new FirstScreenWatchdog({
      navigationId: newAnonymousNavigationID(),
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
  }
  watchdog?.setVisible(document.visibilityState === "visible");
  watchdog?.update({
    routeReady: input.committedKey === input.navigationKey && input.navigationKey !== "",
    socketOpen: isOpen(),
    helloReceived: appSocketReady(),
    criticalDataReady: input.criticalDataReady,
  });
}

/** Starts the post-mount controller once. Its bundle stays out of the startup chunk. */
export function startFirstScreenController(): void {
  if (timer !== null) return;
  const onVisibility = () => watchdog?.setVisible(document.visibilityState === "visible");
  document.addEventListener("visibilitychange", onVisibility);
  timer = setInterval(sync, POLL_MS);
  sync();
}
