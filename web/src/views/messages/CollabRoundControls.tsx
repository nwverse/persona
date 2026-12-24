// What the owner may do when everyone at a roundtable has spoken: open another round, ask the chair what it suggests, or
// ask for the closing summary. The chair only suggests; the server decides whether another round is still possible.
import type { CollabNextRound } from "../../lib/collab";
import { t } from "../../i18n";
import { Button } from "../../ui/atoms";

export interface CollabRoundControlsProps {
  /** Absent on a server that only offers the summary. */
  next?: CollabNextRound;
  busy: string;
  onNextRound: () => void;
  onAdvice: () => void;
  onSummary: () => void;
}

export function CollabRoundControls({ next, busy, onNextRound, onAdvice, onSummary }: CollabRoundControlsProps) {
  const prompt = !next ? t("messages.collab_summary_prompt")
    : next.available ? t("messages.collab_round_prompt")
      : next.limit === "no_new_evidence" ? t("messages.collab_round_no_evidence") : t("messages.collab_round_limit");
  return (
    <div data-testid="collab-round-controls" className="flex flex-wrap items-center gap-2">
      <span className="text-submeta text-ink-2">{prompt}</span>
      {next?.available && (
        <>
          {/* opens another roundtable round, the owner's decision */}
          <Button tone="secondary" busy={busy === "next-round"} disabled={!!busy} onClick={onNextRound}>
            {t("messages.collab_next_round")}
          </Button>
          {/* asks the chair for a suggestion; its message still needs the owner's approval */}
          <Button tone="secondary" busy={busy === "advice"} disabled={!!busy} onClick={onAdvice}>
            {t("messages.collab_advice")}
          </Button>
        </>
      )}
      {/* asks the chair for the closing summary; its message still needs the owner's approval */}
      <Button tone="primary" busy={busy === "summary"} disabled={!!busy} onClick={onSummary}>
        {t("messages.collab_summary")}
      </Button>
    </div>
  );
}
