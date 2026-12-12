// Settings › Labs "Right-hand workspace" (#30419): the switch, read where a page needs it. A chat's header asks it on the
// first screen (views/chat/ChatView.tsx: a wide screen's terminal opens in the panel), so it is only these few lines; the
// Labs page's source (lib/labs-workspace.ts) and the side panel's tabs (lib/workspace.ts) load later.
export const WORKSPACE_LAB_KEY = "persona.labs.side_workspace";
/** Fired on the window when this tab turns the trial on or off (other tabs hear the storage event). */
export const WORKSPACE_LAB_EVENT = "persona:labs-side-workspace";

export function workspaceLab(): boolean {
  try {
    return localStorage.getItem(WORKSPACE_LAB_KEY) === "1";
  } catch {
    return false;
  }
}
