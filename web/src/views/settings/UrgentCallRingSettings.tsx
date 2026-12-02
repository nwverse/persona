// Settings › Notifications › Urgent calls (#20818): whether an urgent call rings the computers too, besides the phones
// (the manager's assistant.urgent_call.ring_computers, on by default; docs/assistant/urgent-call.md "Who rings"). Shown
// only where the hub has it: an older hub (no ring_computers), a device that may not change it, or a manager without
// urgent calls shows nothing. The PUT sends the settings back as read with the switch changed.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { api } from "../../lib/api";
import { Group, Row, Switch } from "./SettingsParts";

type UrgentSettings = Record<string, unknown> & { ring_computers?: boolean };

export function UrgentCallRingSettings() {
  const [set, setSet] = useState<UrgentSettings | null>(null);
  const [saving, setSaving] = useState(false);
  useEffect(() => {
    let live = true;
    api<{ settings?: UrgentSettings; can_write?: boolean }>("/assistant/urgent-call").then(
      (r) => live && r.can_write !== false && typeof r.settings?.ring_computers === "boolean" && setSet(r.settings),
      () => {},
    );
    return () => {
      live = false;
    };
  }, []);
  if (!set) return null;
  const change = async (on: boolean) => {
    setSaving(true);
    try {
      const r = await api<{ settings?: UrgentSettings }>("/assistant/urgent-call", { method: "PUT", json: { ...set, ring_computers: on } });
      if (r.settings) setSet(r.settings);
    } catch {
      // the switch shows what is saved
    } finally {
      setSaving(false);
    }
  };
  return (
    <Group title={t("settings-notifications.urgent_title")} anchor="urgent">
      <Row icon="call" anchor="notify-urgent-computers" label={t("settings-notifications.urgent_computers")}>
        <Switch on={set.ring_computers === true} onChange={(on) => void change(on)} disabled={saving} label={t("settings-notifications.urgent_computers")} />
      </Row>
    </Group>
  );
}
