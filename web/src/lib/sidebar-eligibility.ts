import type { SidebarPrefs } from "./sidebar-pages";

export const isExtensionPage = (k: string) => k.startsWith("p:");

// Freeze existing Core destinations independently of NAV_PAGES. A new catalog entry, top flag or
// order written by a reorder is not consent. Module and extension owners supply their own candidates.
const existingPages = new Set(["settings", "home", "inbox", "messages", "starred", "workspace-board", "todos", "review-center", "tasks", "routines", "kb", "machines", "published"]);

export function sidebarPageEnabled({ k, modulePage }: { k: string; modulePage?: boolean }, prefs?: SidebarPrefs): boolean {
  return existingPages.has(k) || isExtensionPage(k) || !!modulePage
    || !!prefs && (prefs.shown.includes(k) || prefs.hidden.includes(k) || Object.hasOwn(prefs.assign ?? {}, k));
}
