// Settings › Labs: keep the sidebar where it is when an Agent under a to-do is opened (#21604). Local to this browser
// (localStorage), off by default: off, a click reveals the matching Agents row as it always did. The Labs page draws it
// through the generic configuration form, as the terminal renderer's module (lib/labs-terminal.ts) does.
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource, type ConfigurationUpdate } from "./configuration/contract";

export const SIDEBAR_KEEP_PLACE_KEY = "persona.labs.sidebar_keep_place";
export const SIDEBAR_KEEP_PLACE_ID = "sidebar-keep-place";
const FIELD = "keep_place";

const listeners = new Set<() => void>();

/** Whether the lab is on in this browser; an unreadable store reads as off. */
export function sidebarKeepPlace(): boolean {
  try {
    return localStorage.getItem(SIDEBAR_KEEP_PLACE_KEY) === "1";
  } catch {
    return false;
  }
}

function write(on: boolean): boolean {
  const raw = on ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(SIDEBAR_KEEP_PLACE_KEY);
    else localStorage.setItem(SIDEBAR_KEEP_PLACE_KEY, raw);
    if (localStorage.getItem(SIDEBAR_KEEP_PLACE_KEY) !== raw) return false;
  } catch {
    return false;
  }
  listeners.forEach((l) => l());
  return true;
}

function document_(): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: SIDEBAR_KEEP_PLACE_ID,
    revision: String(sidebarKeepPlace()),
    title: t("settings-labs.area_sidebar"),
    groups: [{ id: "sidebar", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.sidebar_keep_place_title"), description: t("settings-labs.sidebar_keep_place_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.sidebar_keep_place_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.sidebar_keep_place_rollback") },
      ],
    }] }],
    values: { [FIELD]: sidebarKeepPlace() },
  };
}

export function sidebarKeepPlaceLabsSource(): ConfigurationSource {
  return {
    key: `labs:${SIDEBAR_KEEP_PLACE_ID}`,
    read: async () => document_(),
    update: async (u: ConfigurationUpdate) => {
      const refused = checkUpdate(document_(), u);
      if (refused) throw refused;
      const next = u.reset?.includes(FIELD) ? false : u.changes?.[FIELD] === true;
      if (!write(next)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      return document_();
    },
    subscribe: (l) => {
      listeners.add(l);
      const storage = (e: StorageEvent) => {
        if (e.key === null || e.key === SIDEBAR_KEEP_PLACE_KEY) l();
      };
      window.addEventListener("storage", storage);
      return () => {
        listeners.delete(l);
        window.removeEventListener("storage", storage);
      };
    },
  };
}
