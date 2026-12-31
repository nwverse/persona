// Claude Code's ultracode mark on model pills, Agent rows and to-dos. The plan card's chip is in UltracodeChip.tsx.
// New Agent and model-panel controls are in UltracodeControls.tsx. The rules and requests are in lib/ultracode.ts.
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

/** The workflow mark (the same icon as a workflow's progress line) in the AI colour. It fades in with the state
 *  transition (at once with reduced motion) and has no motion of its own. `label`: read out and shown on hover. */
export function UltraMark({ size = 11, label = t("ultracode.on"), title = t("ultracode.icon_title"), className }: { size?: number; label?: string; title?: string; className?: string }) {
  return (
    <span role="img" aria-label={label} title={title} data-ultracode-mark className={cx("inline-flex shrink-0 items-center text-ai", className)} style={{ animation: "fade-in 200ms ease-out both" }}>
      <Icon name="layers" size={size} stroke={2.2} />
    </span>
  );
}
