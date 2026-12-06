import { t } from "../i18n";
import { checkUpdate, ConfigurationError, type ConfigurationDocument, type ConfigurationSource, type ConfigurationUpdate } from "./configuration/contract";
import { localUILabEnabled, type UILabId } from "./labs-catalog";
import { MANAGER_HEADER, sameManager, shownManager } from "./manager-choice";
import type { AssistantInfo } from "./types";

type Profile = Pick<AssistantInfo, "manager" | UILabId>;

export function uiLabSource(manager: string | undefined, id: UILabId, field: string,
  preference: { writeLocal(on: boolean): boolean; subscribeLocal(changed: () => void): () => void },
  document: (enabled: boolean, revision: string, shared: boolean) => ConfigurationDocument) {
  const headers = manager ? { [MANAGER_HEADER]: manager } : undefined;
  const rawValue = (profile: Profile) => {
    if (!sameManager(profile.manager, manager)) throw new ConfigurationError("configuration_unavailable");
    return profile[id];
  };
  const form = (raw: boolean | null | undefined) => {
    const shared = raw !== undefined;
    const enabled = raw ?? localUILabEnabled(id);
    const revision = shared ? `hub:${raw}` : String(enabled);
    return document(enabled, revision, shared);
  };
  const read = async (signal?: AbortSignal) => {
    if (!manager) return form(undefined);
    const { api } = await import("./api");
    return form(rawValue(await api<Profile>("/assistant", { headers, signal })));
  };
  return {
    key: `labs:${id}${manager ? `:${manager}` : ""}`,
    read,
    async update(update: ConfigurationUpdate, signal?: AbortSignal) {
      const shared = update.revision.startsWith("hub:");
      const expected = update.revision === "hub:null" ? null : update.revision === "hub:true";
      const refused = checkUpdate(form(shared ? expected : undefined), update);
      if (refused) throw refused;
      const next = update.reset?.includes(field) ? false : update.changes?.[field] === true;
      if (!shared) {
        // The hub may have upgraded since the form was opened.
        if (manager && (await read(signal)).revision !== update.revision) throw new ConfigurationError("configuration_conflict");
        if (!preference.writeLocal(next)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
        return form(undefined);
      }
      if (!manager) throw new ConfigurationError("configuration_unavailable");
      const { api, ApiError } = await import("./api");
      try {
        const profile = await api<Profile>("/assistant", {
          method: "PUT", headers, signal,
          json: { [id]: next, expected_ui_labs: { [id]: expected } },
        });
        const value = rawValue(profile);
        if (value !== next) throw new ConfigurationError("configuration_unavailable");
        const { getState, patchAssistant } = await import("./store");
        if (!signal?.aborted && sameManager(manager, shownManager()) && sameManager(getState().assistant?.manager, manager)) {
          patchAssistant({ [id]: value });
        }
        return form(value);
      } catch (error) {
        if (error instanceof ApiError) throw ConfigurationError.fromBody(error.body, error.status);
        throw error;
      }
    },
    subscribe(changed) {
      const stopLocal = preference.subscribeLocal(changed);
      if (!manager) return stopLocal;
      let stopped = false;
      let stopHub: (() => void) | undefined;
      void import("./store").then(({ onHubEvent }) => {
        if (!stopped) stopHub = onHubEvent("assistant_settings", (event) => {
          if (event.manager === manager) changed();
        });
      });
      return () => { stopped = true; stopLocal(); stopHub?.(); };
    },
  } satisfies ConfigurationSource;
}
