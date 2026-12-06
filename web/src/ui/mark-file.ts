// Agent and brand marks are files of their own (`?no-inline`, #10844, #18057), not data in every first screen's code.
// Each draws in a box of its final size from the first frame, so nothing moves when its file arrives. A file that cannot
// load (the hub was redeployed under the page, or it is offline) draws the mark's stand-in instead, the agent's letter
// or the connector's generic icon, never an empty box.
import { useEffect, useSyncExternalStore } from "react";

const failed = new Set<string>();
const asked = new Set<string>();
const listeners = new Set<() => void>();

function check(src: string) {
  if (asked.has(src)) return;
  asked.add(src);
  const probe = new Image();
  probe.onerror = () => {
    failed.add(src);
    for (const listener of listeners) listener();
  };
  probe.src = src;
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Whether a mark's file failed to load; `src` is asked for once a page. */
export function useMarkFailed(src: string | undefined): boolean {
  const out = useSyncExternalStore(subscribe, () => !!src && failed.has(src), () => false);
  useEffect(() => {
    if (src) check(src);
  }, [src]);
  return out;
}
