// Settings › Labs › "Subagent switcher bar" (#33014, docs/web/web.md "Labs"): a browser-local trial, off by default.
// On, Agent sessions that have subagents show a compact one-line tab strip at the top of the conversation to switch
// between the main session and any subagent side panel; off, the chat header stays unchanged and the bar chunk is not
// loaded. The chat reads the switch in lib/labs.ts, this module (the Labs page's) writes it: a test holds the keys equal.
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";

export const SUBAGENT_SWITCHER_LAB_KEY = "persona.labs.subagent_switcher";
export const SUBAGENT_SWITCHER_LABS_ID = "subagent-switcher";
const FIELD = "enabled";

function enabled(): boolean {
  try {
    return localStorage.getItem(SUBAGENT_SWITCHER_LAB_KEY) === "1";
  } catch {
    return false;
  }
}

/** Turns the trial on or off; false when the browser refused to keep it. */
export function writeSubagentSwitcherLab(on: boolean): boolean {
  const raw = on ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(SUBAGENT_SWITCHER_LAB_KEY);
    else localStorage.setItem(SUBAGENT_SWITCHER_LAB_KEY, raw);
    if (localStorage.getItem(SUBAGENT_SWITCHER_LAB_KEY) !== raw) return false;
  } catch {
    return false;
  }
  window.dispatchEvent(new StorageEvent("storage", { key: SUBAGENT_SWITCHER_LAB_KEY }));
  return true;
}

function subscribe(l: () => void): () => void {
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === SUBAGENT_SWITCHER_LAB_KEY) l();
  };
  window.addEventListener("storage", storage);
  return () => window.removeEventListener("storage", storage);
}

function document_(): ConfigurationDocument {
  const on = enabled();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: SUBAGENT_SWITCHER_LABS_ID,
    revision: String(on),
    title: t("settings-labs.area_subagents"),
    groups: [{ id: SUBAGENT_SWITCHER_LABS_ID, title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.subagent_switcher_title"), description: t("settings-labs.subagent_switcher_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.subagent_switcher_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.subagent_switcher_rollback") },
      ],
    }] }],
    values: { [FIELD]: on },
  };
}

export function subagentSwitcherLabsSource(): ConfigurationSource {
  return {
    key: `labs:${SUBAGENT_SWITCHER_LABS_ID}`,
    read: async () => document_(),
    update: async (update) => {
      const refused = checkUpdate(document_(), update);
      if (refused) throw refused;
      const on = update.reset?.includes(FIELD) ? false : update.changes?.[FIELD] === true;
      if (!writeSubagentSwitcherLab(on)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      return document_();
    },
    subscribe,
  };
}
