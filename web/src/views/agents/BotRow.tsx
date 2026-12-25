// What a bot's row says (#41197), the same in the sidebar and on the page /a: its avatar, its name, one line of what
// matters now (lib/agent-bot.ts botLine), and at the end what waits for the user, else when it was last active. The list
// around it brings the link, the highlight, the pin and the menu.
import { t } from "../../i18n";
import { type BotState, botLine } from "../../lib/agent-bot";
import type { AgentSession } from "../../lib/agents";
import type { StatusMarkState } from "../../lib/types";
import { cx } from "../../ui/atoms";
import type { CodingAgentAvatarRing } from "../../ui/CodingAgentAvatar";
import { Icon } from "../../ui/icons";
import { SESSION_LIST_METRICS } from "../../ui/list-metrics";
import { StatusMark } from "../../ui/StatusMark";
import { When } from "../../ui/When";
import { NeedsCount } from "../SidebarSection";
import { AgentAvatar } from "./AgentAvatar";

/** The mark before the line: the agents' own for their states. At rest the words stand alone, and a paused bot has the
 *  pause sign, which no agent's state is. */
const MARK: Partial<Record<BotState, StatusMarkState>> = { needs_you: "needs_you", working: "working", unavailable: "offline" };

/** `strong`: the row is the open one. `ring`: what the row sits on. `aside`: how the row's end steps out of the way of
 *  the pin that shows over it. */
export function BotRow({ s, strong = false, ring, aside }: { s: AgentSession; strong?: boolean; ring?: CodingAgentAvatarRing; aside?: string }) {
  const { state, text } = botLine(s);
  const needs = s.bot?.needsYou ?? 0;
  const mark = MARK[state];
  const active = new Date(s.rankTimeMs);
  return (
    <>
      <AgentAvatar s={s} size={SESSION_LIST_METRICS.avatar} ring={ring} />
      <span className="flex min-w-0 flex-1 flex-col">
        <span className={cx("truncate text-meta text-ink", (strong || state === "needs_you") && "font-medium")}>{s.title || t("lib-format.untitled_session")}</span>
        {text && (
          <span data-bot-line={state} className={cx("flex h-4 min-w-0 items-center gap-1 text-submeta leading-4", state === "needs_you" ? "text-ink-2" : "text-ink-3")}>
            {mark ? <StatusMark state={mark} size="sm" label={false} /> : state === "paused" && <Icon name="pause" size={10} stroke={2.2} className="shrink-0" />}
            <span className="min-w-0 truncate">{text}</span>
          </span>
        )}
      </span>
      {needs > 0
        ? <span className={cx("shrink-0", aside)}><NeedsCount n={needs} /></span>
        : s.rankTimeMs > 0 && Number.isFinite(active.getTime()) && <When at={active.toISOString()} className={cx("shrink-0 whitespace-nowrap text-submeta text-ink-3", aside)} />}
    </>
  );
}
