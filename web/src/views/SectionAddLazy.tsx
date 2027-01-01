import { Suspense, type ComponentProps } from "react";
import { onDemand } from "../lib/on-demand";
import type * as SectionAddMod from "./SectionAdd";

export type { SectionAddDeps, SectionAddProps, SectionAddViewProps } from "./SectionAdd";

const sectionAddMod = onDemand(() => import("./SectionAdd"));
export const preloadSectionAdd = () => sectionAddMod.load();

export function SectionAdd(props: ComponentProps<typeof SectionAddMod.SectionAdd>) {
  const mod = sectionAddMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.SectionAdd {...props} /></Suspense> : null;
}
