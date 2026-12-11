declare module "*/map.js" {
  type TurnStep = import("../turn-lifecycle.js").TurnStep;
  export function completedReply(step: TurnStep): step is TurnStep & { content: string };
  export function modelWork(step: TurnStep): unknown;
}

declare module "*/background.js" {
  type TurnStep = import("../turn-lifecycle.js").TurnStep;
  export function isBackgroundReport(step: TurnStep, rawId: string): boolean;
  export function extractBackground(steps: readonly TurnStep[], rawId: string): import("../turn-lifecycle.js").BackgroundTasks;
}
