// Over the answers of a question card on a bot's chat that is closed (#50239): that the answer goes to the bot's Home Chat
// and not to this one. Only on the chat's own page, whose row is kept current; the way there is in the bar under the
// header (SessionRelationBar.tsx). Only words: what is picked, typed and sent stays as it is.
import { useContext } from "react";
import { t } from "../../i18n";
import { useAgentRows } from "../../lib/agents";
import { answerHome } from "../../lib/bot-home";
import { getSession, useStore } from "../../lib/store";
import type { Interaction } from "../../lib/types";
import { ApprovalHostChat } from "./chat-context";

export function BotAnswerPlace({ ix }: { ix: Interaction }) {
  const page = useContext(ApprovalHostChat);
  const session = useStore(() => (page?.mid === ix.machine_id && page.sid === ix.session_id ? getSession(ix.machine_id, ix.session_id) : undefined));
  const machine = useStore((s) => s.machines.find((m) => m.id === ix.machine_id));
  const home = useAgentRows((rows) => session && answerHome(session, rows, machine));
  if (!home) return null;
  return <p role="status" data-bot-answer-place className="mb-2 text-label leading-snug break-words text-ink-2">{t("bot-chats.answers_home", { bot: ix.bot?.name || t("lib-agents.bot") })}</p>;
}
