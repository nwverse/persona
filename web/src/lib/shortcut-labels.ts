// Localized command names and scope headings, what the palette shows (lib/shortcut-catalog.ts adds what only help and
// Settings › Shortcuts read: local shortcuts and the chord checks). On their own so the palette, which loads at idle,
// brings no more than these into the idle tier (IDLE_TIER_BUDGET, #18099). The eager dispatcher in shortcuts.ts keeps
// only ids, chords and flags.
import { t } from "../i18n";
import { SHORTCUTS as STRUCTURAL_SHORTCUTS, type LabeledShortcutDef, type ShortcutScope } from "./shortcuts";

export function commandLabel(id: string): string {
  return id === "terminal-mode" ? t("terminal-full.cmd_terminal_mode") : t(`lib-shortcuts.cmd_${id.replaceAll("-", "_")}`);
}

export const SCOPE_LABEL: Record<ShortcutScope, string> = {
  global: t("lib-shortcuts.scope_global"),
  session: t("lib-shortcuts.scope_session"),
  sidebar: t("lib-shortcuts.scope_sidebar"),
};

export const SHORTCUTS: readonly LabeledShortcutDef[] = STRUCTURAL_SHORTCUTS.map((def) => ({ ...def, label: commandLabel(def.id) }));
