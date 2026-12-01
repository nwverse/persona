import { useEffect, useRef, useState } from "react";
import { BUSY_MOTION } from "../../lib/busy-motion";
import { resolveTurnLoadingIcon, useTurnLoadingIcon, useTurnLoadingSurface, type TurnLoadingIcon } from "../../lib/turn-loading-style";
import { cx, PixelGrid, Spinner } from "../../ui/atoms";
import { StatusMark } from "../../ui/StatusMark";
import { usePersona } from "../assistant/Persona";
import { PackagePersonaDot } from "../assistant/PersonaFaces";
import type { TurnCapsuleMode, TurnCapsulePhase, TurnStatusCapsuleProps } from "./TurnStatusCapsule";
import "./turn-capsule.css";

/** Living left indicator for turn transport and active work, customizable in Settings › Appearance. */
export function TurnStatusLeading({ mode, phase, icon = "auto" }: { mode: TurnCapsuleMode; phase: TurnCapsulePhase; icon?: TurnLoadingIcon }) {
  const current = usePersona();
  const resolved = resolveTurnLoadingIcon(icon, mode);
  const working = phase === "working";
  const haloTone = working ? "warm" : "neutral";

  if (resolved === "persona") {
    return (
      <span className="relative inline-flex size-5 shrink-0 items-center justify-center" aria-hidden="true">
        <span className={cx("turn-mochi-halo pointer-events-none absolute -inset-[3px] rounded-full", BUSY_MOTION)} data-tone={haloTone} />
        <span className="relative inline-flex size-5 items-center justify-center">
          <PackagePersonaDot size={20} state={working ? "working" : "thinking"} persona={current?.info ?? null} current />
        </span>
      </span>
    );
  }

  return (
    <span className="inline-flex size-3.5 shrink-0 items-center justify-center text-ink-3" aria-hidden="true">
      {resolved === "ring" ? <Spinner size={14} />
        : resolved === "grid" ? <PixelGrid className="scale-[0.88]" />
          : resolved === "pulse" ? (
            <span className="relative inline-flex size-3.5 items-center justify-center">
              <span className={cx("turn-mochi-halo pointer-events-none absolute -inset-0.5 rounded-full", BUSY_MOTION)} data-tone={haloTone} />
              <span className={cx("turn-pulse-orb relative size-[7px] rounded-full", working ? "bg-[var(--status-working)]" : "bg-ink-3", BUSY_MOTION)} />
            </span>
          ) : working ? <StatusMark state="working" size="sm" label={false} />
            : phase === "processing" ? <Spinner size={14} />
              : <span className={cx("turn-prep-dot size-1.5 rounded-full bg-ink-3", BUSY_MOTION)} />}
    </span>
  );
}

/** Masked vertical blur-roll label keeping active text in flex flow so natural width never clips prematurely. */
export function TurnStatusVerb({ label, shimmer = true, className }: { label: string; shimmer?: boolean; className?: string }) {
  const [verb, setVerb] = useState<{ current: string; outgoing: string | null; seq: number }>({ current: label, outgoing: null, seq: 0 });
  const boxRef = useRef<HTMLSpanElement>(null);
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    if (label === verb.current) return;
    if (timerRef.current !== null) clearTimeout(timerRef.current);
    const el = boxRef.current;
    if (!el || !(el.getBoundingClientRect().width > 0 || el.scrollWidth > 0)) {
      timerRef.current = null;
      setVerb((p) => ({ current: label, outgoing: null, seq: p.seq }));
      return;
    }
    setVerb((p) => ({ current: label, outgoing: p.current, seq: p.seq + 1 }));
    timerRef.current = window.setTimeout(() => {
      timerRef.current = null;
      setVerb((p) => ({ ...p, outgoing: null }));
    }, 220);
  }, [label, verb.current]);

  useEffect(() => () => {
    if (timerRef.current !== null) clearTimeout(timerRef.current);
  }, []);

  const tone = cx("block h-[22px] max-w-full truncate text-[length:var(--chat-secondary)] leading-[22px] font-medium text-tool-ink", shimmer && "chat-shimmer", className);
  return (
    <span ref={boxRef} className="turn-verb-box" data-rolling={verb.outgoing !== null ? "true" : undefined}>
      {verb.outgoing !== null && (
        <span key={`o${verb.seq}`} aria-hidden="true" className={cx(tone, "turn-verb-exit pointer-events-none absolute top-0 left-0")}>{verb.outgoing}</span>
      )}
      <span key={`i${verb.seq}`} className={cx(tone, verb.seq > 0 && "turn-verb-enter")}>{verb.current}</span>
    </span>
  );
}

/** Full turn status capsule loaded lazily off the first screen via TurnStatusCapsule. */
export function TurnStatusCapsuleBody({
  mode, phase, label, tone = phase === "working" ? "warm" : "neutral", shimmer = true, meta, metaDivider = false, metaOpen = Boolean(meta),
  disclosure, opens = false, open = false, onClick, title, breathSignal = 0, iconOverride, surfaceOverride, className,
}: TurnStatusCapsuleProps) {
  const storedIcon = useTurnLoadingIcon();
  const storedSurface = useTurnLoadingSurface();
  const icon = iconOverride ?? storedIcon;
  const surface = surfaceOverride ?? storedSurface;
  const resolved = resolveTurnLoadingIcon(icon, mode);
  const [breathing, setBreathing] = useState(false);
  const lastSignal = useRef(breathSignal);

  useEffect(() => {
    const prev = lastSignal.current;
    lastSignal.current = breathSignal;
    if (breathSignal > prev && surface !== "plain") {
      setBreathing(true);
      const t = window.setTimeout(() => setBreathing(false), 700);
      return () => clearTimeout(t);
    }
  }, [breathSignal, surface]);

  const plain = surface === "plain";
  const interactive = onClick !== undefined;
  const attrs = {
    "data-mode": mode,
    "data-surface": surface,
    "data-lead": resolved === "persona" ? "avatar" : "mark",
    "data-tone": surface === "glow" && tone === "warm" ? "warm" : "neutral",
    "data-expandable": opens && interactive ? "true" : "false",
    className: cx("turn-capsule relative inline-flex w-fit max-w-full items-center rounded-full text-left select-none", opens && interactive && "cursor-pointer", breathing && "turn-pill-breath", className),
  };

  const inner = (
    <>
      <span className={cx("inline-flex shrink-0 items-center", plain ? "mr-1.5" : "mr-2")}>
        <TurnStatusLeading mode={mode} phase={phase} icon={icon} />
      </span>
      <TurnStatusVerb label={label} shimmer={shimmer} />
      {meta !== undefined && (
        <span className={cx("turn-slot-h", plain ? "ml-1.5" : "ml-2")} data-slot="meta" data-open={metaOpen ? "true" : "false"}>
          <span className={cx("flex min-w-0 items-center overflow-hidden", plain ? "gap-1.5" : "gap-2")}>
            {metaDivider && (plain
              ? <span aria-hidden="true" className="h-[22px] shrink-0 text-label leading-[22px] text-ink-3">·</span>
              : <span aria-hidden="true" className="h-3 w-px shrink-0 bg-line" />)}
            {meta}
          </span>
        </span>
      )}
      {disclosure !== undefined && (
        <span className="turn-slot-h ml-1.5" data-slot="chev" data-open={opens ? "true" : "false"}>
          <span className="flex min-w-0 items-center overflow-hidden">{disclosure}</span>
        </span>
      )}
    </>
  );

  if (interactive) {
    return (
      <button type="button" onClick={opens ? onClick : undefined} disabled={!opens} aria-expanded={opens ? open : undefined} title={title} onAnimationEnd={() => setBreathing(false)} {...attrs}>
        {inner}
      </button>
    );
  }
  return <div role="status" {...attrs}>{inner}</div>;
}
