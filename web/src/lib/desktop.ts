// A Linux computer's own desktop over VNC (#18142, docs/extensions/computer-use.md "Linux desktops"): what the machine
// page and the live screen decide from the hub's `Machine.desktop`. No words here (lib/computer.ts re-exports it), so the
// live screen's first code (modules/screen-share) does not pull a catalog into the startup preload.

/** Where a VNC server listens by default (display :0): a Linux desktop that reports no port, and a Mac's Screen Sharing.
 *  A Linux desktop's own port comes from its node (desktopVNCPort; PERSONA_DESKTOP_VNC_PORT there). */
export const DEFAULT_VNC_PORT = 5900;

/**
 * A Linux computer's own desktop over VNC (#18142, docs/extensions/computer-use.md "Linux desktops"), as the hub reports
 * it in `Machine.desktop` while the screen-share module is on: what the node read of the RFB handshake on its loopback
 * (never a sign-in), and the port it greeted on (configurable on the computer, 5900 by default).
 */
export interface MachineDesktop {
  vnc: boolean;
  port?: number;
  version?: string;
  security_types?: number[];
  checked?: string;
}

/** The port the live screen's relay opens for a desktop (…/ports/{port}/connect): the reported one when it is a port. */
export function desktopVNCPort(d: Pick<MachineDesktop, "port"> | undefined): number {
  const p = d?.port;
  return typeof p === "number" && Number.isInteger(p) && p >= 1 && p <= 65535 ? p : DEFAULT_VNC_PORT;
}

/** The RFB security types the web's viewer (noVNC 1.7, `_isSupportedSecurityType`) signs in with: None, VNC
 *  Authentication, RA2ne, Tight, VeNCrypt, XVP, Apple Remote Desktop, MS-Logon II. */
export const WEB_SIGN_IN_TYPES: ReadonlySet<number> = new Set([1, 2, 6, 16, 19, 22, 30, 113]);

/** What a machine's page offers of its Linux desktop: nothing, how to set a server up, why it can't sign in, or VNC. */
export type DesktopEntry = "hidden" | "noServer" | "unsupported" | "vnc";

/**
 * The web's visibility decision for a Linux desktop, the iOS app's rules (DesktopSection.entry): VNC only for an online
 * computer whose VNC answered while the live screen (the screen-share module) is on, and which offered a sign-in this
 * viewer can do (none read: the viewer explains it). Offline, the module off, or no `desktop`: nothing.
 */
export function desktopEntry(m: { online: boolean; desktop?: MachineDesktop }, screenModule: boolean): DesktopEntry {
  const d = m.desktop;
  if (!screenModule || !m.online || !d) return "hidden";
  if (!d.vnc) return "noServer";
  const types = d.security_types ?? [];
  if (types.length > 0 && !types.some((x) => WEB_SIGN_IN_TYPES.has(x))) return "unsupported";
  return "vnc";
}

/** The machine's Linux desktop can be opened now (desktopEntry is vnc; the page asks about the module itself). */
export function showsDesktop(m: { online: boolean; desktop?: MachineDesktop }): boolean {
  return desktopEntry(m, true) === "vnc";
}
