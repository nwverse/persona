import { useEffect, useRef, useState, type ReactNode } from "react";
import { BUSY_MOTION } from "../../lib/busy-motion";
import {
  resolveTurnLoadingIcon,
  useTurnLoadingIcon,
  useTurnLoadingSurface,
  type TurnLoadingIcon,
  type TurnLoadingSurface,
} from "../../lib/turn-loading-style";
import { cx, PixelGrid, Spinner } from "../../ui/atoms";
import { StatusMark } from "../../ui/StatusMark";
import { usePersona } from "../assistant/Persona";
import { PackagePersonaDot } from "../assistant/PersonaFaces";

export type TurnCapsuleMode = "assistant" | "agents";
export type TurnCapsulePhase = "sending" | "processing" | "working";
export type TurnCapsuleTone = "neutral" | "warm";

/** Living left indicator for turn transport and active work, customizable in Settings › Appearance. */
export function TurnStatusLeading({
  mode,
  phase,
  icon = "auto",
}: {
  mode: TurnCapsuleMode;
  phase: TurnCapsulePhase;
  icon?: TurnLoadingIcon;
}) {
  const current = usePersona();
  const resolved = resolveTurnLoadingIcon(icon, mode);

  if (resolved === "persona") {
    const state = phase === "working" ? "working" : "thinking";
    return (
      <span className="relative inline-flex h-5 w-5 shrink-0 items-center justify-center" aria-hidden="true">
        <span className={cx("turn-mochi-halo pointer-events-none absolute -inset-[3px] rounded-full", BUSY_MOTION)} data-tone={phase === "working" ? "warm" : "neutral"} />
        <span className="relative inline-flex h-5 w-5 items-center justify-center">
          <PackagePersonaDot size={20} state={state} persona={current?.info ?? null} current />
        </span>
      </span>
    );
  }

  return (
    <span className="inline-flex h-3.5 w-3.5 shrink-0 items-center justify-center text-ink-3" aria-hidden="true">
      {resolved === "ring" ? (
        <Spinner size={14} />
      ) : resolved === "grid" ? (
        <PixelGrid className="scale-[0.88]" />
      ) : resolved === "pulse" ? (
        <span className="relative inline-flex size-3.5 items-center justify-center">
          <span className={cx("turn-mochi-halo pointer-events-none absolute -inset-0.5 rounded-full", BUSY_MOTION)} data-tone={phase === "working" ? "warm" : "neutral"} />
          <span className={cx("turn-pulse-orb relative size-[7px] rounded-full", phase === "working" ? "bg-[var(--status-working)]" : "bg-ink-3", BUSY_MOTION)} />
        </span>
      ) : phase === "working" ? (
        <StatusMark state="working" size="sm" label={false} />
      ) : phase === "processing" ? (
        <Spinner size={14} />
      ) : (
        <span className={cx("turn-prep-dot h-1.5 w-1.5 rounded-full bg-ink-3", BUSY_MOTION)} />
      )}
    </span>
  );
}

/** Masked vertical blur-roll label in browsers, keeping normal flex flow so natural width never clips prematurely. */
export function TurnStatusVerb({ label, shimmer = true, className }: { label: string; shimmer?: boolean; className?: string }) {
  const [verb, setVerb] = useState<{ current: string; outgoing: string | null; seq: number }>({ current: label, outgoing: null, seq: 0 });
  const boxRef = useRef<HTMLSpanElement>(null);
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    if (label === verb.current) return;
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current);
      timerRef.current = null;
    }
    const el = boxRef.current;
    if (!el || !(el.getBoundingClientRect().width > 0 || el.scrollWidth > 0)) {
      setVerb((prev) => ({ current: label, outgoing: null, seq: prev.seq }));
      return;
    }
    setVerb((prev) => ({ current: label, outgoing: prev.current, seq: prev.seq + 1 }));
    timerRef.current = window.setTimeout(() => {
      timerRef.current = null;
      setVerb((prev) => ({ ...prev, outgoing: null }));
    }, 220);
  }, [label, verb.current]);

  useEffect(() => () => {
    if (timerRef.current !== null) window.clearTimeout(timerRef.current);
  }, []);

  const rolling = verb.outgoing !== null;
  const tone = cx("turn-verb-text block h-[22px] max-w-full truncate text-[length:var(--chat-secondary)] leading-[22px] font-medium text-tool-ink", shimmer && "chat-shimmer", className);

  return (
    <span
      ref={boxRef}
      className="turn-verb-box relative z-1 inline-flex h-[22px] min-w-0 max-w-full items-center overflow-hidden"
      data-rolling={rolling ? "true" : undefined}
    >
      {verb.outgoing !== null && (
        <span key={`o${verb.seq}`} aria-hidden="true" className={cx(tone, "turn-verb-exit pointer-events-none absolute top-0 left-0")}>{verb.outgoing}</span>
      )}
      <span
        key={`i${verb.seq}`}
        className={cx(tone, verb.seq > 0 && "turn-verb-enter")}
      >
        {verb.current}
      </span>
    </span>
  );
}

/** Shared status shell for pre-execution transport and live foreground execution. */
export function TurnStatusCapsule({
  mode,
  phase,
  label,
  tone = phase === "working" ? "warm" : "neutral",
  shimmer = true,
  meta,
  metaOpen = Boolean(meta),
  disclosure,
  opens = false,
  open = false,
  onClick,
  title,
  breathSignal = 0,
  iconOverride,
  surfaceOverride,
  className,
}: {
  mode: TurnCapsuleMode;
  phase: TurnCapsulePhase;
  label: string;
  tone?: TurnCapsuleTone;
  shimmer?: boolean;
  meta?: ReactNode;
  metaOpen?: boolean;
  disclosure?: ReactNode;
  opens?: boolean;
  open?: boolean;
  onClick?: () => void;
  title?: string;
  breathSignal?: number;
  iconOverride?: TurnLoadingIcon;
  surfaceOverride?: TurnLoadingSurface;
  className?: string;
}) {
  const storedIcon = useTurnLoadingIcon();
  const storedSurface = useTurnLoadingSurface();
  const icon = iconOverride ?? storedIcon;
  const surface = surfaceOverride ?? storedSurface;
  const resolved = resolveTurnLoadingIcon(icon, mode);
  const effectiveTone: TurnCapsuleTone = surface === "glow" && tone === "warm" ? "warm" : "neutral";

  const [breathing, setBreathing] = useState(false);
  const lastSignal = useRef(breathSignal);

  useEffect(() => {
    if (breathSignal > lastSignal.current && surface !== "plain") {
      setBreathing(true);
      const timer = window.setTimeout(() => setBreathing(false), 700);
      lastSignal.current = breathSignal;
      return () => window.clearTimeout(timer);
    }
    lastSignal.current = breathSignal;
  }, [breathSignal, surface]);

  const plain = surface === "plain";
  const attrs = {
    "data-mode": mode,
    "data-surface": surface,
    "data-lead": resolved === "persona" ? "avatar" : "mark",
    "data-tone": effectiveTone,
    "data-expandable": opens ? "true" : "false",
    className: cx(
      "turn-capsule relative inline-flex w-fit max-w-full items-center rounded-full text-left select-none [@media(pointer:coarse)]:-my-[7.5px] [@media(pointer:coarse)]:min-h-10",
      breathing && "turn-pill-breath",
      className,
    ),
  };

  const inner = (
    <>
      <span className={cx("relative z-1 inline-flex shrink-0 items-center", plain ? "mr-1.5" : "mr-2")}>
        <TurnStatusLeading mode={mode} phase={phase} icon={icon} />
      </span>
      <TurnStatusVerb label={label} shimmer={shimmer} />
      {meta !== undefined && (
        <span className={cx("turn-slot-h relative z-1 grid items-center", plain ? "ml-1.5" : "ml-2")} data-slot="meta" data-open={metaOpen ? "true" : "false"}>
          <span className={cx("flex min-w-0 items-center overflow-hidden", plain ? "gap-1.5" : "gap-2")}>{meta}</span>
        </span>
      )}
      {disclosure !== undefined && (
        <span className="turn-slot-h relative z-1 ml-1.5 grid items-center" data-slot="chev" data-open={opens ? "true" : "false"}>
          <span className="flex min-w-0 items-center overflow-hidden">{disclosure}</span>
        </span>
      )}
    </>
  );

  if (onClick !== undefined || opens) {
    return (
      <button type="button" onClick={opens ? onClick : undefined} disabled={!opens} aria-expanded={opens ? open : undefined} title={title} onAnimationEnd={() => setBreathing(false)} {...attrs}>
        {inner}
      </button>
    );
  }
  return <div role="status" {...attrs}>{inner}</div>;
}
