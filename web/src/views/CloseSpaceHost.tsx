// Close Space… (#19207): the dialog a space's menu opens (lib/space-close.ts openCloseSpace), held here in the app shell
// so it outlives the menu. The dialog is its own chunk, loaded when the menu opens it.
import { useEffect, useState } from "react";
import { onOpenCloseSpace, type SpaceCloseTarget } from "../lib/space-close";
import { lazyDialog } from "./LazyOverlay";

const CloseSpaceDialog = lazyDialog(() => import("./CloseSpaceDialog").then((m) => m.CloseSpaceDialog));

export function CloseSpaceHost() {
  const [target, setTarget] = useState<SpaceCloseTarget | null>(null);
  useEffect(() => onOpenCloseSpace(setTarget), []);
  if (!target) return null;
  return <CloseSpaceDialog key={`${target.machineId}|${target.name}|${target.sessions.join(",")}`} open target={target} onClose={() => setTarget(null)} />;
}
