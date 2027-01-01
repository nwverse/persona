import { Suspense, type ComponentProps } from "react";
import { onDemand } from "../../../lib/on-demand";
import type * as SubtaskBadgeMod from "./SubtaskBadge";

const subtaskBadgeMod = onDemand(() => import("./SubtaskBadge"));
export const preloadSubtaskBadge = () => subtaskBadgeMod.load();

function SubtaskPreviewHost(props: ComponentProps<typeof SubtaskBadgeMod.useSubtaskPreview extends (p: infer P) => unknown ? (p: P) => null : never>) {
  const mod = subtaskBadgeMod.useModule(true);
  if (!mod) return null;
  return <SubtaskPreviewMounted mod={mod} {...props} />;
}

function SubtaskPreviewMounted({
  mod,
  ...props
}: { mod: typeof SubtaskBadgeMod } & Parameters<typeof SubtaskBadgeMod.useSubtaskPreview>[0]) {
  return <Suspense fallback={null}>{mod.useSubtaskPreview(props)}</Suspense>;
}

export function useSubtaskPreview(props: Parameters<typeof SubtaskBadgeMod.useSubtaskPreview>[0]) {
  if (!props.enabled) return null;
  return <SubtaskPreviewHost {...props} />;
}
