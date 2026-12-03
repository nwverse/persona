// Settings › Devices › Connect a new device (#2731): a one-time pairing code from the hub (POST /api/v1/auth/pair-codes,
// docs/protocol/protocol.md "Temporary pairing"), the page address its browser sign-in link opens, and the device that used it.
import { advertisedHTTPSAddresses, type HubAddresses } from "./hub-addresses";

export interface QRImage {
  size: number;
  rows: string[];
}

export interface PairCodeReply {
  token: string;
  expires_at: string;
  pair_url: string;
  /** The QR code of pair_url; an older hub leaves it out. */
  qr?: QRImage;
  /** <page address>#token=…, asked for with {"web"}: opening it signs a browser in (lib/auth.ts takeToken). */
  web_url?: string;
  web_qr?: QRImage;
}

/** The root of this page for the sign-in link: the origin and the sub-path the hub serves the page under. */
export function webBase(origin: string, base: string): string {
  return `${origin}${base}/`;
}

/** A headset's private gateway is reachable only there. The invitation uses a browser address the hub advertises. */
export function invitationWebBase(hub: HubAddresses): string | undefined {
  const url = advertisedHTTPSAddresses(hub).find((u) => !loopbackOnly(u.origin) && !u.search && !u.hash);
  return url && webBase(url.origin, url.pathname.replace(/\/+$/, ""));
}

/** The web link and its rendered QR are valid only for the requested address and this one-time code. */
export function headsetInvitation(reply: PairCodeReply, web: string | undefined): PairCodeReply {
  if (web && reply.web_url?.startsWith(web + "#") && reply.token?.startsWith("jp_")) {
    const fragment = new URLSearchParams(reply.web_url.slice(web.length + 1));
    if (fragment.get("token") === reply.token) return reply;
  }
  return { ...reply, web_url: undefined, web_qr: undefined };
}
/** Whether only this computer can open the origin: a link to it does nothing on another device. */
export function loopbackOnly(origin: string): boolean {
  let host: string;
  try {
    host = new URL(origin).hostname.replace(/\.$/, "");
  } catch {
    return false;
  }
  return host === "localhost" || host.endsWith(".localhost") || host === "[::1]" || /^127\./.test(host)
    || host === "0.0.0.0" || host === "[::]" || /^\[::ffff:7f[0-9a-f]{2}:/.test(host);
}

/** Whole seconds the code has left at `now` (ms); 0 once it has expired or when the time cannot be read. */
export function secondsLeft(expiresAt: string, now: number): number {
  const at = Date.parse(expiresAt);
  return Number.isFinite(at) ? Math.max(0, Math.ceil((at - now) / 1000)) : 0;
}

/** m:ss, for the countdown. */
export function clock(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

/** The device that paired with the code: a credential in use that was not there when the code was made. */
export function pairedDevice<T extends { id: string; revoked_at?: string }>(before: ReadonlySet<string>, tokens: T[]): T | undefined {
  return tokens.find((tok) => !tok.revoked_at && !before.has(tok.id));
}
