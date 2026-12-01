import type { ReactNode } from "react";
import { onDemand } from "../../lib/on-demand";
import type { TurnLoadingIcon, TurnLoadingSurface } from "../../lib/turn-loading-style";
import { cx, Spinner } from "../../ui/atoms";
import { StatusMark } from "../../ui/StatusMark";

export type TurnCapsuleMode = "assistant" | "agents";
export type TurnCapsulePhase = "sending" | "processing" | "working";
export type TurnCapsuleTone = "neutral" | "warm";

export interface TurnStatusCapsuleProps {
  mode: TurnCapsuleMode;
  phase: TurnCapsulePhase;
  label: string;
  tone?: TurnCapsuleTone;
  shimmer?: boolean;
  meta?: ReactNode;
  metaDivider?: boolean;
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
}

/** Full capsule UI and style preferences (views/chat/TurnStatusCapsuleBody.tsx + turn-capsule.css): loaded on first use. */
export const turnCapsule = onDemand(() => import("./TurnStatusCapsuleBody"));

/** Shared cold shell for pre-execution transport and live foreground execution; draws inline immediately on frame 1. */
export function TurnStatusCapsule(props: TurnStatusCapsuleProps) {
  const mod = turnCapsule.useModule(true);
  if (mod) return <mod.TurnStatusCapsuleBody {...props} />;

  const { phase, label, shimmer = true, meta, metaDivider = false, metaOpen = Boolean(meta), disclosure, opens = false, open = false, onClick, title, className } = props;
  const interactive = onClick !== undefined;
  const cls = cx("relative inline-flex min-h-[26px] w-fit max-w-full items-center gap-1.5 py-[2px] text-left select-none", opens && interactive && "cursor-pointer", className);
  const inner = (
    <>
      <span className="inline-flex size-3.5 shrink-0 items-center justify-center text-ink-3" aria-hidden="true">
        {phase === "working" ? <StatusMark state="working" size="sm" label={false} /> : <Spinner size={14} />}
      </span>
      <span className={cx("block h-[22px] min-w-0 max-w-full truncate text-[length:var(--chat-secondary)] leading-[22px] font-medium text-tool-ink", shimmer && "chat-shimmer")}>{label}</span>
      {meta !== undefined && metaOpen && (
        <>
          {metaDivider && <span aria-hidden="true" className="h-[22px] shrink-0 text-label leading-[22px] text-ink-3">·</span>}
          {meta}
        </>
      )}
      {opens && disclosure !== undefined && disclosure}
    </>
  );

  if (interactive) {
    return (
      <button type="button" onClick={opens ? onClick : undefined} disabled={!opens} aria-expanded={opens ? open : undefined} title={title} className={cls}>
        {inner}
      </button>
    );
  }
  return <div role="status" className={cls}>{inner}</div>;
}
