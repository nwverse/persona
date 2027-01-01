import { t } from "../../i18n";
import type { FrontLaneAnswer } from "../../lib/front-lane";
import { plainMarkdown } from "../../lib/plain-markdown";
import { Icon } from "../../ui/icons";

/** What the owner wrote while Persona was working, and the answer it got beside that work (#52083). */
export function FrontLaneLine({ said, answer }: FrontLaneAnswer) {
  return (
    <div data-testid="front-lane-answer" className="flex flex-col gap-3">
      <div className="flex justify-end pl-10">
        <div className="whitespace-pre-wrap rounded-[18px] bg-user-bubble px-4 py-2.5 [overflow-wrap:anywhere]">{said}</div>
      </div>
      <div className="flex flex-col gap-1">
        <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{plainMarkdown(answer)}</p>
        <span className="inline-flex items-center gap-1 text-label text-ink-3">
          <Icon name="clock" size={11} />
          {t("assistant-tasks.front_lane_answered")}
        </span>
      </div>
    </div>
  );
}
