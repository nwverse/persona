import { Suspense } from "react";
import { t } from "../../i18n";
import { lazyPage } from "../../lib/lazy-page";
import { Group, Row, Switch } from "./SettingsParts";

// Sources can open directly. Load the scoped settings code only when the forwarding control is mounted.
const InboxForwardController = lazyPage(() => import("./integrations/InboxForwardController").then((m) => m.InboxForwardController));

export function InboxForwardSetting({ manager, noTopMargin = false }: { manager?: string; noTopMargin?: boolean }) {
  return (
    <Suspense fallback={null}>
      <InboxForwardController manager={manager} render={(enabled, busy, toggle) => forwardingSwitch(enabled, busy, toggle, noTopMargin)} />
    </Suspense>
  );
}

const forwardingSwitch = (enabled: boolean, busy: boolean, toggle: (next: boolean) => void, noTopMargin = false) => (
  <div className={noTopMargin ? undefined : "mt-4"}>
    <Group anchor="inbox-todo-forward">
      <Row label={t("settings-assistantsettings.inbox_todo_forward")} hint={t("settings-assistantsettings.inbox_todo_forward_hint")} wrapHint>
        <Switch on={enabled} onChange={toggle} disabled={busy} label={t("settings-assistantsettings.inbox_todo_forward")} />
      </Row>
    </Group>
  </div>
);
