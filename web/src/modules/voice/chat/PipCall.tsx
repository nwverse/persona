// The small call window (#20700, docs/web/web.md "Voice chat"): who, what the voice does and for how long, Mute and End,
// drawn by React into the Document Picture-in-Picture window's own document (../outside.ts opens it, copies the page's
// styles into it, and closes it when the call ends). When a live talking-head avatar is active, shows the square video
// above the unobscured call controls and smoothly falls back to the orb whenever frames are unavailable.
import { useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { t } from "../../../i18n";
import { cx, useNow } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { barStatus } from "../bar-line";
import { useVoiceSnapshot } from "../calls";
import { liveClock } from "../live-clock";
import type { Outside } from "../outside";
import { VoiceOrb } from "./VoiceBar";

/** Draws the call into window `w`; the returned function takes it out (the window closing). */
export function mountPipCall(w: Window, o: Outside): () => void {
  const root = createRoot(w.document.body);
  root.render(<PipCall o={o} win={w} />);
  return () => root.unmount();
}

export function PipCall({ o, win }: { o: Outside; win?: Window }) {
  const snap = useVoiceSnapshot(o.call);
  const now = useNow(1000, true);
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const targetWin = win ?? (typeof window !== "undefined" ? window : null);

  const [reducedMotion, setReducedMotion] = useState(() =>
    typeof matchMedia === "function" ? matchMedia("(prefers-reduced-motion: reduce)").matches : false,
  );
  const [docVisible, setDocVisible] = useState(() =>
    targetWin?.document ? targetWin.document.visibilityState === "visible" : true,
  );

  useEffect(() => {
    if (typeof matchMedia !== "function") return;
    const mq = matchMedia("(prefers-reduced-motion: reduce)");
    const onChange = () => {
      setReducedMotion(mq.matches);
      o.call.refreshAvatarVisibility?.();
    };
    setReducedMotion(mq.matches);
    mq.addEventListener?.("change", onChange);
    return () => mq.removeEventListener?.("change", onChange);
  }, [o.call]);

  useEffect(() => {
    const doc = targetWin?.document;
    if (!doc) return;
    const onChange = () => setDocVisible(doc.visibilityState === "visible");
    onChange();
    doc.addEventListener("visibilitychange", onChange);
    return () => doc.removeEventListener("visibilitychange", onChange);
  }, [targetWin]);

  const avatarActive = Boolean(
    snap && snap.avatarNegotiated && snap.avatarEnabled && snap.avatarState !== "off" && !reducedMotion,
  );
  const pipVisible = avatarActive && docVisible;

  useEffect(() => {
    o.call.setAvatarSurface?.("pip", pipVisible, pipVisible ? canvasRef.current : null, pipVisible ? targetWin : null);
  }, [o.call, pipVisible, targetWin]);

  useEffect(() => () => {
    o.call.setAvatarSurface?.("pip", false, null, null);
  }, [o.call]);

  if (!snap) return null;
  const status = barStatus({ phase: snap.phase, link: snap.link, muted: snap.muted, working: false, tool: snap.tools.at(-1)?.label });
  const showing = Boolean(snap.avatarShowing);

  const muteBtn = (
    <button
      type="button"
      data-testid="voice-pip-mute"
      aria-pressed={snap.muted}
      aria-label={snap.muted ? t("voice.unmute") : t("voice.mute")}
      title={snap.muted ? t("voice.unmute") : t("voice.mute")}
      onClick={() => o.call.setMuted(!snap.muted)}
      className={snap.muted ? "flex size-9 shrink-0 items-center justify-center rounded-full bg-accent-tint text-accent-ink" : "flex size-9 shrink-0 items-center justify-center rounded-full text-ink-2 shadow-hairline hover:bg-hover hover:text-ink"}
    >
      <Icon name={snap.muted ? "micOff" : "mic"} size={17} stroke={2} />
    </button>
  );

  const endBtn = (
    <button
      type="button"
      data-testid="voice-pip-end"
      aria-label={t("voice.end")}
      title={t("voice.end_hint")}
      onClick={o.end}
      className="flex size-9 shrink-0 items-center justify-center rounded-full bg-danger-fill text-white hover:brightness-105"
    >
      <Icon name="hangUp" size={17} stroke={1.9} />
    </button>
  );

  if (!avatarActive) {
    return (
      <div data-testid="voice-pip" className="flex h-screen items-center gap-2.5 bg-page px-3 text-ink">
        <VoiceOrb call={o.call} phase={status.orb} onInterrupt={() => o.call.interruptSpeech()} />
        <div className="min-w-0 flex-1">
          <div className="truncate text-meta font-semibold">{o.label}</div>
          <div className="truncate text-label text-ink-2 tabular-nums">{`${status.text} · ${liveClock(now - o.since)}`}</div>
        </div>
        {muteBtn}
        {endBtn}
      </div>
    );
  }

  return (
    <div
      data-testid="voice-pip"
      data-pip-avatar="true"
      data-avatar-showing={showing ? "true" : "false"}
      className="flex h-screen flex-col bg-page text-ink"
    >
      <div className="flex min-h-0 flex-1 p-2.5 pb-2">
        <div className="flex size-full items-center justify-center [container-type:size]">
          <div className="relative aspect-square w-[min(100cqw,100cqh)] shrink-0 overflow-clip rounded-card border border-line bg-inset shadow-card">
            <div
              data-testid="voice-pip-avatar-fallback"
              aria-hidden={showing || undefined}
              className={cx(
                "absolute inset-0 flex items-center justify-center bg-inset transition-opacity duration-200 ease-out",
                showing ? "pointer-events-none opacity-0" : "opacity-100",
              )}
            >
              <div className="flex size-16 items-center justify-center rounded-full bg-surface shadow-hairline">
                <VoiceOrb call={o.call} phase={status.orb} onInterrupt={() => o.call.interruptSpeech()} />
              </div>
            </div>
            <canvas
              ref={canvasRef}
              data-testid="voice-pip-avatar-canvas"
              aria-label={t("voice.avatar_label")}
              className={cx(
                "absolute inset-0 size-full transition-opacity duration-200 ease-out",
                showing ? "opacity-100" : "pointer-events-none opacity-0",
              )}
            />
          </div>
        </div>
      </div>
      <div className="flex shrink-0 items-center gap-2 border-t border-line bg-surface px-3 py-2">
        <div className="min-w-0 flex-1">
          <div className="truncate text-meta font-semibold">{o.label}</div>
          <div className="truncate text-label text-ink-2 tabular-nums">{`${status.text} · ${liveClock(now - o.since)}`}</div>
        </div>
        {muteBtn}
        {endBtn}
      </div>
    </div>
  );
}
