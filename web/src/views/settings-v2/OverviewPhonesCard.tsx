// Settings › Appearance › Overview: whether the user's phones draw Overview as arranged on the web (lib/overview-phone.ts,
// docs/web/web.md "Overview's extension cards"). Off until chosen, so nothing on a phone changes by itself.
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { useOverviewPhone } from "../../lib/overview-phone";
import { toast } from "../../ui/atoms";
import { Group, Row, Switch } from "../settings/SettingsParts";

/** Nothing until the default manager says what it keeps, or from one that can't keep it. */
export function OverviewPhonesCard() {
  const { on, set } = useOverviewPhone();
  if (on === null) return null;
  const change = (next: boolean) => void set(next).catch((e: unknown) => toast(t("settings-v2.overview_phones_failed", { error: errorText(e) }), "error"));
  return (
    <Group title={t("sidebar.nav_home")} anchor="overview-phones">
      <Row label={t("settings-v2.overview_phones")} hint={t("settings-v2.overview_phones_hint")} wrapLabel wrapHint>
        <Switch on={on} onChange={change} label={t("settings-v2.overview_phones")} />
      </Row>
    </Group>
  );
}
