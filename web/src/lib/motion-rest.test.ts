import { readFileSync } from "node:fs";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AWAY_REST_MS, createMotionRest, documentLoops, IDLE_REST_MS } from "./motion-rest";

afterEach(() => vi.useRealTimers());

function page(start: { hidden?: boolean; focused?: boolean } = {}) {
  const env = { hidden: start.hidden ?? false, focused: start.focused ?? true };
  const applied: boolean[] = [];
  const rest = createMotionRest({
    now: () => Date.now(),
    hidden: () => env.hidden,
    focused: () => env.focused,
    setTimer: (fn, ms) => setTimeout(fn, ms),
    clearTimer: (id) => clearTimeout(id as ReturnType<typeof setTimeout>),
    apply: (r) => applied.push(r),
  });
  return { env, applied, rest };
}

describe("motion rest clock", () => {
  it("rests after a minute without input on a shown, focused page and wakes at the next input", () => {
    vi.useFakeTimers();
    const { rest, applied } = page();
    vi.advanceTimersByTime(IDLE_REST_MS - 1);
    expect(rest.resting()).toBe(false);
    vi.advanceTimersByTime(1);
    expect(rest.resting()).toBe(true);
    expect(applied).toEqual([true]);
    rest.activity();
    expect(rest.resting()).toBe(false);
    expect(applied).toEqual([true, false]);
    vi.advanceTimersByTime(IDLE_REST_MS);
    expect(rest.resting()).toBe(true);
    rest.dispose();
  });

  it("keeps one timer however often the pointer moves, and counts the wait from the last input", () => {
    vi.useFakeTimers();
    const { rest } = page();
    for (let i = 0; i < 50; i++) {
      vi.advanceTimersByTime(1_000);
      rest.activity();
      expect(vi.getTimerCount()).toBe(1);
    }
    vi.advanceTimersByTime(IDLE_REST_MS - 1);
    expect(rest.resting()).toBe(false);
    vi.advanceTimersByTime(1);
    expect(rest.resting()).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
  });

  it("rests at once when hidden, with no timer left, and wakes when shown", () => {
    vi.useFakeTimers();
    const { rest, env } = page();
    env.hidden = true;
    rest.pageChanged();
    expect(rest.resting()).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
    rest.activity(); // a hidden page gets no real input; nothing wakes it but showing it
    expect(rest.resting()).toBe(true);
    env.hidden = false;
    rest.pageChanged();
    expect(rest.resting()).toBe(false);
    expect(vi.getTimerCount()).toBe(1);
  });

  it("rests ten seconds after the window loses the focus unless the pointer moves over it", () => {
    vi.useFakeTimers();
    const { rest, env } = page();
    vi.advanceTimersByTime(30_000);
    env.focused = false;
    rest.blurred();
    vi.advanceTimersByTime(AWAY_REST_MS - 1);
    expect(rest.resting()).toBe(false);
    rest.activity(); // hovering the unfocused window
    vi.advanceTimersByTime(AWAY_REST_MS - 1);
    expect(rest.resting()).toBe(false);
    vi.advanceTimersByTime(1);
    expect(rest.resting()).toBe(true);
    env.focused = true;
    rest.pageChanged();
    expect(rest.resting()).toBe(false);
  });

  it("keeps resting loops paused when the window then loses the focus", () => {
    vi.useFakeTimers();
    const { rest, env, applied } = page();
    vi.advanceTimersByTime(IDLE_REST_MS);
    expect(rest.resting()).toBe(true);
    env.focused = false;
    rest.blurred();
    expect(rest.resting()).toBe(true);
    expect(applied).toEqual([true]);
    expect(vi.getTimerCount()).toBe(0);
    env.focused = true;
    rest.pageChanged(); // focus comes back: play
    expect(rest.resting()).toBe(false);
  });

  it("starts resting on a page opened hidden", () => {
    vi.useFakeTimers();
    expect(page({ hidden: true }).rest.resting()).toBe(true);
  });
});

function fakeAnimation(iterations: number, playState: AnimationPlayState = "running") {
  const a = {
    playState,
    effect: { getComputedTiming: () => ({ iterations }) },
    pause: vi.fn(() => { a.playState = "paused"; }),
    play: vi.fn(() => { a.playState = "running"; }),
  };
  return a;
}

describe("document loops", () => {
  it("pauses only running loops and plays again only those it paused", () => {
    const loop = fakeAnimation(Infinity);
    const entrance = fakeAnimation(1);
    const heldByControl = fakeAnimation(Infinity, "paused");
    const doc = { getAnimations: () => [loop, entrance, heldByControl] } as unknown as Document;
    const loops = documentLoops(doc);
    loops.apply(true);
    expect(loop.pause).toHaveBeenCalledTimes(1);
    expect(entrance.pause).not.toHaveBeenCalled();
    expect(heldByControl.pause).not.toHaveBeenCalled();
    loops.apply(false);
    expect(loop.play).toHaveBeenCalledTimes(1);
    expect(heldByControl.play).not.toHaveBeenCalled();
    loops.apply(false);
    expect(loop.play).toHaveBeenCalledTimes(1);
  });

  it("pauses loops that start while resting and plays them with the rest", () => {
    const doc = { getAnimations: () => [] } as unknown as Document;
    const loops = documentLoops(doc);
    loops.apply(true);
    const late = fakeAnimation(Infinity);
    loops.pause([late as unknown as Animation]);
    expect(late.playState).toBe("paused");
    loops.apply(false);
    expect(late.playState).toBe("running");
  });
});

describe("loops the script cannot see", () => {
  it("pauses a Web Animation whose play is still pending: it reports running", () => {
    const doc = { getAnimations: () => [] } as unknown as Document;
    const loops = documentLoops(doc);
    loops.apply(true);
    const fresh = Object.assign(fakeAnimation(Infinity), { pending: true }); // el.animate() just returned
    loops.pause([fresh as unknown as Animation]);
    expect(fresh.pause).toHaveBeenCalledTimes(1);
    loops.apply(false);
    expect(fresh.play).toHaveBeenCalledTimes(1);
  });

  it("holds busy loops in CSS while resting, for one a control releases mid-rest", () => {
    const css = readFileSync(new URL("../styles.css", import.meta.url), "utf8");
    expect(css).toContain(":root[data-motion-rest] .busy-motion, :root[data-motion-rest] .busy-motion::before, :root[data-motion-rest] .busy-motion::after { animation-play-state: paused !important; }");
  });
});
