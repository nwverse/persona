// Thin lazy boundary for SidebarDirections.tsx: keeps the direction tree disclosures and drag-reorder UI
// off app-first while passing rows straight through when no direction tree node is present.
import { Suspense, type ComponentProps } from "react";
import type { Direction, DirectionFiledSession } from "../lib/direction-tree";
import { onDemand } from "../lib/on-demand";
import type * as SidebarDirectionsMod from "./SidebarDirections";

export { resolveSidebarDirections, sidebarConversations, type SidebarDirectionEntry } from "../lib/direction-conversations";
export type { DirectionDragHeaderProps, SidebarDirectionsSectionProps } from "./SidebarDirections";

const directionsMod = onDemand(() => import("./SidebarDirections"));
export const preloadSidebarDirections = () => directionsMod.load();

export function hasVisibleDirectionChildren(
  node: Direction | undefined,
  isHiddenFiledSession?: (filed: Pick<DirectionFiledSession, "machine_id" | "session_id" | "assistant">) => boolean,
  includeFiledSessions = true,
): node is Direction {
  if (!node) return false;
  if (node.tasks?.length) return true;
  if (!includeFiledSessions || !node.sessions?.length) return false;
  return isHiddenFiledSession ? node.sessions.some((s) => !isHiddenFiledSession(s)) : true;
}

export function SidebarDirectionRow(props: ComponentProps<typeof SidebarDirectionsMod.SidebarDirectionRow>) {
  const mod = directionsMod.useModule(true);
  if (mod) return <Suspense fallback={null}><mod.SidebarDirectionRow {...props} /></Suspense>;
  const content = typeof props.row === "function" ? props.row(null) : props.row;
  return <>{content}</>;
}

export function SidebarMainChatTasks(props: ComponentProps<typeof SidebarDirectionsMod.SidebarMainChatTasks>) {
  const hasChildren = hasVisibleDirectionChildren(props.node, props.isHiddenFiledSession);
  const mod = directionsMod.useModule(hasChildren);
  if (hasChildren && mod) return <Suspense fallback={null}><mod.SidebarMainChatTasks {...props} /></Suspense>;
  const content = typeof props.row === "function" ? props.row(null) : props.row;
  return <>{content}</>;
}

export function SidebarConversationRow(props: ComponentProps<typeof SidebarDirectionsMod.SidebarConversationRow>) {
  const hasChildren = hasVisibleDirectionChildren(props.node, props.isHiddenFiledSession);
  const mod = directionsMod.useModule(hasChildren);
  if (hasChildren && mod) return <Suspense fallback={null}><mod.SidebarConversationRow {...props} /></Suspense>;
  const content = typeof props.row === "function" ? props.row(null) : props.row;
  return <>{content}</>;
}

export function SidebarDirectionsSection(props: ComponentProps<typeof SidebarDirectionsMod.SidebarDirectionsSection>) {
  const mod = directionsMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.SidebarDirectionsSection {...props} /></Suspense> : null;
}
