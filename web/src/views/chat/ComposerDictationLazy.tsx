import { Suspense, type ComponentProps } from "react";
import { hubDictationAvailable } from "../../lib/dictation-config";
import { onDemand } from "../../lib/on-demand";
import type * as ComposerDictationMod from "./ComposerDictation";

const dictationMod = onDemand(() => import("./ComposerDictation"));
export const preloadComposerDictation = () => dictationMod.load();

const desktopSupport = new WeakMap<object, boolean>();
function desktopDictationSupported(bridge: NonNullable<Window["personaDesktop"]>) {
  const cached = desktopSupport.get(bridge);
  if (cached !== undefined) return cached;
  const supported = bridge.dictationSupported?.() === true;
  desktopSupport.set(bridge, supported);
  return supported;
}

export function dictationAvailable() {
  if (typeof window === "undefined") return false;
  if (hubDictationAvailable()) return true;
  if (window.personaDesktop) return desktopDictationSupported(window.personaDesktop);
  const w = window as Window & { SpeechRecognition?: unknown; webkitSpeechRecognition?: unknown };
  return window.isSecureContext === true && !!(w.SpeechRecognition || w.webkitSpeechRecognition);
}

export function ComposerDictation(props: ComponentProps<typeof ComposerDictationMod.ComposerDictation>) {
  const mod = dictationMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.ComposerDictation {...props} /></Suspense> : null;
}
