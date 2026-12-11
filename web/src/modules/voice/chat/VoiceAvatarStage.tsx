// Collapsible large square live talking-head avatar stage above the chat transcript (docs/assistant/voice.md 5.13).
// Renders a 1:1 rounded square (matching 512x512 aspect-fit video) with an in-place opacity cross-fade between
// the decoded H.264 canvas and a decorative VoiceOrb fallback so transitions (including avatar state `off`) never jump
// the layout without user action. On narrow screens while a waiting card or on-screen keyboard needs vertical space,
// smoothly shrinks to a compact square without hiding or stopping video.
// Closes `/avatar/ws` and sends `avatar_view{on:false}` whenever collapsed, page-hidden, tab-switched, or with reduced motion.
import { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useChatStageHost } from "../../../core/ChatSlots";
import { t } from "../../../i18n";
import { NARROW, useMedia } from "../../../lib/viewport";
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

/** Tracks `:root[data-kb]` written by `useKeyboardFrame` (lib/viewport.ts) while an on-screen keyboard is open. */
function useDocumentKeyboard(): boolean {
  const [open, setOpen] = useState(() =>
    typeof document !== "undefined" && document.documentElement.hasAttribute("data-kb"),
  );
  useEffect(() => {
    if (typeof document === "undefined" || typeof MutationObserver === "undefined") return;
    const root = document.documentElement;
    const sync = () => setOpen(root.hasAttribute("data-kb"));
    sync();
    const obs = new MutationObserver(sync);
    obs.observe(root, { attributes: true, attributeFilter: ["data-kb"] });
    return () => obs.disconnect();
  }, []);
  return open;
}

export function VoiceAvatarStage({ call, phase, statusText, hasCard = false }: {
  call: VoiceConversation;
  phase: OrbPhase;
  statusText: string;
  /** True while a pending interaction card in this chat needs an answer. */
  hasCard?: boolean;
}) {
  const snap = useVoiceSnapshot(call);
  const { host, visible: chatVisible, compact: hostCompact } = useChatStageHost();
  const pageVisible = usePageVisible();
  const reducedMotion = useReducedMotion(call);
  const narrow = useMedia(NARROW);
  const kbOpen = useDocumentKeyboard();
  const [collapsed, setCollapsed] = useState(false);
  const [canvasEl, setCanvasEl] = useState<HTMLCanvasElement | null>(null);

  // Keep the stage mounted (with the orb inside when not live) while negotiated, enabled and reduced motion is off,
  // including when avatarState goes "off" (lost, no_video, paused on hold/wake) so the transcript never jumps unprompted.
  const stageMounted = Boolean(snap && snap.avatarNegotiated && snap.avatarEnabled && !reducedMotion);
  const stageVisible = stageMounted && !collapsed && chatVisible && pageVisible;
  const compact = Boolean(hostCompact) || (narrow && (hasCard || kbOpen));

  useEffect(() => {
    const win = typeof window !== "undefined" ? window : null;
    call.setAvatarSurface("main", stageVisible, stageVisible ? canvasEl : null, stageVisible ? win : null);
  }, [call, stageVisible, canvasEl]);

  useEffect(() => () => {
    call.setAvatarSurface("main", false, null, null);
  }, [call]);

  if (!snap || !stageMounted) return null;

  const showing = snap.avatarShowing;
  const speaking = phase === "speaking";

  const content = collapsed ? (
    <div
      data-testid="voice-avatar-collapsed"
      className="relative z-10 border-b border-line bg-surface"
    >
      <div className="mx-auto flex w-full max-w-[880px] items-center justify-between gap-2 px-4 py-1.5 sm:px-7">
        <div className="flex min-w-0 items-center gap-2">
          <Icon
            name={snap.avatarState === "off" ? "videoOff" : "video"}
            size={14}
            stroke={2}
            className={snap.avatarState === "live" ? "shrink-0 text-ai" : "shrink-0 text-ink-3"}
          />
          <span className="truncate text-label font-medium text-ink">{t("voice.avatar_label")}</span>
          <span className="truncate text-label text-ink-3">{statusText}</span>
        </div>
        <button
          type="button"
          data-testid="voice-avatar-expand"
          aria-expanded={false}
          aria-label={t("voice.avatar_expand")}
          onClick={() => setCollapsed(false)}
          className="touch-hit flex shrink-0 items-center gap-1 rounded-control px-2 py-1 text-label font-medium whitespace-nowrap text-ink-2 transition-colors hover:bg-hover hover:text-ink"
        >
          <span>{t("voice.avatar_expand")}</span>
          <Icon name="chevron" size={13} stroke={2} />
        </button>
      </div>
      <div aria-hidden="true" className="pointer-events-none absolute inset-x-0 top-full h-6 bg-gradient-to-b from-page via-page/80 to-transparent" />
    </div>
  ) : (
    <div
      data-testid="voice-avatar-stage"
      data-avatar-showing={showing ? "true" : "false"}
      data-avatar-state={snap.avatarState}
      data-avatar-compact={compact ? "true" : "false"}
      className="relative z-10 border-b border-line bg-canvas/60"
    >
      <div
        className={cx(
          "mx-auto flex w-full max-w-[880px] items-center justify-center px-4 transition-[padding] duration-200 ease-out motion-reduce:transition-none sm:px-7",
          compact ? "py-2" : "py-3 sm:py-4",
        )}
      >
        <div className="relative flex items-start">
          <div
            data-testid="voice-avatar-frame"
            className={cx(
              "relative aspect-square shrink-0 overflow-clip rounded-card border bg-inset shadow-raised transition-[width,border-color] duration-200 ease-out motion-reduce:transition-none",
              compact ? "w-[min(112px,22dvh)]" : "w-[min(304px,36dvh,72vw)]",
              speaking && showing ? "border-ai/60" : "border-line",
            )}
          >
            {/* Fallback orb layer occupies the exact same square footprint so switching never jumps the layout. */}
            <div
              data-testid="voice-avatar-fallback"
              aria-hidden={showing || undefined}
              className={cx(
                "absolute inset-0 flex flex-col items-center justify-center bg-inset transition-opacity duration-200 ease-out motion-reduce:transition-none",
                compact ? "gap-1.5 p-2" : "gap-3 p-4",
                showing ? "pointer-events-none opacity-0" : "opacity-100",
              )}
            >
              <div
                className={cx(
                  "flex items-center justify-center rounded-full bg-surface shadow-hairline transition-[width,height] duration-200 ease-out motion-reduce:transition-none",
                  compact ? "size-14" : "size-20",
                )}
              >
                <VoiceOrb call={call} phase={phase} decorative />
              </div>
              <span className={cx("max-w-full truncate font-medium text-ink-2", compact ? "text-submeta" : "text-label")}>
                {statusText}
              </span>
            </div>
            {/* Live 512x512 H.264 canvas drawn aspect-fit; fades cleanly over the orb once frames arrive. */}
            <canvas
              ref={setCanvasEl}
              role="img"
              data-testid="voice-avatar-canvas"
              aria-label={t("voice.avatar_label")}
              aria-hidden={!showing || undefined}
              className={cx(
                "absolute inset-0 size-full transition-opacity duration-200 ease-out motion-reduce:transition-none",
                showing ? "opacity-100" : "pointer-events-none opacity-0",
              )}
            />
          </div>
          <button
            type="button"
            data-testid="voice-avatar-collapse"
            aria-expanded={true}
            aria-label={t("voice.avatar_collapse")}
            title={t("voice.avatar_collapse")}
            onClick={() => setCollapsed(true)}
            className="touch-hit absolute top-0 left-full ml-2 flex size-8 items-center justify-center rounded-full bg-surface text-ink-2 shadow-btn transition-colors hover:bg-hover hover:text-ink sm:ml-2.5"
          >
            <Icon name="chevron" size={15} stroke={2} className="rotate-180" />
          </button>
        </div>
      </div>
      {/* Soft fade over the transcript's top padding so scrolled-up message bubbles never peek out as a hard bar. */}
      <div aria-hidden="true" className="pointer-events-none absolute inset-x-0 top-full h-6 bg-gradient-to-b from-page via-page/80 to-transparent" />
    </div>
  );

  return host ? createPortal(content, host) : content;
}
