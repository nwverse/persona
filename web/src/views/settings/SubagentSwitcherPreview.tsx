// Settings › Labs "Subagent switcher bar" (#33014): live Before / After miniature beside the switch
// (docs/design/PRINCIPLES.md, "Visual and layout switches"). Drawn purely with Persona design tokens,
// no image asset, no motion so reduced motion needs nothing of its own.
import type { ReactNode } from "react";
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";

const surface = "mt-2 rounded-control border border-line bg-inset p-2.5 text-submeta leading-snug text-ink-2";

function Frame({ showBar }: { showBar: boolean }) {
  return (
    <div aria-hidden className="overflow-hidden rounded-chip border border-line bg-page">
      <div className="flex items-center justify-between border-b border-line px-2 py-1 text-submeta font-medium text-ink">
        <span className="truncate">{t("settings-labs.subagent_switcher_preview_session")}</span>
        <span className="shrink-0 text-ink-3">{t("settings-labs.subagent_switcher_preview_overview")}</span>
      </div>
      {showBar && (
        <div className="flex items-center gap-1 overflow-hidden border-b border-line bg-page px-1.5 py-1 text-submeta">
          <span className="shrink-0 whitespace-nowrap rounded-chip border border-line bg-surface px-1.5 py-0.5 font-medium text-ink">
            {t("settings-labs.subagent_switcher_preview_main")}
          </span>
          <span className="flex min-w-0 items-center gap-1 rounded-chip bg-field px-1.5 py-0.5 text-ink-2">
            <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-accent" />
            <span className="truncate">{t("settings-labs.subagent_switcher_preview_sub_1")}</span>
          </span>
          <span className="flex min-w-0 items-center gap-1 rounded-chip bg-field px-1.5 py-0.5 text-ink-3">
            <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-ink-3/50" />
            <span className="truncate">{t("settings-labs.subagent_switcher_preview_sub_2")}</span>
          </span>
        </div>
      )}
      <div className="space-y-1 p-2">
        <span className="block h-1.5 w-3/4 rounded-full bg-field" />
        <span className="block h-1.5 w-1/2 rounded-full bg-field" />
      </div>
    </div>
  );
}

function Side({ label, current, children }: { label: string; current: boolean; children: ReactNode }) {
  return (
    <div
      data-preview-side={current ? "current" : undefined}
      aria-current={current ? "true" : undefined}
      className={cx("flex min-w-0 flex-col gap-1.5 rounded-control bg-surface p-2", current ? "ring-1 ring-accent" : "border border-line")}
    >
      <span className={cx("text-submeta font-medium", current ? "text-accent-ink" : "text-ink-3")}>{label}</span>
      {children}
    </div>
  );
}

export function SubagentSwitcherPreview({ on }: { on: boolean }) {
  return (
    <div className={surface} data-settings-preview="subagent-switcher" data-preview-value={on ? "on" : "off"}>
      <p className="mb-1.5 font-medium">{t("settings-labs.preview")}</p>
      <p className="sr-only">{t(on ? "settings-labs.subagent_switcher_preview_on" : "settings-labs.subagent_switcher_preview_off")}</p>
      <div className="grid grid-cols-2 gap-2">
        <Side label={t("settings-labs.graph_preview_before")} current={!on}><Frame showBar={false} /></Side>
        <Side label={t("settings-labs.graph_preview_after")} current={on}><Frame showBar={true} /></Side>
      </div>
    </div>
  );
}
