// The chat's folded task lists (lib/task-plan.ts taskPlans, #29276), which ChatView gives every exchange: a task call's
// plan card draws the list as it stood after that call, which only the whole chat knows. Its own context, not
// ChatContext, so a changed list redraws the exchanges and nothing else that reads the chat's context.
import { createContext } from "react";
import { NO_TASK_PLANS, type TaskPlans } from "../../lib/task-plan";

export const TaskPlansContext = createContext<TaskPlans>(NO_TASK_PLANS);
