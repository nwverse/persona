import { Suspense, type ComponentProps } from "react";
import { onDemand } from "../lib/on-demand";
import type { AgentRowStyle } from "../lib/agents-display";
import { GROUP_FILL } from "./SidebarParts";
import type * as SidebarTreeMod from "./SidebarTree";

export { GROUP_FILL };
export type { SpaceMenuFn, WorkspaceTreeActions } from "./SidebarTree";

/** State cards are cards of their own: no fill around them, a little room between them. */
export const groupFill = (style: AgentRowStyle) => (style === "cards" ? "mt-1 flex flex-col gap-1.5" : GROUP_FILL);

const treeMod = onDemand(() => import("./SidebarTree"));
/** Preloads the full SidebarTree chunk (used on LegacyAgentsBlock mount and in tests). */
export const preloadSidebarTree = () => treeMod.load();

export function useSidebarTreeModule(enabled: boolean) {
  return treeMod.useModule(enabled);
}

export function SessionTally(props: ComponentProps<typeof SidebarTreeMod.SessionTally>) {
  const mod = treeMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.SessionTally {...props} /></Suspense> : null;
}

export function SpaceSection(props: ComponentProps<typeof SidebarTreeMod.SpaceSection>) {
  const mod = treeMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.SpaceSection {...props} /></Suspense> : null;
}

export function ShellSpaceSection(props: ComponentProps<typeof SidebarTreeMod.ShellSpaceSection>) {
  const mod = treeMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.ShellSpaceSection {...props} /></Suspense> : null;
}

export function LooseSection(props: ComponentProps<typeof SidebarTreeMod.LooseSection>) {
  const mod = treeMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.LooseSection {...props} /></Suspense> : null;
}

export function MachineSection(props: ComponentProps<typeof SidebarTreeMod.MachineSection>) {
  const mod = treeMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.MachineSection {...props} /></Suspense> : null;
}

export function RepoMachineSection(props: ComponentProps<typeof SidebarTreeMod.RepoMachineSection>) {
  const mod = treeMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.RepoMachineSection {...props} /></Suspense> : null;
}

export function TodoTreeView(props: ComponentProps<typeof SidebarTreeMod.TodoTreeView>) {
  const mod = treeMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.TodoTreeView {...props} /></Suspense> : null;
}

export function GroupBranch(props: ComponentProps<typeof SidebarTreeMod.GroupBranch>) {
  const mod = treeMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.GroupBranch {...props} /></Suspense> : null;
}

export function OtherConversationsSection(props: ComponentProps<typeof SidebarTreeMod.OtherConversationsSection>) {
  const mod = treeMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.OtherConversationsSection {...props} /></Suspense> : null;
}
