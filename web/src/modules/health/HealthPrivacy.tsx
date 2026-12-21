// Where Health's data comes from and how it is kept: the dashboard's "Data sources and privacy" fold and the home's
// (#36574) show the same words.
import { t } from "../../i18n";
import "./health-workspace.css";

export function HealthPrivacyDetails() {
  return (
    <div className="health-privacy">
      <dl>
        <dt>{t("health.source_phone")}</dt><dd>{t("health.source_phone_body")}</dd>
        <dt>{t("health.source_write")}</dt><dd>{t("health.source_write_body")}</dd>
        <dt>{t("health.source_upload")}</dt><dd>{t("health.source_upload_body")}</dd>
      </dl>
      <ul>
        <li>{t("health.privacy_separate")}</li>
        <li>{t("health.privacy_memory")}</li>
        <li>{t("health.privacy_where")}</li>
        <li>{t("health.privacy_doctor")}</li>
      </ul>
    </div>
  );
}
