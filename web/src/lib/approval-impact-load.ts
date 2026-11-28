// What an approval would do outside this computer (lib/approval-impact.ts) is read only where an approval card is: the
// Overview's "Needs you" rows, and the chat's own cards, which are lazy already. It loads with the first such row, so its
// rules are not on every first screen (#18057). Until it is in, a row offers nothing to answer in one tap: it never
// shows an Allow that the explanation would have taken away.
import { useEffect, useSyncExternalStore } from "react";
import type * as ApprovalImpact from "./approval-impact";
import { isCommandPrompt } from "./command-prompt";
import type { Interaction } from "./types";

type Rules = typeof ApprovalImpact;

let rules: Rules | undefined;
let loading: Promise<Rules> | undefined;
const listeners = new Set<() => void>();

/** The rules, loaded once; a failed load is tried again on the next call. */
export function loadApprovalImpact(): Promise<Rules> {
  return (loading ??= import("./approval-impact").then(
    (m) => {
      rules = m;
      for (const listener of listeners) listener();
      return m;
    },
    (err) => {
      loading = undefined;
      throw err;
    },
  ));
}

/** The rules once they are in; undefined while they load (and the load starts). */
export function approvalImpactRules(): Rules | undefined {
  if (!rules) void loadApprovalImpact().catch(() => {});
  return rules;
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

const snapshot = () => rules;

/** The rules for a view that shows approval cards (`wanted`): it draws again when they arrive. */
export function useApprovalImpactRules(wanted: boolean): Rules | undefined {
  const current = useSyncExternalStore(subscribe, snapshot, snapshot);
  useEffect(() => {
    if (wanted && !current) void loadApprovalImpact().catch(() => {});
  }, [wanted, current]);
  return current;
}

/** Whether the rules can say anything about `ix`: a tool approval, or a command prompt read off the terminal. */
export function approvalReviewMayApply(ix: Interaction): boolean {
  return ix.kind === "permission" || (ix.kind === "screen" && isCommandPrompt(ix.dialog));
}
