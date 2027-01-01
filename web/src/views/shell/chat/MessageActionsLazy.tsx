// Thin lazy wrapper for MessageActions.tsx: renders the message content immediately on cold first paint
// while deferring hover/context menus, translation, reactions, and footer action wiring off app-first.
import { Suspense, type ComponentProps } from "react";
import { onDemand } from "../../../lib/on-demand";
import type * as MessageActionsMod from "./MessageActions";

const messageActionsMod = onDemand(() => import("./MessageActions"));
export const preloadMessageActions = () => messageActionsMod.load();

export function MessageActions(props: ComponentProps<typeof MessageActionsMod.MessageActions>) {
  const mod = messageActionsMod.useModule(true);
  if (mod) {
    return (
      <Suspense fallback={<div className={props.className}>{props.children}</div>}>
        <mod.MessageActions {...props} />
      </Suspense>
    );
  }
  return <div className={props.className}>{props.children}</div>;
}
