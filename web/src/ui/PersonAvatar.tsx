import { useState } from "react";
import { firstCharacter } from "../lib/first-character";
import { withToken } from "../lib/inbox";
import { useSignedURL } from "../lib/url-sign";

const MONO_TONES = [
  { key: "accent", color: "var(--accent-ink)", background: "var(--accent-tint)" },
  { key: "green", color: "var(--green)", background: "var(--green-tint)" },
  { key: "neutral", color: "var(--ink-2)", background: "var(--field)" },
] as const;

function nameHash(name: string): number {
  let h = 0;
  for (const ch of name) h = (h * 31 + (ch.codePointAt(0) ?? 0)) | 0;
  return Math.abs(h);
}

function avatarSizePx(size: number): number {
  return Math.ceil(size * (globalThis.devicePixelRatio || 1));
}

export function PersonAvatar({ name, avatarURL, size = 16 }: { name: string; avatarURL?: string; size?: number }) {
  const safePath = avatarURL?.startsWith("/api/v1/avatars/")
    ? `${avatarURL}${avatarURL.includes("?") ? "&" : "?"}size=${avatarSizePx(size)}`
    : undefined;
  const signedSrc = useSignedURL(safePath ? withToken(safePath) : undefined);
  const [failed, setFailed] = useState<string>();
  const style = { width: size, height: size };
  if (safePath && signedSrc && failed !== safePath) {
    return (
      <img
        src={signedSrc}
        alt=""
        width={size}
        height={size}
        onError={() => setFailed(safePath)}
        className="person-pill-avatar inline-block shrink-0 rounded-full object-cover shadow-hairline"
        style={style}
      />
    );
  }
  const initial = (firstCharacter(name) || "?").toUpperCase();
  const tone = MONO_TONES[nameHash(name) % MONO_TONES.length];
  return (
    <span
      aria-hidden="true"
      data-person-mono={tone.key}
      className="person-pill-avatar person-pill-mono inline-flex shrink-0 items-center justify-center rounded-full font-semibold select-none"
      style={{ ...style, fontSize: Math.max(9, Math.round(size * 0.58)), lineHeight: 1, color: tone.color, background: tone.background }}
    >
      {initial}
    </span>
  );
}
