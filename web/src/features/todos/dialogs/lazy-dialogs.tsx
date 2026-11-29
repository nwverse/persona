import { useState } from "react";

import { lazyDialog } from "../../../views/LazyOverlay";
import type { HandoverDialogProps } from "./HandoverDialog";

const LazyHandoverDialog = lazyDialog(() => import("./HandoverDialog").then((m) => m.HandoverDialog));

export const NewTodoDialog = lazyDialog(() => import("./NewTodoDialog").then((m) => m.NewTodoDialog));
export const DecisionQueuePanel = lazyDialog(() => import("./DecisionQueuePanel").then((m) => m.DecisionQueuePanel));

function HandoverDialogEntry(props: HandoverDialogProps) {
  // Keep the original computer choice from when the handover target became active, before the form is loaded.
  const [initialMachine] = useState(() => props.machines.find((machine) => machine.online)?.id ?? "");
  return <LazyHandoverDialog {...props} initialMachine={initialMachine} />;
}

export const HandoverDialog = Object.assign(HandoverDialogEntry, { preload: LazyHandoverDialog.preload });
