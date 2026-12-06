import type { AssistantInfo } from "./types";

export const ASSISTANT_LABS = ["todos_v2", "tasks_kernel", "timeline_highlights", "agents_highlights", "settings_v2"] as const;
export const UI_LABS = ["todo_detail_layout", "verify_drawer", "review_report", "sidebar_keep_place", "code_projects", "sidebar_main_tasks"] as const;
export type UILabId = (typeof UI_LABS)[number];

export const uiLabStorageKey = (id: UILabId) => `persona.labs.${id}`;
export function localUILabEnabled(id: UILabId): boolean {
  try { return localStorage.getItem(uiLabStorageKey(id)) === "1"; }
  catch { return false; }
}

export const TERMINAL_LABS_ID = "terminal";
export const LABS_CATALOG = [...ASSISTANT_LABS, ...UI_LABS, TERMINAL_LABS_ID] as const;
export type LabId = (typeof LABS_CATALOG)[number];
export type LabSettings = Pick<AssistantInfo, (typeof ASSISTANT_LABS)[number] | UILabId>;

function isAvailable(id: LabId, settings: LabSettings): boolean {
  return id === TERMINAL_LABS_ID || typeof settings[id] === "boolean" || settings[id] === null;
}

export function visibleLabs(settings: LabSettings): LabId[] {
  return LABS_CATALOG.filter((id) => isAvailable(id, settings));
}

export function unseenLabs(settings: LabSettings, webgl: boolean, seen: readonly string[], pending: readonly string[] = []): LabId[] {
  return LABS_CATALOG.filter((id) => isUnseenLab(id, settings, webgl, seen, pending));
}

function isEnabled(id: Exclude<LabId, typeof TERMINAL_LABS_ID>, settings: LabSettings): boolean {
  const value = settings[id];
  return value === true || (value === null && UI_LABS.some((lab) => lab === id && localUILabEnabled(lab)));
}

export function isUnseenLab(id: LabId, settings: LabSettings, webgl: boolean, seen: readonly string[], pending: readonly string[]): boolean {
  return isAvailable(id, settings)
    && (id === TERMINAL_LABS_ID ? !webgl : !isEnabled(id, settings))
    && !seen.includes(id) && !pending.includes(id);
}
