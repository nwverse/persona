// Shortcuts the local browser keeps for itself (#34991). noVNC stops every key press on the screen it can, so Tab,
// Ctrl+L, Ctrl+F and the like reach the remote desktop; but a browser never hands a page its own tab and window
// shortcuts (Ctrl+T / W / N, Ctrl+Tab, Ctrl+Shift+T; Cmd on a Mac): they open, close and switch this browser's tabs.
// Two ways past that: full screen with the Keyboard Lock API (Chromium browsers), which gives the page those keys too
// (holding Esc leaves), and, where there is no lock, the same shortcuts sent from a menu.

const XK_Shift_L = 0xffe1;
const XK_Control_L = 0xffe3;
/** What noVNC sends for Cmd (domkeytable.js: Meta → Super_L), which a Mac's Screen Sharing takes as Cmd. */
const XK_Super_L = 0xffeb;
const XK_Tab = 0xff09;

export type Chord = { id: string; shift?: boolean; keysym: number; key: string };

/** The browser's own tab and window shortcuts, in the order the menu lists them. */
export const CHORDS: Chord[] = [
  { id: "new-tab", keysym: 0x74, key: "T" },
  { id: "close-tab", keysym: 0x77, key: "W" },
  { id: "reopen-tab", shift: true, keysym: 0x54, key: "T" },
  { id: "next-tab", keysym: XK_Tab, key: "Tab" },
  { id: "previous-tab", shift: true, keysym: XK_Tab, key: "Tab" },
  { id: "new-window", keysym: 0x6e, key: "N" },
  { id: "address-bar", keysym: 0x6c, key: "L" },
];

/** The modifier of those shortcuts on the remote: Cmd on a Mac, Ctrl on a Linux desktop. */
export const chordModifier = (mac: boolean) => (mac ? XK_Super_L : XK_Control_L);

/** How a chord reads: "Ctrl+Shift+T" on Linux, "⇧⌘T" on a Mac. */
export function chordLabel(c: Chord, mac: boolean): string {
  if (mac) return `${c.shift ? "⇧" : ""}⌘${c.key === "Tab" ? "⇥" : c.key}`;
  return ["Ctrl", ...(c.shift ? ["Shift"] : []), c.key].join("+");
}

/** The key presses of a chord: modifiers down, the key, modifiers up in reverse. */
export function chordKeys(c: Chord, mac: boolean): { keysym: number; down?: boolean }[] {
  const mods = [chordModifier(mac), ...(c.shift ? [XK_Shift_L] : [])];
  return [...mods.map((m) => ({ keysym: m, down: true })), { keysym: c.keysym }, ...[...mods].reverse().map((m) => ({ keysym: m, down: false }))];
}

export function sendChord(rfb: { sendKey(keysym: number, code: string | null, down?: boolean): void }, c: Chord, mac: boolean): void {
  for (const k of chordKeys(c, mac)) rfb.sendKey(k.keysym, null, k.down);
}

type KeyboardLock = { lock?: (codes?: string[]) => Promise<void>; unlock?: () => void };

/** Whether this browser can hand the page its own shortcuts in full screen (the Keyboard Lock API). */
export function canLockKeyboard(nav: Navigator | undefined = typeof navigator === "undefined" ? undefined : navigator): boolean {
  return typeof (nav as (Navigator & { keyboard?: KeyboardLock }) | undefined)?.keyboard?.lock === "function";
}

/** Whether the page can go full screen at all. */
export function canFullscreen(el: Element | null | undefined): boolean {
  return !!el && typeof el.requestFullscreen === "function";
}

/** Full screen on `el` and, where the browser has it, every key to the page; "locked" when the shortcuts go too. Leaving
 *  full screen (Esc held, or the browser's own way) releases the lock by itself. */
export async function keyboardFullscreen(el: Element, nav: Navigator | undefined = typeof navigator === "undefined" ? undefined : navigator): Promise<"locked" | "fullscreen" | "failed"> {
  try {
    await el.requestFullscreen();
  } catch {
    return "failed";
  }
  const kb = (nav as (Navigator & { keyboard?: KeyboardLock }) | undefined)?.keyboard;
  if (!kb?.lock) return "fullscreen";
  try {
    await kb.lock();
    return "locked";
  } catch {
    return "fullscreen";
  }
}
