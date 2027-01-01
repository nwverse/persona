// Thin lazy boundary for SidebarDirections.tsx: keeps the direction tree disclosures and drag-reorder UI
// off app-first while passing rows straight through (preserving spacer slot and pinned rows) before the lazy module arrives.
import { Suspense, type ComponentProps, type ReactNode } from "react";
import type { Direction, DirectionFiledSession } from "../lib/direction-tree";
import { onDemand } from "../lib/on-demand";
import { cx } from "../ui/atoms";
import { useSidebarConversationsPlacement } from "./shell/navigation/SidebarRows";
import type * as SidebarDirectionsMod from "./SidebarDirections";

export { resolveSidebarDirections, sidebarConversations, type SidebarDirectionEntry } from "../lib/direction-conversations";
export type { DirectionDragHeaderProps, SidebarDirectionsSectionProps } from "./SidebarDirections";

const directionsMod = onDemand(() => import("./SidebarDirections"));
export const preloadSidebarDirections = () => directionsMod.load();

const CONVERSATION_SLOT = "sidebar-conversation-disclosure flex h-5 w-3 shrink-0 items-center justify-center [@media(pointer:coarse)]:h-11";
const CONVERSATION_SPACER = <span aria-hidden data-conversation-slot="spacer" className={cx(CONVERSATION_SLOT, "invisible")} />;

function drawRow(row: ReactNode | ((leading: ReactNode) => ReactNode), leading: ReactNode) {
  if (typeof row === "function") return row(leading);
  if (!leading) return row;
  return <div className="flex items-center">{leading}<div className="min-w-0 flex-1">{row}</div></div>;
}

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
  return <>{drawRow(props.row, null)}</>;
}

export function SidebarMainChatTasks(props: ComponentProps<typeof SidebarDirectionsMod.SidebarMainChatTasks>) {
  const hasChildren = hasVisibleDirectionChildren(props.node, props.isHiddenFiledSession);
  const mod = directionsMod.useModule(hasChildren);
  if (hasChildren && mod) return <Suspense fallback={null}><mod.SidebarMainChatTasks {...props} /></Suspense>;
  return <>{drawRow(props.row, null)}</>;
}

export function SidebarConversationRow(props: ComponentProps<typeof SidebarDirectionsMod.SidebarConversationRow>) {
  const convPlacement = useSidebarConversationsPlacement();
  const hasChildren = hasVisibleDirectionChildren(props.node, props.isHiddenFiledSession);
  const mod = directionsMod.useModule(hasChildren);
  if (hasChildren && mod) return <Suspense fallback={null}><mod.SidebarConversationRow {...props} /></Suspense>;
  return <>{drawRow(props.row, convPlacement.showDirectionTodos && props.reserveSlot ? CONVERSATION_SPACER : null)}</>;
}

export function SidebarDirectionsSection(props: ComponentProps<typeof SidebarDirectionsMod.SidebarDirectionsSection>) {
  const mod = directionsMod.useModule(true);
  if (mod) return <Suspense fallback={null}><mod.SidebarDirectionsSection {...props} /></Suspense>;
  if (props.directions.length === 0) return null;
  const dataAttr = props.dataAttr ?? "directions";
  return (
    <div {...(dataAttr === "pinned" ? { "data-pinned-conversations": "" } : { "data-directions-section": "" })} data-arrange-group={props.arrangeGroup}>
      <div data-conv-heading="" data-arrange-group-head={props.arrangeGroup} className="rounded-control px-2 py-0.5 text-submeta font-semibold text-ink-3">
        {props.label}
      </div>
      <div className="sidebar-indent" data-conv-rows="">
        {props.directions.map((d) => (
          <div key={d.id}>
            {props.renderItem ? props.renderItem(d) : drawRow(props.renderRow(d), null)}
          </div>
        ))}
      </div>
    </div>
  );
}
