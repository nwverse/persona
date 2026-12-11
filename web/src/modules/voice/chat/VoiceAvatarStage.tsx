// Collapsible large square live talking-head avatar stage above the chat transcript (docs/assistant/voice.md 5.13).
// Renders a 1:1 rounded square (matching 512x512 aspect-fit video) with an in-place opacity cross-fade between
// the decoded H.264 canvas and the existing VoiceOrb fallback so transitions never jump the layout.
// Closes `/avatar/ws` and sends `avatar_view{on:false}` whenever collapsed, page-hidden, tab-switched, or with reduced motion.
import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useChatStageHost } from "../../../core/ChatSlots";
import { t } from "../../../i18n";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type { OrbPhase } from "../bar-line";
import { useVoiceSnapshot } from "../calls";
import type { VoiceConversation } from "../conversation";
import { VoiceOrb } from "./VoiceBar";

function useReducedMotion(call: VoiceConversation): boolean {
  const [reduced, setReduced] = useState(() =>
    typeof matchMedia === "function" ? matchMedia("(prefers-reduced-motion: reduce)").matches : false,
  );
  useEffect(() => {
    if (typeof matchMedia !== "function") return;
    const mq = matchMedia("(prefers-reduced-motion: reduce)");
    const onChange = () => {
      setReduced(mq.matches);
      call.refreshAvatarVisibility();
    };
    setReduced(mq.matches);
    mq.addEventListener?.("change", onChange);
    return () => mq.removeEventListener?.("change", onChange);
  }, [call]);
  return reduced;
}

function usePageVisible(): boolean {
  const [visible, setVisible] = useState(() =>
    typeof document === "undefined" ? true : document.visibilityState === "visible",
  );
  useEffect(() => {
    if (typeof document === "undefined") return;
    const onChange = () => setVisible(document.visibilityState === "visible");
    onChange();
    document.addEventListener("visibilitychange", onChange);
    return () => document.removeEventListener("visibilitychange", onChange);
  }, []);
  return visible;
}

export function VoiceAvatarStage({ call, phase, statusText, onInterrupt }: {
  call: VoiceConversation;
  phase: OrbPhase;
  statusText: string;
  onInterrupt: () => void;
}) {
  const snap = useVoiceSnapshot(call);
  const { host, visible: chatVisible } = useChatStageHost();
  const pageVisible = usePageVisible();
  const reducedMotion = useReducedMotion(call);
  const [collapsed, setCollapsed] = useState(false);
  const canvasRef = useRef<HTMLCanvasElement | null>(null);

  const active = Boolean(snap && snap.avatarNegotiated && snap.avatarEnabled && snap.avatarState !== "off" && !reducedMotion);
  const stageVisible = active && !collapsed && chatVisible && pageVisible;

  useEffect(() => {
    const win = typeof window !== "undefined" ? window : null;
    call.setAvatarSurface("main", stageVisible, stageVisible ? canvasRef.current : null, stageVisible ? win : null);
  }, [call, stageVisible]);

  useEffect(() => () => {
    call.setAvatarSurface("main", false, null, null);
  }, [call]);

  if (!snap || !active) return null;

  const showing = snap.avatarShowing;
  const speaking = phase === "speaking";

  const content = collapsed ? (
    <div
      data-testid="voice-avatar-collapsed"
      className="border-b border-line bg-surface"
    >
      <div className="mx-auto flex w-full max-w-[880px] items-center justify-between gap-2 px-4 py-1.5 sm:px-7">
        <div className="flex min-w-0 items-center gap-2">
          <Icon name="video" size={14} stroke={2} className={snap.avatarState === "live" ? "shrink-0 text-ai" : "shrink-0 text-ink-3"} />
          <span className="truncate text-label font-medium text-ink">{t("voice.avatar_label")}</span>
          <span className="truncate text-label text-ink-3">{statusText}</span>
        </div>
        <button
          type="button"
          data-testid="voice-avatar-expand"
          aria-label={t("voice.avatar_expand")}
          onClick={() => setCollapsed(false)}
          className="touch-hit flex shrink-0 items-center gap-1 rounded-control px-2 py-1 text-label font-medium whitespace-nowrap text-ink-2 transition-colors hover:bg-hover hover:text-ink"
        >
          <span>{t("voice.avatar_expand")}</span>
          <Icon name="chevron" size={13} stroke={2} />
        </button>
      </div>
    </div>
  ) : (
    <div
      data-testid="voice-avatar-stage"
      data-avatar-showing={showing ? "true" : "false"}
      data-avatar-state={snap.avatarState}
      className="border-b border-line bg-canvas/60"
    >
      <div className="relative mx-auto flex w-full max-w-[880px] items-center justify-center px-4 py-3 sm:px-7 sm:py-4">
        <div
          data-testid="voice-avatar-frame"
          className={cx(
            "relative aspect-square w-[min(304px,36dvh,72vw)] shrink-0 overflow-clip rounded-card border bg-inset shadow-raised transition-colors duration-200",
            speaking && showing ? "border-ai/60" : "border-line",
          )}
        >
          {/* Fallback orb layer occupies the exact same square footprint so switching never jumps the layout. */}
          <div
            data-testid="voice-avatar-fallback"
            aria-hidden={showing || undefined}
            className={cx(
              "absolute inset-0 flex flex-col items-center justify-center gap-3 bg-inset p-4 transition-opacity duration-200 ease-out",
              showing ? "pointer-events-none opacity-0" : "opacity-100",
            )}
          >
            <div className="flex size-20 items-center justify-center rounded-full bg-surface shadow-hairline">
              <VoiceOrb call={call} phase={phase} onInterrupt={onInterrupt} />
            </div>
            <span className="max-w-full truncate text-label font-medium text-ink-2">{statusText}</span>
          </div>
          {/* Live 512x512 H.264 canvas drawn aspect-fit; fades cleanly over the orb once frames arrive. */}
          <canvas
            ref={canvasRef}
            data-testid="voice-avatar-canvas"
            aria-label={t("voice.avatar_label")}
            className={cx(
              "absolute inset-0 size-full transition-opacity duration-200 ease-out",
              showing ? "opacity-100" : "pointer-events-none opacity-0",
            )}
          />
        </div>
        <button
          type="button"
          data-testid="voice-avatar-collapse"
          aria-label={t("voice.avatar_collapse")}
          title={t("voice.avatar_collapse")}
          onClick={() => setCollapsed(true)}
          className="touch-hit absolute top-2.5 right-3 flex size-8 items-center justify-center rounded-full bg-surface text-ink-2 shadow-btn transition-colors hover:bg-hover hover:text-ink sm:right-6"
        >
          <Icon name="chevron" size={15} stroke={2} className="rotate-180" />
        </button>
      </div>
    </div>
  );

  return host ? createPortal(content, host) : content;
}
