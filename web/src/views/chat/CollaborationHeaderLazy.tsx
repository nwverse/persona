import { Suspense, type ComponentProps } from "react";
import { onDemand } from "../../lib/on-demand";
import type * as CollaborationHeaderMod from "./CollaborationHeader";

export const ROLE_ACTIVITY_SURFACE = "rounded-card bg-surface shadow-card role-activity";

const mod = onDemand(() => import("./CollaborationHeader"));
export const preloadCollaborationHeader = () => mod.load();

export function CollaborationHeader(props: ComponentProps<typeof CollaborationHeaderMod.CollaborationHeader>) {
  const loaded = mod.useModule(true);
  return loaded ? <Suspense fallback={null}><loaded.CollaborationHeader {...props} /></Suspense> : null;
}

export function useRoleActivityBinding(active: boolean, launcher?: string, model?: string) {
  const loaded = mod.useModule(active);
  return active && loaded ? loaded.roleActivityBinding(launcher, model) : undefined;
}
