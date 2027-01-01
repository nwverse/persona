// Shared on-demand loaders for expanded WorkGroup row details (ActionRow, WorkflowCard, TaskCard, Steps).
// Kept separate from WorkGroup.tsx so early entries like PlanCard / plan-step-anchors / jump-to-call never pull
// WorkGroup.tsx into the client-early catalog closure.
import { onDemand } from "../../lib/on-demand";

export const workActionRow = onDemand(() => import("./ActionRow"));
export const workWorkflowCard = onDemand(() => import("./WorkflowCard"));
export const workTaskCard = onDemand(() => import("./TaskCard"));
export const workNoticeRow = onDemand(() => import("./Steps"));

/** Preloads the opened-summary row and task card chunks (used by tests that assert synchronously after expand). */
export const preloadWorkDetails = () => Promise.all([workActionRow.load(), workWorkflowCard.load(), workTaskCard.load(), workNoticeRow.load()]);
