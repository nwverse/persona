import { useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { changeUsage, refreshUsage, subscribeUsage, usageSnapshot } from "../../lib/ui-placement-usage";
import type { UIPlacementUsagePolicy } from "../../lib/ui-placement-usage-wire";
import { Button } from "../../ui/atoms";
import { Row, RowConfirm, RowFailed, Switch } from "../settings/SettingsParts";

export function PlacementUsageRows() {
  const sources = useSyncExternalStore(subscribeUsage, usageSnapshot);
  return sources.map(({ owner, policy, saving, failed }) => {
    const key = JSON.stringify([owner.kind, owner.hub_scope, owner.manager_id]);
    const label = owner.kind === "hub_public"
      ? t("settings-v2.usage_shared")
      : t("settings-v2.usage_private");
    if (failed) return (
      <RowFailed key={key} text={label + " · " + t("settings-v2.usage_failed")} retry={t("settings-v2.usage_retry")} onRetry={refreshUsage} />
    );
    return policy ? <UsageControls key={key} policy={policy} saving={saving} label={label} /> : null;
  });
}

function UsageControls({ policy, saving, label }: { policy: UIPlacementUsagePolicy; saving: boolean; label: string }) {
  const [confirm, setConfirm] = useState<number>();
  const [cleared, setCleared] = useState<number>();
  const open = confirm === policy.generation;
  async function clear() {
    if (!open) return;
    setConfirm(undefined);
    if (await changeUsage(policy, "clear")) setCleared(policy.generation + 1);
  }
  return (
    <Row label={label} hint={t("settings-v2.usage_hint")} wrapHint stackOnNarrow>
      {cleared === policy.generation && <span role="status">{t("settings-v2.usage_cleared")}</span>}
      <RowConfirm
        open={open}
        trigger={<Button tone="quiet" disabled={saving} onClick={() => setConfirm(policy.generation)}>{t("settings-v2.usage_clear")}</Button>}
        confirm={t("settings-v2.usage_confirm")}
        busy={saving}
        onCancel={() => setConfirm(undefined)}
        onConfirm={() => void clear()}
      />
      <Switch label={label} on={policy.enabled} disabled={saving || open} onChange={(on) => void changeUsage(policy, on)} />
    </Row>
  );
}
