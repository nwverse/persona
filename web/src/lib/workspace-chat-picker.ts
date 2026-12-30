// The Agents a picker of chats offers; the picker loads on demand.
// Kept apart so that the first screen, which reads only the other file, does not carry it.
import type { ChatAgent, PickerChatRow } from "./workspace-chat";

/** Finished tasks the picker keeps before the older history is truncated (#40267). The currently shown Agent is
 *  always retained, even past this cap. */
export const RECENT_DONE_AGENT_LIMIT = 5;

/** The SubjectPicker's ordered rows: the open Workers first, then the capped finished history. Cancelled Agents are
 *  dropped unless they are the explicitly shown subject (so an opened cancelled panel keeps its title and check);
 *  the shown finished Agent is kept even when it falls outside the recent cap. `historyStart` marks the first
 *  finished row so the view can draw a divider without adding a separate menu item. */
export function pickerChatAgents(agents: readonly ChatAgent[], shownKey?: string): { active: ChatAgent[]; history: ChatAgent[]; rows: PickerChatRow[] } {
  const active: ChatAgent[] = [];
  const done: ChatAgent[] = [];
  for (const a of agents) {
    if (a.closed === "cancelled") continue;
    if (a.closed === "done") done.push(a);
    else active.push(a);
  }
  // chatAgents already orders closed tasks newest first; slice before adding the pinned shown one.
  const history = done.slice(0, RECENT_DONE_AGENT_LIMIT);
  const kept = new Set(history.map((a) => a.key));
  if (shownKey) {
    const shown = agents.find((a) => a.key === shownKey);
    if (shown && !kept.has(shown.key)) {
      if (shown.closed === "done" || shown.closed === "cancelled") history.push(shown);
    }
  }
  const rows: PickerChatRow[] = [
    ...active.map((agent) => ({ agent, historyStart: false })),
    ...history.map((agent, i) => ({ agent, historyStart: i === 0 && active.length > 0 })),
  ];
  return { active, history, rows };
}
