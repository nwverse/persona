// Thin lazy boundary for assistant transcript/dock widgets (Tasks.tsx), keeping the task tray, feed cards,
// and route chip off the cold app-first bundle while loading immediately on assistant conversations.
import { Suspense, type ComponentProps } from "react";
import { onDemand } from "../../lib/on-demand";
import { rowLoading } from "../../ui/row-loading";
import type * as TasksMod from "./Tasks";

const tasksMod = onDemand(() => import("./Tasks"));

export const preloadAssistantTasks = () => tasksMod.load();

export function AssistantActionBar(props: ComponentProps<typeof TasksMod.AssistantActionBar>) {
  const mod = tasksMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.AssistantActionBar {...props} /></Suspense> : null;
}

export function FeedLineView(props: ComponentProps<typeof TasksMod.FeedLineView>) {
  const mod = tasksMod.useModule(true);
  return mod ? <Suspense fallback={rowLoading}><mod.FeedLineView {...props} /></Suspense> : rowLoading;
}

export function QuickResultCard(props: ComponentProps<typeof TasksMod.QuickResultCard>) {
  const mod = tasksMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.QuickResultCard {...props} /></Suspense> : null;
}

export function RouteChip(props: ComponentProps<typeof TasksMod.RouteChip>) {
  const mod = tasksMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.RouteChip {...props} /></Suspense> : null;
}
