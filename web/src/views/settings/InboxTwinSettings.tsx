import { useId, useState } from "react";
import { t } from "../../i18n";
import { Loading, Switch } from "../../ui/atoms";
import { INBOX_TWIN_ANCHOR, inboxTwinReadOnly, useInboxTwin } from "./inbox-twin";
import { Group, Row, RowFailed } from "./SettingsParts";
import { SettingsChapter } from "./SettingsToc";

export function InboxTwinSettings({ manager }: { manager: string }) {
  const { state, retry, save, readOnly } = useInboxTwin(manager);
  const [pending, setPending] = useState<boolean | null>(null);
  const [saveFailed, setSaveFailed] = useState(false);
  const description = useId();

  const change = async (enabled: boolean) => {
    if (state?.kind !== "ready" || !state.writable || pending !== null) return;
    setPending(enabled);
    setSaveFailed(false);
    try {
      await save(enabled);
    } catch (error) {
      if (inboxTwinReadOnly(error)) readOnly(state.enabled);
      else setSaveFailed(true);
    } finally {
      setPending(null);
    }
  };

  return (
    <SettingsChapter id={INBOX_TWIN_ANCHOR} title={t("settings-inbox-twin.chapter")}>
      <Group footer={<span id={description}>{t("settings-inbox-twin.description")}</span>}>
        <Row anchor="inbox-twin" label={t("settings-inbox-twin.title")} wrapHint stackOnNarrow
          hint={state?.kind === "ready" && !state.writable ? t("settings-inbox-twin.read_only") : undefined}>
          {!state && <Loading />}
          {state?.kind === "ready" && <Switch label={t("settings-inbox-twin.title")} describedBy={description} on={pending ?? state.enabled} onChange={change}
            disabled={pending !== null || !state.writable} />}
          {state?.kind === "legacy" && <span className="text-ink-2">{t("settings-inbox-twin.legacy")}</span>}
        </Row>
        {state?.kind === "unavailable" && <RowFailed text={t("settings-inbox-twin.load_failed")} retry={t("settings-assistantsettings.retry")} onRetry={retry} />}
        {saveFailed && <p role="alert" className="px-4 py-3 text-label text-red">{t("settings-inbox-twin.save_failed")}</p>}
      </Group>
    </SettingsChapter>
  );
}
