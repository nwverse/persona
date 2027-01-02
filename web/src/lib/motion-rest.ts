// Loop animations rest while nobody is watching the page. A running loop (a spinner, the working shimmer, a breathing
// dot) keeps the browser drawing every display frame, and on a laptop that frame loop, not the page's script, is what
// drains the battery: profiled with web/e2e/energy-profile.mjs, an idle conversation with working Agents spent ~97% of
// its CPU and GPU time drawing loops (#53206). So the loops pause
//   - at once when the tab is hidden,
//   - AWAY_REST_MS after the window loses the focus, unless the pointer moves over it,
//   - IDLE_REST_MS after the last input while the page is shown and focused,
// and play again, from where they stopped, at the next input, focus or showing. Only loops pause (infinite iterations):
// an element coming in or leaving finishes its one-off animation, so nothing is left half drawn. What a loop says
// stays on screen while it rests: the arc, the dot and the words keep their shape and color, only the motion stops.
// Web Animations started while resting (views/assistant/face-motion.ts) pass through `restIfResting()` (a new one is
// "running" with a pending play, and pause() wins over it); CSS loops that start while resting pause on their
// `animationstart`. A busy loop a control already holds in CSS when the rest begins is held by styles.css's
// `:root[data-motion-rest] .busy-motion` rule, so letting it go mid-rest does not start it.

export const AWAY_REST_MS = 10_000;
export const IDLE_REST_MS = 60_000;

const INPUTS = ["pointermove", "pointerdown", "keydown", "wheel", "touchstart"] as const;

export interface MotionRestHost {
  now(): number;
  hidden(): boolean;
  focused(): boolean;
  setTimer(fn: () => void, ms: number): unknown;
  clearTimer(id: unknown): void;
  /** Pause (`true`) or play again (`false`) the page's loops. */
  apply(rest: boolean): void;
}

export interface MotionRest {
  resting(): boolean;
  /** An input, focus or showing: wake at once and restart the wait. */
  activity(): void;
  /** The window lost the focus: loops still playing rest AWAY_REST_MS later; resting ones stay resting. */
  blurred(): void;
  /** The tab was hidden or shown, or the window got the focus: shown, the loops play again. */
  pageChanged(): void;
  dispose(): void;
}

/** The rest clock: one timer at a time, re-armed only when it fires, so a moving pointer costs a timestamp. */
export function createMotionRest(host: MotionRestHost): MotionRest {
  let rest = false;
  let last = host.now();
  let timer: unknown;
  const set = (next: boolean) => {
    if (next === rest) return;
    rest = next;
    host.apply(rest);
  };
  const wait = () => (host.focused() ? IDLE_REST_MS : AWAY_REST_MS);
  const clear = () => {
    if (timer !== undefined) host.clearTimer(timer);
    timer = undefined;
  };
  const arm = () => {
    clear();
    if (rest) return;
    if (host.hidden()) return set(true);
    const left = last + wait() - host.now();
    if (left <= 0) return set(true);
    timer = host.setTimer(() => { timer = undefined; arm(); }, left);
  };
  arm();
  return {
    resting: () => rest,
    activity() {
      last = host.now();
      if (host.hidden()) return;
      set(false);
      if (timer === undefined) arm();
    },
    blurred() {
      if (!rest) last = host.now(); // leaving is the last input; a page already resting has nobody to wake it for
      arm();
    },
    pageChanged() {
      if (!host.hidden()) {
        last = host.now();
        set(false);
      }
      arm();
    },
    dispose: clear,
  };
}

const isLoop = (a: Animation) => a.effect?.getComputedTiming?.().iterations === Infinity;

/** Pauses and plays the document's loops, remembering which ones it paused so a loop paused for another reason
 *  (a control's own pause) is left alone. */
export function documentLoops(doc: Document) {
  let paused = new Set<Animation>();
  const pause = (list: Animation[]) => {
    for (const a of list) {
      if (a.playState !== "running" || !isLoop(a)) continue;
      a.pause();
      paused.add(a);
    }
  };
  return {
    apply(rest: boolean) {
      if (typeof doc.getAnimations !== "function") return;
      if (rest) return pause(doc.getAnimations());
      const list = paused;
      paused = new Set();
      for (const a of list) if (a.playState === "paused") a.play();
    },
    /** A CSS loop that started while resting. */
    started(target: EventTarget | null) {
      if (target instanceof Element && typeof target.getAnimations === "function") pause(target.getAnimations());
    },
    /** Script loops that started while resting. */
    pause,
  };
}

let page: MotionRest | undefined;
let pageLoops: ReturnType<typeof documentLoops> | undefined;

/** Script loops (Web Animations) just started: they rest with the others when the page rests now, and play with them. */
export function restIfResting(list: Animation[]): void {
  if (page?.resting()) pageLoops?.pause(list);
}

/** Starts the page's rest clock once. */
export function startMotionRest(win: Window = window): void {
  if (page) return;
  const doc = win.document;
  const loops = (pageLoops = documentLoops(doc));
  let blurred = !doc.hasFocus();
  page = createMotionRest({
    now: () => Date.now(),
    hidden: () => doc.visibilityState === "hidden",
    focused: () => !blurred || doc.hasFocus(),
    setTimer: (fn, ms) => win.setTimeout(fn, ms),
    clearTimer: (id) => win.clearTimeout(id as number),
    apply: (rest) => {
      if (rest) doc.documentElement.dataset.motionRest = "";
      else delete doc.documentElement.dataset.motionRest;
      loops.apply(rest);
    },
  });
  const activity = () => page?.activity();
  for (const type of INPUTS) win.addEventListener(type, activity, { capture: true, passive: true });
  win.addEventListener("blur", () => { blurred = true; page?.blurred(); });
  win.addEventListener("focus", () => { blurred = false; page?.pageChanged(); });
  doc.addEventListener("visibilitychange", () => page?.pageChanged());
  doc.addEventListener("animationstart", (e) => { if (page?.resting()) loops.started(e.target); }, { capture: true });
}
