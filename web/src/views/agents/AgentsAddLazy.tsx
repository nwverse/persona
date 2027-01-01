import { Suspense, type ComponentProps } from "react";
import { onDemand } from "../../lib/on-demand";
import type * as AgentsAddMod from "./AgentsAdd";

const agentsAddMod = onDemand(() => import("./AgentsAdd"));
export const preloadAgentsAdd = () => agentsAddMod.load();

export function AgentsAdd(props: ComponentProps<typeof AgentsAddMod.AgentsAdd>) {
  const mod = agentsAddMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.AgentsAdd {...props} /></Suspense> : null;
}
