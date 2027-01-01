// Settings › Labs › Remote control: the switch for lib/remote-navigation.ts, drawn by the generic configuration form.
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource, type ConfigurationUpdate } from "./configuration/contract";
import { remoteNavigationLab, subscribeRemoteNavigationLab, writeRemoteNavigationLab } from "./remote-navigation";

export const REMOTE_NAVIGATION_ID = "remote-navigation";
const FIELD = "remote_navigation";

function document_(): ConfigurationDocument {
  const enabled = remoteNavigationLab();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: REMOTE_NAVIGATION_ID,
    revision: String(enabled),
    title: t("settings-labs.area_remote"),
    groups: [{ id: "remote", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.remote_navigation_title"), description: t("settings-labs.remote_navigation_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.remote_navigation_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.remote_navigation_rollback") },
      ],
    }] }],
    values: { [FIELD]: enabled },
  };
}

export function remoteNavigationLabsSource(): ConfigurationSource {
  return {
    key: `labs:${REMOTE_NAVIGATION_ID}`,
    read: async () => document_(),
    update: async (u: ConfigurationUpdate) => {
      const refused = checkUpdate(document_(), u);
      if (refused) throw refused;
      const next = u.reset?.includes(FIELD) ? null : u.changes?.[FIELD] === true;
      if (!writeRemoteNavigationLab(next)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      return document_();
    },
    subscribe: subscribeRemoteNavigationLab,
  };
}
