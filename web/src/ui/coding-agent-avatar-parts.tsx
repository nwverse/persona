// What a coding Agent's avatar draws once its tables are in (ui/CodingAgentAvatar.tsx, #18057): the model vendor's
// mark, the hosting engine's badge and the names both say. Loaded with the first avatar, not on every first screen.
import type { HostingEngineBadgeInfo, KnownHostingEngine } from "../lib/coding-agent-avatar";
import { AVATAR_RING, type CodingAgentAvatarRing } from "./CodingAgentAvatar";
import { cx } from "./atoms";
import { useMarkFailed } from "./mark-file";
import orcaBadge from "./engines/orca.svg?no-inline";
import herdrBadge from "./engines/herdr.svg?no-inline";
import herdrCoreBadge from "./engines/herdr-core.svg?no-inline";
import paseoBadge from "./engines/paseo.svg?no-inline";
import t3codeBadge from "./engines/t3code.svg?no-inline";
import cindyBadge from "./engines/cindy.svg?no-inline";
import ternBadge from "./engines/tern.svg?no-inline";
import rexBadge from "./engines/rex.svg?no-inline";
import botmuxBadge from "./engines/botmux.svg?no-inline";

export { codingAgentAvatarLabel, resolveCodingAgentAvatar, resolveHostingEngine } from "../lib/coding-agent-avatar";

// External ?no-inline SVG badges match AgentMark's asset pattern.
const BADGES: Record<KnownHostingEngine, string> = {
  orca: orcaBadge,
  herdr: herdrBadge,
  "herdr-core": herdrCoreBadge,
  paseo: paseoBadge,
  t3code: t3codeBadge,
  cindy: cindyBadge,
  tern: ternBadge,
  rex: rexBadge,
  botmux: botmuxBadge,
};

export function HostingEngineBadge({
  engine,
  size = 16,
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
  // a badge whose file cannot load draws the engine's letter, as a custom engine's does (ui/mark-file.ts)
  const file = engine.kind === "custom" ? undefined : BADGES[engine.kind];
  const src = useMarkFailed(file) ? undefined : file;
  const a11y = decorative ? { "aria-hidden": true as const } : { role: "img" as const, "aria-label": engine.name, title: engine.name };

  return (
    <span
      {...a11y}
      data-engine-badge={engine.id}
      data-engine-kind={engine.kind}
      className={cx("inline-flex shrink-0 items-center justify-center overflow-hidden rounded-full text-white", size >= 15 ? "ring-2" : "ring-1", AVATAR_RING[ring][0], className)}
      style={{ width: size, height: size, backgroundColor: src ? undefined : "var(--engine-custom)" }}
    >
      {src ? (
        <img src={src} alt="" aria-hidden width={size} height={size} className="block size-full" />
      ) : (
        <span aria-hidden className="font-bold leading-none" style={{ fontSize: Math.max(7, Math.round(size * 0.58)) }}>{engine.letter}</span>
      )}
    </span>
  );
}
