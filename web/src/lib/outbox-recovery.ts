import { getToken } from "./api";
import { recheckOutbox } from "./outbox";
import { getState, onHubEvent, subscribe } from "./store";

const RECHECK_DELAY_MS = 250;

/** Coalesce recovery signals across conversations, including ones whose bubbles are off screen. */
export function startOutboxRechecks(): () => void {
  let timer: ReturnType<typeof setTimeout> | undefined;
  let scanAll = false;
  let previous = getState().outbox;
  const schedule = (all: boolean) => {
    scanAll ||= all;
    clearTimeout(timer);
    timer = setTimeout(() => {
      const includeChecked = scanAll;
      scanAll = false;
      if (!getToken() || navigator.onLine === false) return;
      for (const key of Object.keys(getState().outbox)) recheckOutbox(key, includeChecked);
    }, RECHECK_DELAY_MS);
  };
  const recover = () => schedule(true);
  const foreground = () => { if (document.visibilityState === "visible") recover(); };
  const offHello = onHubEvent("hello", recover);
  const offOutbox = subscribe(() => {
    const next = getState().outbox;
    if (next === previous) return;
    const added = Object.entries(next).some(([key, entries]) =>
      entries.some((entry) => entry.state === "failed" && entry.inDoubt && !entry.checkFailed && !previous[key]?.includes(entry)));
    previous = next;
    // A send can become uncertain without a disconnect. This also picks up messages restored when a chat opens.
    if (added && document.visibilityState === "visible") schedule(false);
  });
  window.addEventListener("online", recover);
  window.addEventListener("focus", foreground);
  document.addEventListener("visibilitychange", foreground);
  recover();
  return () => {
    clearTimeout(timer);
    offHello();
    offOutbox();
    window.removeEventListener("online", recover);
    window.removeEventListener("focus", foreground);
    document.removeEventListener("visibilitychange", foreground);
  };
}
