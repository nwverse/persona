// Settings › Labs › Direction question outline (#38708). Off, Overview, conversations, direction pages and the message
// bar look as they did before the outline, and nothing about it is read from the hub. The manager stores the choice for
// all of its devices, including the iPhone app (#45454); an older manager without the field keeps it in this browser.
import { t } from "../i18n";
import { CONFIGURATION_VERSION, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { uiLabFormSource } from "./ui-lab-source";

export const DIRECTION_OUTLINE_ID = "direction-outline";
const FIELD = "direction_outline";

function document_(enabled: boolean, revision: string, shared: boolean): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: DIRECTION_OUTLINE_ID,
    revision,
    title: t("settings-labs.area_direction_outline"),
    groups: [{ id: "direction-outline", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.direction_outline_title"), description: t("settings-labs.direction_outline_hint"),
      details: [
        { title: t("settings-labs.scope"), description: shared ? t("settings-labs.direction_outline_scope_shared") : t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t(shared ? "settings-labs.direction_outline_activation_shared" : "settings-labs.direction_outline_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.direction_outline_rollback") },
      ],
    }] }],
    values: { [FIELD]: enabled },
  };
}

export function directionOutlineLabsSource(manager?: string): ConfigurationSource {
  return uiLabFormSource(manager, "direction_outline", FIELD, document_);
}
