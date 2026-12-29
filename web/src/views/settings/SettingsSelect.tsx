// Settings dropdown row: an elevated surface trigger that opens a Menu popover, so a selectable value no longer reads
// as a recessed text field (#49039). Built on the shared Menu/useMenu popover for navigation, focus and dismissal.
import type { KeyboardEvent } from "react";
import { Menu, cx, useMenu, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export interface SettingsSelectOption {
  value: string;
  label: string;
  disabled?: boolean;
  /** BCP 47 language tag for a language name, so non-Latin scripts pick a system font. */
  lang?: string;
  /** Extra classes for the option's text (e.g. `font-system` for non-Latin language names). */
  labelClassName?: string;
}

/** The elevated trigger look shared by Settings dropdown rows. */
export const settingsSelectTriggerClass =
  "inline-flex h-8 min-w-0 max-w-full items-center justify-between gap-1.5 rounded-control bg-surface px-2.5 text-meta text-ink shadow-btn outline-none transition-colors enabled:hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-60 pointer-coarse:min-h-11";

export function SettingsSelect({
  value,
  options,
  onChange,
  ariaLabel,
  disabled = false,
  className,
  menuWidth = 240,
}: {
  value: string;
  options: readonly SettingsSelectOption[];
  onChange: (value: string) => void;
  ariaLabel: string;
  disabled?: boolean;
  className?: string;
  /** Width of the popover; the trigger keeps its row's width. */
  menuWidth?: number;
}) {
  const menu = useMenu();
  const open = Boolean(menu.anchor);
  const selected = options.find((option) => option.value === value);
  const items: MenuItem[] = options.map((option, index) => ({
    key: `${index}:${option.value}`,
    label: option.label,
    lang: option.lang,
    labelClassName: option.labelClassName,
    radio: true,
    checked: option.value === value,
    disabled: option.disabled,
    onSelect: () => {
      if (option.value !== value) onChange(option.value);
    },
  }));
  // Arrow keys open the menu from the trigger as a native <select> does; Enter and Space open through the click.
  const onKeyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (open || disabled || (event.key !== "ArrowDown" && event.key !== "ArrowUp")) return;
    event.preventDefault();
    menu.openAt(event.currentTarget);
  };
  return (
    <>
      <button
        type="button"
        aria-label={ariaLabel}
        aria-haspopup="menu"
        aria-expanded={open}
        disabled={disabled}
        onClick={menu.open}
        onKeyDown={onKeyDown}
        className={cx(settingsSelectTriggerClass, className)}
      >
        <span lang={selected?.lang} className={cx("min-w-0 truncate", selected?.labelClassName)}>
          {selected?.label ?? ""}
        </span>
        <Icon
          name="chevron"
          size={12}
          stroke={2.1}
          className={cx("shrink-0 text-ink-3 transition-transform duration-150", open && "rotate-180")}
        />
      </button>
      {menu.anchor && (
        <Menu anchor={menu.anchor} items={items} onClose={menu.close} width={menuWidth} maxHeight={360} />
      )}
    </>
  );
}
