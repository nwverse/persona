import { Suspense, type ComponentProps } from "react";
import { onDemand } from "../../lib/on-demand";
import type * as WorkGroupMod from "./WorkGroup";

export type { WorkProps } from "./WorkGroup";

const workGroupMod = onDemand(() => import("./WorkGroup"));
export const preloadWorkGroup = () => workGroupMod.load();

export function WorkNodes(props: ComponentProps<typeof WorkGroupMod.WorkNodes>) {
  const mod = workGroupMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.WorkNodes {...props} /></Suspense> : null;
}

export function WorkGroup(props: ComponentProps<typeof WorkGroupMod.WorkGroup>) {
  const mod = workGroupMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.WorkGroup {...props} /></Suspense> : null;
}

export function SessionAwaitingProvider(props: ComponentProps<typeof WorkGroupMod.SessionAwaitingProvider>) {
  const mod = workGroupMod.useModule(props.steps.length > 0);
  if (props.steps.length === 0 || !mod) return <>{props.children}</>;
  return <mod.SessionAwaitingProvider {...props} />;
}
