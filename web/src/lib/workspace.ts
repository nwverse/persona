// The right-hand workspace (#30419; Settings › Labs "Right-hand workspace", lib/labs-workspace.ts): while the trial is on,
// the panel beside an Agent chat is a row of tabs (views/WorkspaceTabs.tsx). lib/panel.ts still holds what is shown and
// its back stack; this module files every change of it under a tab and keeps each tab's stack, so choosing a tab again
// puts its panels back as they were, and switching tabs is never a step on the back stack.
//
// Where a panel goes: one drilled into from inside the panel (pushed, popped or replaced in place) stays in the tab it
// was opened from; one opened from outside goes to its kind's tab: the Agent's Files (and Git), its Terminal, the screen
// of the computer it runs on, else the one temporary tab, which the next such panel replaces. A terminal or screen
// pushed from inside another tab (an Agent's panel's terminal button) moves to its own tab. Closing the panel closes the
// temporary tab; the other tabs keep where they were for the rest of the page's life.
import { useSyncExternalStore } from "react";
import { executionMachineId } from "./mesh";
import { closePanel, getPanel, getPanelHistory, openPanel, subscribePanel, type Panel } from "./panel";
import { routeAt, type Route } from "./router";
import { getSession } from "./store";
import { splitSubagentLink } from "./subagent-link";
import { WORKSPACE_LAB_EVENT, WORKSPACE_LAB_KEY, workspaceLab } from "./workspace-lab";

function subscribeWorkspaceLab(l: () => void): () => void {
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === WORKSPACE_LAB_KEY) l();
  };
  window.addEventListener("storage", storage);
  window.addEventListener(WORKSPACE_LAB_EVENT, l);
  return () => {
    window.removeEventListener("storage", storage);
    window.removeEventListener(WORKSPACE_LAB_EVENT, l);
  };
}

/** The switch, kept current (the Labs page in this tab, or another tab). */
export function useWorkspaceLab(): boolean {
  return useSyncExternalStore(subscribeWorkspaceLab, workspaceLab, () => false);
}

export type WorkspaceTab = "files" | "terminal" | "screen" | "temp";

/** The Agent chat a page shows, the conversation the workspace belongs to. */
export interface WorkspacePage {
  mid: string;
  sid: string;
}

/** The Agent chat `route` shows: a session's page, or a tab's page at its pane (`/t/…/<sid>`, where an Agent's page
 *  settles); a subagent's link shows its parent's chat. Null on any other page. */
export function pageOfRoute(route: Route | null): WorkspacePage | null {
  if ((route?.name !== "session" && route?.name !== "tab") || !route.sid) return null;
  const sub = splitSubagentLink(route.sid);
  return { mid: route.mid, sid: sub ? sub.parent : route.sid };
}

function pageNow(): WorkspacePage | null {
  return typeof location === "undefined" ? null : pageOfRoute(routeAt(location.href));
}

/** The computer whose screen the page's Screen tab shows: the one the Agent runs on. */
export function screenMachine(page: WorkspacePage): string {
  const s = getSession(page.mid, page.sid);
  return s ? executionMachineId(s) : page.mid;
}

/** The tab a panel opened from outside goes to on `page`. */
export function homeTab(page: WorkspacePage, p: Panel): WorkspaceTab {
  const own = "sid" in p && p.mid === page.mid && p.sid === page.sid;
  if ((p.kind === "files" || p.kind === "git") && own) return "files";
  if (p.kind === "terminal" && own) return "terminal";
  if (p.kind === "screen" && p.mid === screenMachine(page)) return "screen";
  return "temp";
}

interface Memory {
  active?: WorkspaceTab;
  /** The last fixed tab shown: where closing the temporary tab goes back to. */
  lastFixed?: Exclude<WorkspaceTab, "temp">;
  /** Each tab's stack, its shown panel last. */
  stacks: Partial<Record<WorkspaceTab, readonly Panel[]>>;
}

/** How many conversations' tabs are kept (this page's life only). */
const KEPT_PAGES = 50;
const memory = new Map<string, Memory>();

function memoryOf(page: WorkspacePage): Memory {
  const key = `${page.mid}/${page.sid}`;
  let m = memory.get(key);
  if (!m) {
    m = { stacks: {} };
    memory.set(key, m);
    if (memory.size > KEPT_PAGES) memory.delete(memory.keys().next().value!);
  }
  return m;
}

/** What the workspace of `page` holds now: the chosen tab, the temporary tab's shown panel, and the Terminal and Screen
 *  tabs' own panels, which the side panel keeps mounted while another tab is shown (the terminal until the panel closes,
 *  the screen for 30 s), if any. */
export function workspaceOf(page: WorkspacePage): {
  active?: WorkspaceTab;
  temp?: Panel;
  terminal?: Extract<Panel, { kind: "terminal" }>;
  screen?: Extract<Panel, { kind: "screen" }>;
} {
  const m = memoryOf(page);
  const temp = m.stacks.temp;
  const terminal = m.stacks.terminal?.find((p): p is Extract<Panel, { kind: "terminal" }> => p.kind === "terminal");
  const screen = m.stacks.screen?.find((p): p is Extract<Panel, { kind: "screen" }> => p.kind === "screen");
  return { active: m.active, temp: temp?.[temp.length - 1], terminal, screen };
}

const listeners = new Set<() => void>();
let version = 0;
const changed = () => {
  version += 1;
  listeners.forEach((l) => l());
};

export function subscribeWorkspace(l: () => void): () => void {
  listeners.add(l);
  return () => listeners.delete(l);
}

export const workspaceVersion = () => version;

let seen: { current: Panel | null; history: readonly Panel[] } = { current: null, history: [] };
let applying = false;
let watching = false;

const remember = (m: Memory, tab: WorkspaceTab, stack: readonly Panel[]) => {
  m.active = tab;
  m.stacks[tab] = stack;
  if (tab !== "temp") m.lastFixed = tab;
};

/** Shows `stack` (its last panel, the rest under it as the back stack) without filing the steps under any tab. */
function apply(stack: readonly Panel[]) {
  applying = true;
  try {
    openPanel(stack[0]!, { push: false });
    for (const p of stack.slice(1)) openPanel(p, { push: true });
  } finally {
    applying = false;
    seen = { current: getPanel(), history: getPanelHistory() };
  }
}

function observe() {
  const current = getPanel();
  const history = getPanelHistory();
  const was = seen;
  seen = { current, history };
  if (applying || !workspaceLab()) return;
  const page = pageNow();
  if (!page) return;
  const m = memoryOf(page);
  if (!current) {
    // closed: the temporary tab goes with it, the others keep where they were
    if (m.stacks.temp) {
      delete m.stacks.temp;
      if (m.active === "temp") m.active = m.lastFixed;
      changed();
    }
    return;
  }
  // the back stack cleared under the same panel (the page moved on, the panel stayed): filed on this page as if opened
  // from outside, unless it is already what this page's chosen tab shows
  if (current === was.current && history !== was.history && !history.length) {
    const shown = m.active ? m.stacks[m.active] : undefined;
    if (shown?.[shown.length - 1] === current) return;
    remember(m, homeTab(page, current), [current]);
    changed();
    return;
  }
  const pushed = history !== was.history && history.length > 0 && history[history.length - 1] === was.current;
  const popped = was.history.length > 0 && history.length === was.history.length - 1 && current === was.history[was.history.length - 1];
  const inPlace = Boolean(was.current) && m.active !== undefined && (pushed || popped || history === was.history || current === was.current);
  const home = homeTab(page, current);
  if (inPlace && pushed && (home === "terminal" || home === "screen") && m.active !== home) {
    // a terminal or screen opened from inside another tab: that tab goes back to what it showed, this one to its own tab
    m.stacks[m.active!] = [...was.history, was.current!];
    remember(m, home, [current]);
    apply([current]);
  } else {
    remember(m, inPlace ? m.active! : home, [...history, current]);
  }
  changed();
}

/** Starts filing the panel's changes (once): what is open now is filed as opened from outside. */
export function watchWorkspace() {
  if (watching) return;
  watching = true;
  seen = { current: null, history: [] };
  subscribePanel(observe);
  observe();
}

/** Chooses `tab` on `page`: what it showed last, else `fallback` (a fixed tab's own panel). */
export function chooseTab(page: WorkspacePage, tab: WorkspaceTab, fallback?: Panel) {
  const m = memoryOf(page);
  const current = getPanel();
  if (current && m.active) m.stacks[m.active] = [...getPanelHistory(), current];
  const kept = m.stacks[tab];
  const stack = kept?.length ? kept : fallback ? [fallback] : undefined;
  if (!stack) return;
  remember(m, tab, stack);
  apply(stack);
  changed();
}

/** Closes the temporary tab: the last fixed tab comes back (`fallback` gives a fixed tab's own panel), else the panel
 *  closes. */
export function closeTempTab(page: WorkspacePage, fallback: (tab: Exclude<WorkspaceTab, "temp">) => Panel | undefined) {
  const m = memoryOf(page);
  delete m.stacks.temp;
  if (m.active !== "temp") {
    changed();
    return;
  }
  const back = m.lastFixed;
  const kept = back ? m.stacks[back] : undefined;
  const own = back ? fallback(back) : undefined;
  const stack = kept?.length ? kept : own ? [own] : undefined;
  if (back && stack) {
    remember(m, back, stack);
    apply(stack);
  } else {
    m.active = undefined;
    closePanel();
  }
  changed();
}

/** Forgets every conversation's tabs (tests). */
export function resetWorkspace() {
  memory.clear();
  seen = { current: getPanel(), history: getPanelHistory() };
  changed();
}
