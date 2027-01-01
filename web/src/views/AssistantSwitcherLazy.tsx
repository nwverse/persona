import { memo, Suspense, type ComponentProps } from "react";
import { onDemand } from "../lib/on-demand";
import "./theme";
import type * as AssistantSwitcherMod from "./AssistantSwitcher";

const switcherMod = onDemand(() => import("./AssistantSwitcher"));
export const preloadAssistantSwitcher = () => switcherMod.load();

export const AssistantSwitcher = memo(function AssistantSwitcher(
  props: ComponentProps<typeof AssistantSwitcherMod.AssistantSwitcher>,
) {
  const mod = switcherMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.AssistantSwitcher {...props} /></Suspense> : null;
});
