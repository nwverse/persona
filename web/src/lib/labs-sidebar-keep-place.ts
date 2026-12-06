import { t } from "../i18n";
import { CONFIGURATION_VERSION, type ConfigurationDocument } from "./configuration/contract";
import { uiLabSource } from "./ui-lab-source";
import { sidebarKeepPlacePreference } from "./labs";

export { SIDEBAR_KEEP_PLACE_KEY, sidebarKeepPlace } from "./labs";
export const SIDEBAR_KEEP_PLACE_ID = "sidebar-keep-place";
const FIELD = "keep_place";

function document_(enabled: boolean, revision: string, shared: boolean): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: SIDEBAR_KEEP_PLACE_ID,
    revision,
    title: t("settings-labs.area_sidebar"),
    groups: [{ id: "sidebar", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.sidebar_keep_place_title"), description: t("settings-labs.sidebar_keep_place_hint"),
      details: [
        { title: t("settings-labs.scope"), description: shared ? t("settings-labs.scope_shared_web") : t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.sidebar_keep_place_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.sidebar_keep_place_rollback") },
      ],
    }] }],
    values: { [FIELD]: enabled },
  };
}

export function sidebarKeepPlaceLabsSource(manager?: string) {
  return uiLabSource(manager, "sidebar_keep_place", FIELD, sidebarKeepPlacePreference, document_);
}
