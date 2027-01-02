// Where the sidebar (either one) keeps the pinned Agents while its Agents section is hidden by default (#52237). Nothing
// pinned draws nothing and asks for nothing, not even the section's code.
import { useEffect, useState } from "react";
import { READ_TIMEOUT_MS } from "../lib/early-contract";
import { lazyPage } from "../lib/lazy-page";
import { useSidebarLocateContext } from "../lib/sidebar-locate";
import { useStore } from "../lib/store";
import { drawnWhenIn } from "./drawn-when-in";
import type { SidebarPinnedAgentsProps } from "./SidebarPinnedAgents";

/** Ends a locate of an Agent that has no row here, so it can go on to Bots. With `seen`, one of a pinned Agent, or any
 *  before the pins are read, gets as long as a read can take for all of it: the pins, the section's chunk, the layout and
 *  the complete list. `seen` is the locate whose row the section has: only the scroll to it is left, so time is not up. */
function NoRow({ seen }: { seen?: number }) {
  const { request, report } = useSidebarLocateContext();
  const at = request?.session;
  const waits = useStore((s) => seen !== undefined && (!s.loaded || s.pins.sessions.includes(`${at?.machineId}/${at?.sessionId}`)));
  useEffect(() => {
    if (!request?.session || (waits && seen === request.id)) return;
    if (!waits) return report(request.id, "missing");
    const given = setTimeout(report, READ_TIMEOUT_MS, request.id, "missing");
    return () => clearTimeout(given);
  }, [request, report, waits, seen]);
  return null;
}

const SidebarPinnedAgents = drawnWhenIn(lazyPage(() => import("./SidebarPinnedAgents").then((m) => m.SidebarPinnedAgents), { listed: false }), "sidebar_pinned_agents", NoRow);

/** `shown`: the section stands in for the Agents section, and answers a locate for it: an Agent that is not pinned is
 *  missing once the pins are read, a pinned one is the section's to find. */
export function SidebarPinnedAgentsSlot({ shown, ...props }: Omit<SidebarPinnedAgentsProps, "onOpen" | "onSeen">) {
  const on = useStore((s) => shown && s.pins.sessions.length > 0);
  // A menu or dialog opened from a row outlives the row: the last pin can go on another device while a name is typed.
  const [open, setOpen] = useState(false);
  const [seen, setSeen] = useState(0);
  return (
    <>
      {shown && <NoRow seen={seen} />}
      {(on || open) && <SidebarPinnedAgents {...props} shown={on} onOpen={setOpen} onSeen={setSeen} />}
    </>
  );
}
