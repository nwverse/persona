import { Suspense, type ComponentProps } from "react";
import { onDemand } from "../../../lib/on-demand";
import type * as NavHistoryArrowsMod from "./NavHistoryArrows";

const navHistoryMod = onDemand(() => import("./NavHistoryArrows"));
export const preloadNavHistoryArrows = () => navHistoryMod.load();

export function NavHistoryArrows(props: ComponentProps<typeof NavHistoryArrowsMod.NavHistoryArrows>) {
  const mod = navHistoryMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.NavHistoryArrows {...props} /></Suspense> : null;
}
