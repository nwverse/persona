import { memo, Suspense, type ComponentProps } from "react";
import { onDemand } from "../../lib/on-demand";
import type * as ModelPillMod from "./ModelPill";

export { useAssistantTurnFix } from "../../lib/assistant-turn-fix";

const modelPillMod = onDemand(() => import("./ModelPill"));

export const preloadModelPill = () => modelPillMod.load();

export const AgentModelPill = memo(function AgentModelPill(props: ComponentProps<typeof ModelPillMod.AgentModelPill>) {
  const mod = modelPillMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.AgentModelPill {...props} /></Suspense> : null;
});

export const AssistantModelPill = memo(function AssistantModelPill(props: ComponentProps<typeof ModelPillMod.AssistantModelPill>) {
  const mod = modelPillMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.AssistantModelPill {...props} /></Suspense> : null;
});
