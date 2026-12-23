// Settings-only setters and React hooks for ui/look.ts preferences, kept apart from ui/look.ts (loaded on the first
// screen by main.tsx) so Settings-only writers stay out of the startup bundle.
import { useSyncExternalStore } from "react";
import {
  ACCENT_KEY, DEFAULT_ACCENT, DEFAULT_SURFACE_STYLE, DEFAULT_TEXT_SIZE, DEFAULT_UI_PRESET,
  SURFACE_STYLE_KEY, TEXT_SIZE_KEY, UI_PRESET_KEY,
} from "../lib/settings/appearance-prefs";
import {
  accentChoice, DEFAULT_GLASS_TRANSLUCENCY, glassTranslucency, GLASS_TRANSLUCENCY_KEY,
  replyHighlight, REPLY_HIGHLIGHT_KEY, savedPersonaAccent, saveLook, subscribe, surfaceStyle,
  textSize, trayHeight, TRAY_HEIGHT_KEY, uiPreset,
  type AccentChoice, type Pair, type ReplyHighlight, type SurfaceStyle, type TextSize, type TrayHeight, type UiPreset,
} from "./look";

const DEFAULT_TRAY_HEIGHT: TrayHeight = "70";
const PERSONA_ACCENT_KEY = "persona.accent.persona";

function clampTranslucency(value: number): number {
  const n = Math.round(value);
  return Math.max(0, Math.min(100, n));
}

export function setReplyHighlight(value: ReplyHighlight) {
  saveLook(REPLY_HIGHLIGHT_KEY, value);
}

export function setSurfaceStyle(s: SurfaceStyle) {
  saveLook(SURFACE_STYLE_KEY, s === DEFAULT_SURFACE_STYLE ? null : s);
}

export function setGlassTranslucency(value: number) {
  const clamped = clampTranslucency(value);
  saveLook(GLASS_TRANSLUCENCY_KEY, clamped === DEFAULT_GLASS_TRANSLUCENCY ? null : String(clamped));
}

export function setUiPreset(id: UiPreset) {
  saveLook(UI_PRESET_KEY, id === DEFAULT_UI_PRESET ? null : id);
}

export function setAccentChoice(c: AccentChoice) {
  saveLook(ACCENT_KEY, c === DEFAULT_ACCENT ? null : c);
}

export function setTextSize(s: TextSize) {
  saveLook(TEXT_SIZE_KEY, s === DEFAULT_TEXT_SIZE ? null : s);
}

export function setTrayHeight(height: TrayHeight) {
  saveLook(TRAY_HEIGHT_KEY, height === DEFAULT_TRAY_HEIGHT ? null : height);
}

export const useAccentChoice = () => useSyncExternalStore(subscribe, accentChoice);
export const useReplyHighlight = () => useSyncExternalStore(subscribe, replyHighlight);
export const useTextSize = () => useSyncExternalStore(subscribe, textSize);
export const useTrayHeight = () => useSyncExternalStore(subscribe, trayHeight);
export const useSurfaceStyle = () => useSyncExternalStore(subscribe, surfaceStyle);
export const useGlassTranslucency = () => useSyncExternalStore(subscribe, glassTranslucency);
export const useUiPreset = () => useSyncExternalStore(subscribe, uiPreset);

/** Serialized so useSyncExternalStore sees the same value until it changes. */
const personaAccentRaw = () => {
  try {
    return localStorage.getItem(PERSONA_ACCENT_KEY);
  } catch {
    return null;
  }
};
export function usePersonaAccent(): Pair | null {
  useSyncExternalStore(subscribe, personaAccentRaw);
  return savedPersonaAccent();
}
