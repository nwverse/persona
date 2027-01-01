// A game controller as the six keys (Gamepad API, standard mapping): the D-pad or the left stick moves, the bottom face
// button confirms, the right one goes back. A controller sends no events, it has to be read: that happens only while one
// is connected and the page is in front, and stops entirely otherwise.
import type { PressEvent, RemoteKey } from "./remote-nav-model";

/** What is read of a controller, so the rules are tested with plain objects. */
export interface PadLike {
  index: number;
  connected: boolean;
  mapping: string;
  axes: readonly number[];
  buttons: readonly { pressed: boolean }[];
}

/** Holding a direction repeats like a key does: after a pause, then steadily. */
export const REPEAT_AFTER_MS = 450;
export const REPEAT_EVERY_MS = 110;
/** The stick counts past the first value and lets go below the second, so resting near the edge does not flicker. */
export const STICK_ON = 0.55;
export const STICK_OFF = 0.35;

interface Hold {
  next: number;
  /** Already down when reading began (the press that woke the controller, or one begun on another page): never counts. */
  ignored: boolean;
}
export type PadState = Readonly<Partial<Record<RemoteKey, Hold>>>;
export type PadEvent = PressEvent & { type: "down" | "up" };

/** Where each key is in the standard mapping's `buttons`. Back is read first: of two pressed at once it is the safe one. */
const STANDARD: Readonly<Record<RemoteKey, number>> = { back: 1, confirm: 0, up: 12, down: 13, left: 14, right: 15 };
const KEYS = Object.keys(STANDARD) as RemoteKey[];

/** The keys held on all controllers together. A controller without the standard mapping is left alone: its button 0 may
 *  be anything. */
export function padKeys(pads: readonly (PadLike | null)[], was: PadState): Set<RemoteKey> {
  const on = new Set<RemoteKey>();
  for (const pad of pads) {
    if (!pad?.connected || pad.mapping !== "standard") continue;
    for (const key of KEYS) if (pad.buttons[STANDARD[key]]?.pressed) on.add(key);
    const [x = 0, y = 0] = pad.axes;
    const sideways = Math.abs(x) >= Math.abs(y);
    const key: RemoteKey = sideways ? (x < 0 ? "left" : "right") : y < 0 ? "up" : "down";
    if (Math.abs(sideways ? x : y) >= (was[key] ? STICK_OFF : STICK_ON)) on.add(key);
  }
  return on;
}

/** One reading: what changed since the last one, as presses. `begin` is the first reading after a pause. */
export function readPads(was: PadState, pads: readonly (PadLike | null)[], at: number, begin = false): { state: PadState; events: PadEvent[] } {
  const on = padKeys(pads, was);
  const state: Partial<Record<RemoteKey, Hold>> = {};
  const events: PadEvent[] = [];
  for (const key of KEYS) {
    const held = was[key];
    if (!on.has(key)) {
      if (held && !held.ignored) events.push({ type: "up", key, at, by: "pad" });
      continue;
    }
    if (!held) {
      state[key] = { next: at + REPEAT_AFTER_MS, ignored: begin };
      if (!begin) events.push({ type: "down", key, at, by: "pad" });
    } else if (!held.ignored && at >= held.next) {
      state[key] = { next: at + REPEAT_EVERY_MS, ignored: false };
      events.push({ type: "down", key, at, by: "pad", repeat: true });
    } else state[key] = held;
  }
  return { state, events };
}

/** Reads the controllers while there is one and the page is in front. Returns what stops it for good. */
export function watchPads(on: (e: PadEvent) => void): () => void {
  if (typeof navigator.getGamepads !== "function") return () => {};
  let state: PadState = {};
  let frame = 0;
  let begin = true;
  const some = () => navigator.getGamepads().some((p) => p?.connected);
  const front = () => document.visibilityState === "visible" && document.hasFocus();
  const read = () => {
    frame = 0;
    if (!front() || !some()) return stop();
    const out = readPads(state, navigator.getGamepads(), performance.now(), begin);
    begin = false;
    state = out.state;
    frame = requestAnimationFrame(read);
    for (const e of out.events) on(e);
  };
  const stop = () => {
    cancelAnimationFrame(frame);
    frame = 0;
    begin = true;
    for (const key of KEYS) if (state[key] && !state[key]!.ignored) on({ type: "up", key, at: performance.now(), by: "pad" });
    state = {};
  };
  const turn = () => {
    if (!front() || !some()) stop();
    else frame ||= requestAnimationFrame(read);
  };
  const events = ["gamepadconnected", "gamepaddisconnected", "focus", "blur"] as const;
  events.forEach((e) => addEventListener(e, turn));
  document.addEventListener("visibilitychange", turn);
  turn();
  return () => {
    events.forEach((e) => removeEventListener(e, turn));
    document.removeEventListener("visibilitychange", turn);
    cancelAnimationFrame(frame);
  };
}
