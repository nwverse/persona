// The Ultracode mark on a plan card, which loads on demand.
// Kept apart so that the first screen, which reads only the other file, does not carry it.
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

/** A plan task's ultracode on its card (#12), beside its computer, folder, model and permission chips: a toggle in the
 *  AI colour while on, quiet while off. `blocked`: why its computer can't start with it, grayed and said on hover. */
export function UltracodeChip({ on, onChange, blocked, usesDefault, disabled }: { on: boolean; onChange: (on: boolean) => void; blocked: string; usesDefault: boolean; disabled?: boolean }) {
  const shown = on && !blocked;
  const mode = shown ? "on" : usesDefault && !blocked ? "default" : "off";
  return (
    <button
      type="button"
      data-testid="plan-ultracode"
      aria-pressed={shown}
      disabled={disabled || Boolean(blocked)}
      title={blocked || (shown ? t("ultracode.plan_on") : t(mode === "default" ? "ultracode.plan_default" : "ultracode.plan_off"))}
      onClick={() => onChange(!shown)}
      className={cx(
        "inline-flex h-6 items-center gap-1 rounded-full px-2 text-[12px] whitespace-nowrap transition-colors disabled:cursor-not-allowed",
        shown ? "bg-ai-tint font-medium text-ai" : "bg-field text-ink-3 enabled:hover:text-ink-2",
        Boolean(blocked) && "opacity-60",
      )}
    >
      <Icon name="layers" size={12} stroke={2.2} className="shrink-0" />
      {t(`ultracode.plan_label_${mode}`)}
    </button>
  );
}
