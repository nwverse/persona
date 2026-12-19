import { useEffect, useEffectEvent, useRef } from "react";
import type { Machine } from "../../lib/types";
import type { ItemsErrorKind } from "./useTranscript";

/** The computer is being updated: the machine list says a deployment runs there (`deploying` / `deploy_phase`). */
export function machineUpdating(m: Pick<Machine, "deploying" | "deploy_phase"> | undefined): boolean {
  return Boolean(m?.deploying || m?.deploy_phase);
}

/** How a chat's failed first page is shown (#35788): as the computer updating when the hub said so (`node_updating`), or
 *  when a read timed out or failed while the machine list shows that computer updating (an older hub's 502 timeout). */
export function shownItemsErrorKind(kind: ItemsErrorKind | undefined, updating: boolean): ItemsErrorKind | undefined {
  if (kind === "updating") return kind;
  return updating && (kind === "timeout" || kind === "failed") ? "updating" : kind;
}

/** Reads the chat again once its computer's update ends (the machine list stops showing it), while the chat waits for
 *  that update (#35788): the same refresh a person's Retry does. */
export function useRetryWhenUpdated(waiting: boolean, updating: boolean, retry: () => void): void {
  const was = useRef(updating);
  const onEnded = useEffectEvent(() => {
    if (waiting) retry();
  });
  useEffect(() => {
    const ended = was.current && !updating;
    was.current = updating;
    if (ended) onEnded();
  }, [updating]);
}
