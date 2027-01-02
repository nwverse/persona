import { useMemo } from "react";
import { t } from "../../i18n";
import { conversationRoute } from "../../lib/conversation-page";
import { goingBack, takeBack, type FrontLaneAnswer, type FrontLaneLead } from "../../lib/front-lane";
import { plainMarkdown } from "../../lib/plain-markdown";
import { outboxKey } from "../../lib/outbox";
import { href, onLinkClick } from "../../lib/router";
import { useStore } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { NARROW_QUERY, useMedia } from "../../ui/overlay";
import { Icon } from "../../ui/icons";
import { FRONT_LANE_RECEIPT_BACK, FRONT_LANE_RECEIPT_LEAD, projectFrontLaneReceipt } from "./front-lane-receipt-placements";

function leadStatus({ state, waits }: FrontLaneLead): string | undefined {
  switch (state) {
    case "waiting":
      return t(waits === "busy" ? "assistant-tasks.front_lane_busy" : waits === "offline" ? "assistant-tasks.front_lane_offline" : "assistant-tasks.front_lane_waiting");
    case "handed": return t("assistant-tasks.front_lane_handed");
    case "answered": return t("assistant-tasks.front_lane_lead_answered");
    case "refused": return t("assistant-tasks.front_lane_refused");
    default: return undefined;
  }
}

/** What the owner wrote while Persona was working, and the answer it got beside that work, or the lead that has it
 *  (#52083). conversation is the chat it was written in. */
export function FrontLaneLine({ conversation, ...message }: FrontLaneAnswer & { conversation: string }) {
  const { said, answer, lead } = message;
  const assistant = useStore((s) => s.assistant), sessions = useStore((s) => s.sessions);
  const placements = usePublicUIPlacements(), narrow = useMedia(NARROW_QUERY);
  const shown = useMemo(() => projectFrontLaneReceipt(placements, narrow ? "compact" : "regular"), [placements, narrow]);
  const machineOf = (sid: string) => Object.entries(sessions).find(([, rows]) => rows.some((r) => r.session_id === sid))?.[0] ?? assistant?.machine_id;
  const mid = machineOf(conversation), leadMid = lead && machineOf(lead.id);
  // Its own bubble has the words from the press on, also while it failed and waits for Retry: here they would show twice.
  const going = useStore((s) => Boolean(lead && mid && goingBack(s.outbox[outboxKey(mid, conversation)], message.client_msg_id)));
  const status = lead && leadStatus(lead), route = lead && leadMid && conversationRoute(leadMid, lead.id, sessions, assistant);
  if (lead?.state === "returned") { // the message itself is further down, as the main chat got it
    return <p data-testid="front-lane-lead" className="text-label text-ink-3">{t("assistant-tasks.front_lane_returned", { lead: lead.title })}</p>;
  }
  return (
    <div data-testid={lead ? "front-lane-lead" : "front-lane-answer"} className="flex flex-col gap-3">
      {!going && <div className="flex justify-end pl-10">
        <div className="whitespace-pre-wrap rounded-card bg-user-bubble px-4 py-2.5 [overflow-wrap:anywhere]">{said}</div>
      </div>}
      {lead ? (
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-label text-ink-2" aria-live="polite">
          <span className="inline-flex min-w-0 items-center gap-1">
            <Icon name="forward" size={12} className="shrink-0 text-ink-3" />
            <span className="min-w-0 [overflow-wrap:anywhere]">
              {t("assistant-tasks.front_lane_handed_to")}{" "}
              {shown.leadChat && route
                ? <a href={href(route)} data-ui-placement={FRONT_LANE_RECEIPT_LEAD} onClick={(e) => onLinkClick(e, route)} className="font-medium text-accent hover:underline">{lead.title}</a>
                : <b className="font-medium">{lead.title}</b>}
              {status && <> · {status}</>}
            </span>
          </span>
          {shown.takeBack && lead.state === "waiting" && mid && (
            <button type="button" data-ui-placement={FRONT_LANE_RECEIPT_BACK} disabled={going} className="touch-hit font-medium text-accent hover:underline disabled:text-ink-3 disabled:no-underline"
              onClick={() => void takeBack(mid, conversation, message)}>
              {t("assistant-tasks.front_lane_take_back")}
            </button>
          )}
        </div>
      ) : (
        <div className="flex flex-col gap-1">
          <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{plainMarkdown(answer)}</p>
          <span className="inline-flex items-center gap-1 text-label text-ink-3">
            <Icon name="clock" size={11} />
            {t("assistant-tasks.front_lane_answered")}
          </span>
        </div>
      )}
    </div>
  );
}
