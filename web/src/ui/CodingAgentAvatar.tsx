// Bare colored coding Agent mark with a bold cutout hosting-engine corner badge.
// Keeps the main Agent mark centered without a circular disc, places the hosting engine mark at the bottom-right
// corner with a surface-matched cutout halo, and reserves the top-right corner for live status or remote-host signals.
import type { Machine, StatusMarkState } from "../lib/types";
import {
  codingAgentAvatarLabel,
  resolveCodingAgentAvatar,
  resolveHostingEngine,
  type CodingAgentAvatarSession,
  type HostingEngineBadgeInfo,
  type KnownHostingEngine,
} from "../lib/coding-agent-avatar";
import { AgentMark, RemoteSignal } from "./AgentMark";
import { StatusMark } from "./StatusMark";
import { cx } from "./atoms";
import orcaBadge from "./engines/orca.svg?no-inline";
import herdrBadge from "./engines/herdr.svg?no-inline";
import herdrCoreBadge from "./engines/herdr-core.svg?no-inline";
import paseoBadge from "./engines/paseo.svg?no-inline";
import t3codeBadge from "./engines/t3code.svg?no-inline";
import cindyBadge from "./engines/cindy.svg?no-inline";
import ternBadge from "./engines/tern.svg?no-inline";
import rexBadge from "./engines/rex.svg?no-inline";
import botmuxBadge from "./engines/botmux.svg?no-inline";

export interface CodingAgentAvatarStatus {
  state: StatusMarkState;
  awaiting?: boolean;
  finished?: boolean;
  waiting?: boolean;
}

export type CodingAgentAvatarRing = "page" | "canvas" | "surface";

const RING: Record<CodingAgentAvatarRing, [ring: string, bg: string, cssVar: string]> = {
  page: ["ring-page", "bg-page", "var(--page)"],
  canvas: ["ring-canvas", "bg-canvas", "var(--canvas)"],
  surface: ["ring-surface", "bg-surface", "var(--surface)"],
};

// External ?no-inline SVG silhouettes match AgentMark's asset pattern and keep FIRST_SCREEN_BUDGET flat.
const BADGES: Record<KnownHostingEngine, { src: string; color: string }> = {
  orca: { src: orcaBadge, color: "var(--engine-orca)" },
  herdr: { src: herdrBadge, color: "var(--engine-herdr)" },
  "herdr-core": { src: herdrCoreBadge, color: "var(--engine-herdr-core)" },
  paseo: { src: paseoBadge, color: "var(--engine-paseo)" },
  t3code: { src: t3codeBadge, color: "var(--engine-t3code)" },
  cindy: { src: cindyBadge, color: "var(--engine-cindy)" },
  tern: { src: ternBadge, color: "var(--engine-tern)" },
  rex: { src: rexBadge, color: "var(--engine-rex)" },
  botmux: { src: botmuxBadge, color: "var(--engine-botmux)" },
};

export interface CodingAgentAvatarProps {
  session: CodingAgentAvatarSession;
  size?: number;
  markSize?: number;
  ring?: CodingAgentAvatarRing;
  status?: CodingAgentAvatarStatus;
  remote?: boolean;
  showEngineBadge?: boolean;
  machine?: Pick<Machine, "engines">;
  decorative?: boolean;
  className?: string;
}

export function CodingAgentAvatar({
  session,
  size = 24,
  markSize,
  ring = "page",
  status,
  remote,
  showEngineBadge = true,
  machine,
  decorative,
  className,
}: CodingAgentAvatarProps) {
  const avatar = resolveCodingAgentAvatar(session);
  const engine = showEngineBadge ? resolveHostingEngine(session, machine) : null;
  const label = codingAgentAvatarLabel(avatar, engine);
  const inner = markSize ?? size;
  const badge = Math.max(9, Math.min(14, Math.round(inner * 0.48)));
  const stBox = size >= 26 ? 12 : 10;
  const [ringCls, bgCls] = RING[ring];
  const a11y = decorative ? { "aria-hidden": true as const } : { role: "img" as const, "aria-label": label };

  return (
    <span
      title={decorative ? undefined : label}
      data-coding-agent-avatar={avatar.mark ?? "letter"}
      data-hosting-engine={engine?.id}
      className={cx("relative inline-flex shrink-0 items-center justify-center select-none text-ink-3", className)}
      style={{ width: size, height: size }}
    >
      <span
        {...a11y}
        className="flex size-full items-center justify-center text-ink"
      >
        {avatar.mark ? (
          <AgentMark agent={avatar.mark} size={inner} decorative className="text-ink" />
        ) : (
          <span
            aria-hidden
            data-agent-mark="letter"
            className="flex items-center justify-center rounded-[4px] bg-inset font-semibold leading-none text-ink-2 ring-1 ring-line"
            style={{ width: inner, height: inner, fontSize: Math.max(9, Math.round(inner * 0.56)) }}
          >
            {avatar.letter}
          </span>
        )}
      </span>

      {status && (
        <span
          data-avatar-status={status.state}
          className={cx("absolute -top-0.5 -right-0.5 z-10 flex items-center justify-center rounded-full", bgCls, size >= 26 ? "ring-2" : "ring-1", ringCls)}
          style={{ width: stBox, height: stBox }}
        >
          <StatusMark state={status.state} size="sm" awaiting={status.awaiting} finished={status.finished} waiting={status.waiting} />
        </span>
      )}

      {remote && !status && <RemoteSignal size={size} />}

      {engine && <HostingEngineBadge engine={engine} size={badge} ring={ring} decorative className="absolute -right-1 -bottom-0.5 z-10" />}
    </span>
  );
}

export function HostingEngineBadge({
  engine,
  size = 12,
  ring = "page",
  decorative = true,
  className,
}: {
  engine: HostingEngineBadgeInfo;
  size?: number;
  ring?: CodingAgentAvatarRing;
  decorative?: boolean;
  className?: string;
}) {
  const spec = engine.kind === "custom" ? undefined : BADGES[engine.kind];
  const color = spec ? spec.color : "var(--engine-custom)";
  const cutout = RING[ring][2];
  const halo = `drop-shadow(0 0 1.25px ${cutout}) drop-shadow(0 0 0.6px ${cutout})`;
  const a11y = decorative ? { "aria-hidden": true as const } : { role: "img" as const, "aria-label": engine.name, title: engine.name };
  const mask = spec ? `url("${spec.src}") center / contain no-repeat` : undefined;

  return (
    <span
      {...a11y}
      data-engine-badge={engine.id}
      data-engine-kind={engine.kind}
      className={cx("inline-flex shrink-0 items-center justify-center", className)}
      style={{ width: size, height: size, filter: halo }}
    >
      {mask ? (
        <span
          aria-hidden
          className="block size-full"
          style={{ backgroundColor: color, mask, WebkitMask: mask }}
        />
      ) : (
        <span
          aria-hidden
          className="font-bold leading-none"
          style={{ color, fontSize: Math.max(8, Math.round(size * 0.85)) }}
        >
          {engine.letter}
        </span>
      )}
    </span>
  );
}
