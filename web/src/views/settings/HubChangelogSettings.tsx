import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { Button, Spinner, toast } from "../../ui/atoms";
import {
  loadAutoPopupPreference, saveAutoPopupPreference, useAutoPopupPreference,
} from "./hub-changelog";
import { openLatestWhatsNew } from "./open-whats-new";
import { Row, Switch } from "./SettingsParts";

export function WhatsNewButton() {
  const [opening, setOpening] = useState(false);
  const show = async () => {
    setOpening(true);
    try {
      await openLatestWhatsNew();
    } catch {
      toast(t("whats-new.load_failed"), "error");
    } finally {
      setOpening(false);
    }
  };
  return <Button className="font-sans pointer-coarse:min-h-11" busy={opening}
    onClick={() => { void show(); }}>{t("whats-new.open")}</Button>;
}

export type ChangelogLoadState = "loading" | "unavailable" | "failed" | "ready";

export function HubChangelogPreference({
  onStateChange,
  onSaveError,
}: {
  onStateChange?: (state: ChangelogLoadState) => void;
  onSaveError?: (error: string) => void;
} = {}) {
  const preference = useAutoPopupPreference();
  const [loadState, setLoadState] = useState<ChangelogLoadState>("loading");
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    const updateState = (next: ChangelogLoadState) => {
      setLoadState(next);
      onStateChange?.(next);
    };
    void loadAutoPopupPreference(controller.signal).then(
      () => {
        if (!controller.signal.aborted) {
          onSaveError?.("");
          updateState("ready");
        }
      },
      (e: unknown) => {
        if (!controller.signal.aborted) updateState(e instanceof ApiError && e.status === 404 ? "unavailable" : "failed");
      },
    );
    return () => controller.abort();
  }, [attempt, onSaveError, onStateChange]);
  const save = async (enabled: boolean) => {
    try {
      onSaveError?.("");
      await saveAutoPopupPreference(enabled);
    } catch {
      const message = t("whats-new.save_failed");
      onSaveError?.(message);
      toast(message, "error");
    }
  };
  if (loadState === "unavailable") return null;
  const label = t("whats-new.auto_popup");
  return (
    <Row label={label} wrapLabel anchor="changelog-auto-popup">
      {preference.enabled !== undefined
        ? <Switch label={label} on={preference.enabled} disabled={preference.saving} onChange={(on) => { void save(on); }} />
        : loadState === "loading"
          ? <Spinner />
          : <Button onClick={() => { setLoadState("loading"); onStateChange?.("loading"); setAttempt((n) => n + 1); }}>{t("whats-new.retry")}</Button>}
    </Row>
  );
}
