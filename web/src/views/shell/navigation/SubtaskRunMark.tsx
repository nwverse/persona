import type { CSSProperties } from "react";
import { Icon } from "../../../ui/icons";

/** The neutral background-running mark (scheme A): the working arc, starting ring, and queued clock in --ink-2
 *  (or the tooltip foreground on the dark tooltip surface), never the warm orange reserved for caution. Same shapes
 *  as StatusMark so the row, the tray and the tooltip read alike. */
export function SubtaskRunMark({ starting, queued, tone = "row" }: { starting?: boolean; queued?: boolean; tone?: "row" | "tooltip" }) {
  const color = tone === "tooltip" ? "var(--tooltip-fg)" : "var(--ink-2)";
  return queued || starting ? (
    <span aria-hidden className="status-mark shrink-0" data-shape={queued ? "wait" : "ring"} data-state={queued ? "queued" : "starting"} data-size="sm" style={{ "--mark-color": color } as CSSProperties}>
      {queued && <Icon name="clock" size={11} stroke={2} />}
    </span>
  ) : (
    <svg aria-hidden className="status-mark busy-motion shrink-0" data-shape="arc" data-state="working" data-size="sm" viewBox="0 0 18 18" style={{ color }}>
      <circle cx="9" cy="9" r="7.5" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round" pathLength={100} strokeDasharray="28 72" />
    </svg>
  );
}
