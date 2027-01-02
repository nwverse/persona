import { t } from "../i18n";
import { CONFIGURATION_VERSION, type ConfigurationDocument } from "./configuration/contract";
import { uiLabFormSource } from "./ui-lab-source";

const ID = "front-lane-shadow";
const FIELD = "front_lane_shadow";

function document_(enabled: boolean, revision: string, shared: boolean): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: ID,
    revision,
    title: t("settings-labs.work_area"),
    groups: [{
      id: ID,
      title: t("settings-labs.trial"),
      fields: [{
        id: FIELD,
        kind: "toggle",
        default: false,
        title: t("settings-labs.front_lane_shadow_title"),
        description: t("settings-labs.front_lane_shadow_hint"),
        details: [
          { title: t("settings-labs.scope"), description: shared ? t("settings-labs.scope_shared_web") : t("settings-labs.scope_browser") },
          { title: t("settings-labs.activation"), description: t("settings-labs.front_lane_shadow_activation") },
          { title: t("settings-labs.rollback"), description: t("settings-labs.front_lane_shadow_rollback") },
        ],
      }],
    }],
    values: { [FIELD]: enabled },
  };
}

export function frontLaneShadowLabsSource(manager?: string) {
  return uiLabFormSource(manager, "front_lane_shadow", FIELD, document_);
}
