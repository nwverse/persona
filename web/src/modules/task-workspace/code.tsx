// Lazy module code entry for `task-workspace` (#19908 P4-6).
import type { ModuleCode } from "../../core/module-host";
import { TaskWorkspaceBoard } from "./TaskWorkspaceBoard";
import { TaskWorkspaceDetailContext } from "./TaskWorkspaceDetailContext";
import "./task-workspace.css";

export const code: ModuleCode = {
  tasks: {
    "tasks.page": TaskWorkspaceBoard,
    "tasks.detail": TaskWorkspaceDetailContext,
  },
};
