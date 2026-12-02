// Small parts of a meeting recorded in this browser (docs/web/web.md "Meetings"): its clock, and which sound sources
// this browser can record.
import type { MeetingSource } from "./recorder-audio";

/** 03:12, then 1:03:12 past an hour. */
export function liveClock(ms: number): string {
  const all = Math.max(0, Math.floor(ms / 1000));
  const h = Math.floor(all / 3600);
  const two = (n: number) => String(n).padStart(2, "0");
  const rest = `${two(Math.floor((all % 3600) / 60))}:${two(all % 60)}`;
  return h ? `${h}:${rest}` : rest;
}

/** Which sources can be recorded here: the microphone wherever there is one; a tab's or the screen's sound only in
 *  Chrome and Edge (Safari and Firefox share no sound), and not yet in the desktop app (its main process has no
 *  screen-share handler). */
export function sourceSupport(nav: Navigator | undefined = typeof navigator === "undefined" ? undefined : navigator, desktop = typeof window !== "undefined" && Boolean(window.personaDesktop)): Record<MeetingSource, boolean> {
  const md = nav?.mediaDevices;
  const mic = Boolean(md && typeof md.getUserMedia === "function");
  const share = Boolean(md && typeof md.getDisplayMedia === "function") && /Chrome\/|Edg\//.test(nav?.userAgent ?? "") && !desktop;
  return { mic, tab: share, screen: share };
}
