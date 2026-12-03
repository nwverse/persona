// A panel beside the page opening and closing smoothly however busy the page is (docs/web/web.md "Panel motion"; the
// owner, 2026-12-02). While it moves, the panel floats over the page instead of taking its room, so the page is not laid
// out again on any frame of it: the parts of the page that will move (or have moved) because of the panel slide along
// in transforms, and the page takes its new layout once, where the motion rests (open) or starts (close). Only
// transforms and opacity are animated (Web Animations, the compositor's: a long reply streaming in does not stall
// them), on a lightly damped spring; a motion stopped halfway turns back from where it is drawn. What the panel shows is
// mounted and laid out before it moves (its first frame may take long, the motion never skips because of it).
//
// The page's moving parts are found, not marked: the outermost boxes of the page that keep their size but change
// place between the two layouts (a centered chat column, a header's trailing buttons). A box that changes size (a full-
// width scroller, a column that rewraps) is looked into instead, to a depth and a count; past them, it just takes its
// new layout where the page does.
import { EASE } from "./atoms";
import { prefersReducedMotion } from "./stream/motion";

/** How long the spring takes to settle when a panel opens, and how long one takes to go. */
export const PANEL_OPEN_MS = 380;
export const PANEL_CLOSE_MS = 260;
/** The longest a panel waits off screen for what it shows (a part loaded on first use) before it moves anyway. */
export const PANEL_WAIT_MS = 500;
/** Easing out of the way: quick at first, no overshoot. */
const CLOSE_EASE = "cubic-bezier(0.32, 0.72, 0, 1)";

const springs = new Map<string, string>();
/** A lightly damped spring (ζ `zeta`, settling in about `ms`) as a CSS linear() curve; the house ease where the browser
 *  has no linear(). */
export function springEase(ms = PANEL_OPEN_MS, zeta = 0.8): string {
  const key = `${ms}/${zeta}`;
  const known = springs.get(key);
  if (known) return known;
  let curve = EASE;
  if (typeof CSS !== "undefined" && CSS.supports?.("transition-timing-function", "linear(0, 1)")) {
    const w = (2 * Math.PI) / ((ms / 1000) * 1.18), wd = w * Math.sqrt(1 - zeta * zeta);
    const at = (t: number) => 1 - Math.exp(-zeta * w * t) * (Math.cos(wd * t) + ((zeta * w) / wd) * Math.sin(wd * t));
    const n = 40;
    curve = `linear(${Array.from({ length: n + 1 }, (_, i) => (i === n ? "1" : at((i / n) * (ms / 1000)).toFixed(4))).join(", ")})`;
  }
  springs.set(key, curve);
  return curve;
}

/** Whether things move at all here (no Web Animations in tests, or the reader asked for less motion). */
export const canMove = (el: Element | null | undefined): el is HTMLElement =>
  Boolean(el && typeof (el as HTMLElement).animate === "function" && !prefersReducedMotion());

/** One moving part of the page: where it is drawn in the layout without the panel's room taken (`x`, `y` from where
 *  the layout with it puts it). */
export interface Follower {
  el: HTMLElement;
  dx: number;
  dy: number;
}

type Box = Pick<DOMRect, "left" | "top" | "width" | "height">;
const same = (a: number, b: number) => Math.abs(a - b) < 0.5;

/** An element's children as boxes: one drawn as its children (`display: contents`, a header's group of buttons) is
 *  looked through. */
function boxed(el: Element, out: HTMLElement[] = []): HTMLElement[] {
  for (const child of el.children) {
    if (!(child instanceof HTMLElement)) continue;
    if (getComputedStyle(child).display === "contents") boxed(child, out);
    else out.push(child);
  }
  return out;
}

/**
 * The page's parts that move when `change` lays it out again: read before and after it (layouts, no paint between),
 * leaving the page as `change` left it. `dx`/`dy` take a part from where it was to where it is now.
 */
export function followersOf(page: HTMLElement, change: () => void, depth = 11, most = 48, read: (el: HTMLElement) => Box = (el) => el.getBoundingClientRect()): Follower[] {
  const before = new Map<HTMLElement, Box>();
  // breadth first, so a busy subtree cannot use up the count before the page's other parts are seen
  let level: HTMLElement[] = [page];
  for (let d = 0; d < depth && level.length && before.size < most * 8; d++) {
    const next: HTMLElement[] = [];
    for (const parent of level) {
      for (const child of boxed(parent)) {
        if (before.size >= most * 8) continue;
        const box = read(child);
        if (!box.width && !box.height) continue;
        before.set(child, box);
        next.push(child);
      }
    }
    level = next;
  }
  change();
  const out: Follower[] = [];
  const moved = (el: HTMLElement) => {
    const style = getComputedStyle(el);
    const set = (v: string | undefined) => Boolean(v) && v !== "none";
    return set(style.transform) || set(style.translate) || style.position === "fixed";
  };
  const visit = (parent: HTMLElement) => {
    for (const child of boxed(parent)) {
      if (out.length >= most) continue;
      const was = before.get(child);
      if (!was) continue;
      const now = read(child);
      const dx = was.left - now.left, dy = was.top - now.top;
      if (!same(was.width, now.width) || !same(was.height, now.height)) {
        // one edge kept, the other moved (a full-width scroller, a header): its parts may keep their size and move
        // on their own; both edges moved (a centered column the panel narrows): it follows by its start, where
        // reading starts, and takes its new width (its lines' new wrap) where the page takes its layout
        const bothMoved = !same(dx, 0) && !same(was.left + was.width, now.left + now.width);
        // (across only: its new height is its lines' new wrap, not a move, and a chat held at its end keeps its end)
        if (bothMoved && !moved(child)) out.push({ el: child, dx, dy: 0 });
        else visit(child);
        continue;
      }
      if (same(dx, 0) && same(dy, 0)) continue; // stays where it is, and all in it
      // something of its own already drawn moved (a centered banner's translate, a list row's transform): its parts
      // move instead, so its own stays as it is
      if (moved(child)) {
        visit(child);
        continue;
      }
      out.push({ el: child, dx, dy });
    }
  };
  visit(page);
  return out;
}

/** Where a running motion draws `el` now, as a translation (0, 0 when nothing moves it). */
export function drawnShift(el: HTMLElement): [number, number] {
  const m = getComputedStyle(el).transform;
  if (!m || m === "none") return [0, 0];
  const v = /matrix(3d)?\(([^)]*)\)/.exec(m)?.[2].split(",").map(Number);
  if (!v) return [0, 0];
  return v.length === 16 ? [v[12], v[13]] : [v[4], v[5]];
}

const shift = (x: number, y = 0) => `translate(${x.toFixed(2)}px, ${y.toFixed(2)}px)`;

export interface PanelMotionParts {
  /** The panel: in the page's flow at rest, floating over it while it moves. */
  panel: HTMLElement;
  /** The page beside it whose parts slide along (none: the panel moves over the page, as on a narrow screen). */
  page?: HTMLElement | null;
  /** The side it comes from. */
  side: "left" | "right";
  /** Takes the panel out of the page's flow (true: over it, the page laid out without its room) or puts it back;
   *  `keep` false: only to read the layout the other way, undone before anything is drawn. */
  float: (over: boolean, keep: boolean) => void;
}

/**
 * A panel's motion: `open` after it was mounted floating (its first frame), `close` before it goes. Each turns back
 * a motion still running. Without Web Animations or with reduced motion, the panel just takes or leaves its place.
 */
export function panelMotion(parts: PanelMotionParts) {
  const { panel, side, float } = parts;
  let running: Animation[] = [];
  let followers: Follower[] = [];
  let floating = true;
  let turn = 0;

  // the panel's way off screen: its width and the gap to the window's edge
  const away = () => {
    const box = panel.getBoundingClientRect();
    const out = side === "right" ? innerWidth - box.left : box.right;
    return side === "right" ? out : -out;
  };
  /** Stops what moves, keeping each part where it is drawn; returns those places. */
  const halt = () => {
    const at = new Map<HTMLElement, [number, number]>();
    for (const el of [panel, ...followers.map((f) => f.el)]) at.set(el, drawnShift(el));
    for (const a of running) a.cancel();
    running = [];
    return at;
  };
  const run = (el: HTMLElement, from: string, to: string, ms: number, easing: string) =>
    running.push(el.animate([{ transform: from }, { transform: to }], { duration: ms, easing, fill: "forwards" }));
  const settle = (mine: number, then: () => void) => {
    const these = running;
    void Promise.all(these.map((a) => a.finished)).then(() => {
      if (mine !== turn) return;
      then();
      for (const a of these) a.cancel();
      running = [];
    }, () => {});
  };
  const setFloat = (over: boolean) => {
    floating = over;
    float(over, true);
  };

  return {
    /** Opens: the panel comes in over the page, the page's parts slide to where they go, the page takes its layout.
     *  `ready`: what it shows is still coming (a part loaded on first use); it waits off screen for it, a while. */
    open(ready?: Promise<unknown>) {
      const mine = ++turn;
      if (!canMove(panel)) {
        setFloat(false);
        return;
      }
      const at = halt();
      const page = parts.page;
      // where the page's parts go: its layout with the panel's room taken, read and then undone
      followers = page && floating
        ? followersOf(page, () => float(false, false)).map((f) => ({ ...f, dx: -f.dx, dy: -f.dy }))
        : [];
      if (page && floating) float(true, false);
      const spring = springEase();
      const [px] = at.get(panel) ?? [0, 0];
      run(panel, shift(px || away()), "none", PANEL_OPEN_MS, spring);
      for (const f of followers) {
        const [x, y] = at.get(f.el) ?? [0, 0];
        run(f.el, shift(x, y), shift(f.dx, f.dy), PANEL_OPEN_MS, spring);
      }
      if (ready) {
        // drawn where it starts, held there until what it shows is in (its long first frame then comes before any
        // motion, never in the middle of one)
        const these = running;
        for (const a of these) a.pause();
        void Promise.race([ready, new Promise((done) => setTimeout(done, PANEL_WAIT_MS))]).then(() => {
          if (mine === turn) for (const a of these) a.play();
        });
      }
      settle(mine, () => {
        setFloat(false);
        followers = [];
      });
    },
    /** Closes: the page takes its layout without the panel at once, its parts slide back from where they were drawn,
     *  the panel goes; then `done`. */
    close(done: () => void) {
      const mine = ++turn;
      if (!canMove(panel)) {
        done();
        return;
      }
      const at = halt();
      const page = parts.page;
      if (!floating) {
        followers = page ? followersOf(page, () => setFloat(true)) : [];
        if (!page) setFloat(true);
      }
      for (const f of followers) {
        const [x, y] = at.get(f.el) ?? [f.dx, f.dy];
        run(f.el, shift(x, y), "none", PANEL_CLOSE_MS, CLOSE_EASE);
      }
      const [px] = at.get(panel) ?? [0, 0];
      run(panel, shift(px), shift(away()), PANEL_CLOSE_MS, CLOSE_EASE);
      settle(mine, () => {
        followers = [];
        done();
      });
    },
    /** Ends any motion at once (the panel went away some other way). */
    stop() {
      ++turn;
      for (const a of running) a.cancel();
      running = [];
      followers = [];
    },
  };
}

export type PanelMotion = ReturnType<typeof panelMotion>;
