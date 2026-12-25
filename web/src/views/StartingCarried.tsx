// What the first message of an Agent being started carries in front of its words (StartingAgent.tsx), as text: whom each
// forward is from and its first lines, the other contexts by name. Nothing here to press; the chat it is about to open
// draws them as its cards.
import { forwardHeading, forwardSummary } from "../lib/forward";
import { forwardGroupHeading, forwardLine, forwardRuns } from "../lib/forward-group";
import type { Context } from "../lib/turns";
import { t } from "../i18n";
import { contextSummary } from "./chat/ContextGroup";

/** The messages of a group with a line each; the rest are counted, as over a box (chat/ForwardGroup.tsx). */
const GROUP_LINES = 3;

export function StartingCarried({ blocks }: { blocks: Context[] }) {
  const others = blocks.filter((c) => c.kind !== "forward");
  return (
    <div className="flex min-w-0 flex-col gap-1.5 text-ink-2" data-starting-carried>
      {others.length > 0 && <Carried heading={contextSummary(others)} />}
      {forwardRuns(blocks).map((run) => {
        const group = run.map((i) => blocks[i]);
        return group.length > 1
          ? <Carried key={run[0]} heading={forwardGroupHeading(group)} lines={group.slice(0, GROUP_LINES).map(forwardLine)} more={group.length - GROUP_LINES} />
          : <Carried key={run[0]} heading={forwardHeading(group[0].attrs)} text={forwardSummary(group[0].text)} />;
      })}
    </div>
  );
}

function Carried({ heading, text, lines, more = 0 }: { heading: string; text?: string; lines?: string[]; more?: number }) {
  return (
    <div className="min-w-0">
      <p className="truncate text-xs font-medium text-ink-3">{heading}</p>
      {text && <p className="line-clamp-4 text-meta whitespace-pre-line">{text}</p>}
      {lines?.map((line, i) => <p key={i} className="truncate text-meta">{line}</p>)}
      {more > 0 && <p className="text-xs text-ink-3">{t("chat-forwardto.more", { count: more })}</p>}
    </div>
  );
}
