import { t } from "../i18n";
import { CONFIGURATION_VERSION, type ConfigurationDocument } from "./configuration/contract";
import { uiLabSource } from "./ui-lab-source";
import { sidebarMainTasksPreference } from "./labs";

export const SIDEBAR_MAIN_TASKS_ID = "sidebar-main-tasks";
const FIELD = "main_tasks";

function document_(on: boolean, revision: string, shared: boolean): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: SIDEBAR_MAIN_TASKS_ID,
    revision,
    title: t("settings-labs.area_sidebar"),
    groups: [{ id: "sidebar", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.sidebar_main_tasks_title"), description: t("settings-labs.sidebar_main_tasks_hint"),
      details: [
        { title: t("settings-labs.scope"), description: shared ? t("settings-labs.scope_shared_web") : t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.sidebar_main_tasks_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.sidebar_main_tasks_rollback") },
      ],
    }] }],
    values: { [FIELD]: on },
  };
}

export function sidebarMainTasksLabsSource(manager?: string) {
  return uiLabSource(manager, "sidebar_main_tasks", FIELD, sidebarMainTasksPreference, document_);
}
