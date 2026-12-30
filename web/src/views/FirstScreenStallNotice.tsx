import { t } from "../i18n";
import type { FirstScreenPhase } from "../lib/first-screen-watchdog-engine";
import { Button } from "../ui/atoms";

/** Conditional recovery row above the page, rendered by Shell without replacing or remounting its content. */
export function FirstScreenStallNotice({ phase, onRetry }: { phase: FirstScreenPhase; onRetry: () => void }) {
  return (
    <div
      role="status"
      data-first-screen-stall=""
      data-phase={phase}
      className="flex shrink-0 items-center justify-between gap-3 border-b border-line bg-inset px-3 py-2 text-xs text-ink-2"
    >
      <span className="min-w-0">{t("app.first_screen_stall_detail")}</span>
      <Button
        tone="secondary"
        size="sm"
        icon="retry"
        onClick={onRetry}
        data-ui-placement="core/shell.navigation-and-connection"
        className="shrink-0"
      >
        {t("app.retry")}
      </Button>
    </div>
  );
}
