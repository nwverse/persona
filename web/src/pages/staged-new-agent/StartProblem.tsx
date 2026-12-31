// Why this start can't be sent as it is, said once and right under the send button (#42211): the reason, the way out that
// keeps the model (another computer that runs it), and the rest behind a button.
import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { AnchoredPopover } from "./AnchoredPopover";

export interface StartProblemProps {
  code: string;
  reason: string;
  /** The computer that runs this start, by name; "" for none. */
  moveTo: string;
  onMove: () => void;
  /** What else could run here, in words. */
  ways: string[];
  onWay: (index: number) => void;
}

export function StartProblem({ code, reason, moveTo, onMove, ways, onWay }: StartProblemProps) {
  const trigger = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  useEffect(() => { if (!ways.length) setOpen(false); }, [ways.length]);
  return (
    <div data-testid="new-agent-problem" className="flex flex-wrap items-center gap-x-2 gap-y-1.5 rounded-control bg-orange-tint px-3 py-1.5 text-label text-orange">
      <Icon name="warning" size={13} className="shrink-0" />
      <span id="new-agent-start-reason" data-testid="new-agent-start-reason" data-blocker-code={code} role="alert" className="min-w-0 flex-1 basis-40 leading-snug [overflow-wrap:anywhere]">
        {t("newagent.cannot_send", { reason })}
      </span>
      {(ways.length > 0 || moveTo) && (
        <span className="ml-auto flex shrink-0 items-center gap-1.5">
          {ways.length > 0 && (
            <button
              ref={trigger}
              type="button"
              data-testid="new-agent-other-ways"
              aria-haspopup="dialog"
              aria-expanded={open}
              onClick={() => setOpen((o) => !o)}
              className="touch-hit inline-flex h-7 items-center gap-1 rounded-lg px-1.5 font-medium whitespace-nowrap hover:underline"
            >
              {t("newagent.other_ways")}
              <Icon name="chevron" size={12} stroke={2.2} className="shrink-0" />
            </button>
          )}
          {moveTo && (
            <Button size="sm" tone="secondary" testId="new-agent-machine-rec-switch" onClick={onMove}>
              {t("newagent.machine_rec_switch", { name: moveTo })}
            </Button>
          )}
        </span>
      )}
      <AnchoredPopover open={open} anchor={trigger.current} onClose={() => setOpen(false)} label={t("newagent.other_ways")} width={260} side="bottom" align="right" testId="new-agent-ways" className="p-1.5">
        <div className="px-2 pt-0.5 pb-1 text-submeta font-medium text-ink-3">{t("execution.alternatives")}</div>
        {ways.map((way, i) => (
          <button
            key={`${i} ${way}`}
            type="button"
            data-testid={`new-agent-way-${i}`}
            onClick={() => { setOpen(false); onWay(i); }}
            className="touch-hit flex w-full items-center rounded-control px-2 py-1.5 text-left text-meta text-ink [overflow-wrap:anywhere] hover:bg-hover"
          >
            {way}
          </button>
        ))}
      </AnchoredPopover>
    </div>
  );
}
