// Localized shortcut names and validation messages for the lazy palette, help and settings surfaces. The eager
// dispatcher in shortcuts.ts keeps only ids, chords and flags, so these words load when one of those surfaces opens.
import { t } from "../i18n";
import {
  chordText,
  conflictOf,
  currentPlatform,
  DIGITS,
  formatChord,
  LOCAL_SHORTCUTS as STRUCTURAL_LOCAL_SHORTCUTS,
  modName,
  parseChord,
  reservedWhy,
  SHORTCUTS as STRUCTURAL_SHORTCUTS,
  type Bindings,
  type Check,
  type Chord,
  type LabeledLocalShortcut,
  type LabeledShortcutDef,
  type Platform,
  type ShortcutScope,
} from "./shortcuts";

function commandLabel(id: string): string {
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

/**
 * Whether `pressed` can be the chord of command `id`. `pressed` is what the user pressed (a Chord with `mod`); the
 * answer is the canonical chord, or why not: no Mod ("needs Ctrl"), a key chords do not use, a reserved chord, or
 * another command's ("already used by "X""). `bindings` are the chords as set (getConfigured): a command turned off keeps its chord.
 */
export function checkBinding(id: string, pressed: (Chord & { mod: boolean }) | null, bindings: Bindings, platform: Platform = currentPlatform()): Check {
  if (!pressed) return { ok: false, reason: "key", message: t("lib-shortcuts.check_key") };
  if (!pressed.mod) return { ok: false, reason: "mod", message: t("lib-shortcuts.check_mod", { mod: modName(platform) }) };
  const def = shortcutDef(id);
  let chord = chordText(pressed);
  if (def && parseChord(def.chord)?.key === DIGITS) {
    if (!/^[1-9]$/.test(pressed.key)) return { ok: false, reason: "digits", message: t("lib-shortcuts.check_digits") };
    chord = chordText({ ...pressed, key: DIGITS });
  }
  const why = reservedWhy(chord, platform);
  if (why) return { ok: false, reason: "reserved", message: t("lib-shortcuts.check_reserved", { chord: formatChord(chord, platform), why: t(`lib-shortcuts.reserved_${why}`) }) };
  const other = conflictOf(id, chord, bindings);
  if (other) return { ok: false, reason: "conflict", message: t("lib-shortcuts.check_conflict", { label: commandLabel(other.id) }), with: other.id, chord };
  return { ok: true, chord };
}
