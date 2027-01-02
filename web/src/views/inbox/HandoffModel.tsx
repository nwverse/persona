// The model, preset and computer an Inbox hand-off's new chat starts on, beside its destination in the bar
// (InboxHandOff.tsx) and in Hand to AI (InboxDialogs.tsx). An optional entry, hidden until Interface layout shows it.
import { useMemo } from "react";
import { t } from "../../i18n";
import type { HandOffStart } from "../../lib/inbox-handoff";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import { NewAgentModel } from "../NewAgentModel";
import { HANDOFF_COMPUTER_SELECT, useHandoffModel } from "./handoff-model";
import { INBOX_HANDOFF_MODEL, projectInboxDetailToolbar } from "./inbox-detail-toolbar-placements";

export function HandoffModel(props: {
  manager: string | undefined;
  value: HandOffStart | undefined;
  onChange: (start: HandOffStart | undefined) => void;
}) {
  const placements = usePublicUIPlacements();
  const phone = useMedia(PHONE);
  const detailPlacement = useMemo(() => projectInboxDetailToolbar(placements, phone ? "compact" : "regular"), [placements, phone]);
  const { model, computers, computer, chooseComputer, defaultKnown } = useHandoffModel(props);
  return (
    <span data-handoff-model className="inline-flex min-w-0 max-w-full items-center gap-1.5">
      {detailPlacement.showHandoffModel && computers.length > 0 && (
        // the computer the new chat runs on (core/inbox.handoff-model)
        <select data-ui-placement={INBOX_HANDOFF_MODEL} data-testid="handoff-computer" aria-label={t("chat-modelpanel.switch_computer")}
          value={computer} onChange={(e) => chooseComputer(e.target.value)} className={HANDOFF_COMPUTER_SELECT}>
          {!defaultKnown && <option value="">{t("inbox-quick.default_computer")}</option>}
          {computers.map((m) => <option key={m.id} value={m.id} disabled={!m.online}>{m.name || m.id}</option>)}
        </select>
      )}
      {detailPlacement.showHandoffModel && model && (
        // the model or preset the new chat runs on (core/inbox.handoff-model)
        <NewAgentModel data-ui-placement={INBOX_HANDOFF_MODEL} {...model} />
      )}
    </span>
  );
}
