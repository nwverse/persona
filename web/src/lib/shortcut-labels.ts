// Localized shortcut names for the lazy palette, help and settings surfaces (lib/shortcut-catalog.ts adds the settings'
// chord checks). On their own so the palette, which loads at idle, does not bring those checks into the idle tier
// (IDLE_TIER_BUDGET, #18099). The eager dispatcher in shortcuts.ts keeps only ids, chords and flags.
import { t } from "../i18n";
import {
  LOCAL_SHORTCUTS as STRUCTURAL_LOCAL_SHORTCUTS,
  SHORTCUTS as STRUCTURAL_SHORTCUTS,
  type LabeledLocalShortcut,
  type LabeledShortcutDef,
  type ShortcutScope,
} from "./shortcuts";

export function commandLabel(id: string): string {
  return id === "terminal-mode" ? t("terminal-full.cmd_terminal_mode") : t(`lib-shortcuts.cmd_${id.replaceAll("-", "_")}`);
}

export const SCOPE_LABEL: Record<ShortcutScope, string> = {
  global: t("lib-shortcuts.scope_global"),
  session: t("lib-shortcuts.scope_session"),
  sidebar: t("lib-shortcuts.scope_sidebar"),
};

export const SHORTCUTS: readonly LabeledShortcutDef[] = STRUCTURAL_SHORTCUTS.map((def) => ({ ...def, label: commandLabel(def.id) }));
export const shortcutDef = (id: string) => SHORTCUTS.find((s) => s.id === id);

export const LOCAL_SHORTCUTS: readonly LabeledLocalShortcut[] = STRUCTURAL_LOCAL_SHORTCUTS.map((shortcut) => ({
  ...shortcut,
  label: t(`lib-shortcuts.local_${shortcut.id.replaceAll("-", "_")}`),
  ...(shortcut.id === "terminal-find" ? { note: t("lib-shortcuts.local_terminal_find_note") } : {}),
}));
