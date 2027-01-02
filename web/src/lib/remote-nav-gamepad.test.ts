// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { readPads, REPEAT_AFTER_MS, REPEAT_EVERY_MS, watchPads, type PadLike, type PadState } from "./remote-nav-gamepad";

const pad = (down: number[] = [], axes: number[] = [0, 0], more: Partial<PadLike> = {}): PadLike =>
  ({ index: 0, connected: true, mapping: "standard", axes, buttons: Array.from({ length: 17 }, (_, i) => ({ pressed: down.includes(i) })), ...more });

/** Feeds readings 16 ms apart and lists what came out as "down confirm", "down* up" (a repeat), "up up". */
function play(readings: PadLike[], from: PadState = {}) {
  let state = from;
  const out: string[] = [];
  readings.forEach((p, i) => {
    const r = readPads(state, [p], i * 16);
    state = r.state;
    out.push(...r.events.map((e) => `${e.type}${e.repeat ? "*" : ""} ${e.key}`));
  });
  return out;
}

describe("reading a controller", () => {
  it("has the D-pad, the bottom button and the right one as the six keys", () => {
    for (const [button, key] of [[12, "up"], [13, "down"], [14, "left"], [15, "right"], [0, "confirm"], [1, "back"]] as const) {
      expect(play([pad([button]), pad()])).toEqual([`down ${key}`, `up ${key}`]);
    }
    expect(play([pad([2]), pad([3]), pad([9])])).toEqual([]);
  });

  it("reads the left stick by its stronger side, without flicker at the edge", () => {
    expect(play([pad([], [0.2, -0.9]), pad()])).toEqual(["down up", "up up"]);
    expect(play([pad([], [0.5, 0])])).toEqual([]);
    expect(play([pad([], [0.6, 0]), pad([], [0.5, 0]), pad([], [0.6, 0]), pad([], [0.3, 0])])).toEqual(["down right", "up right"]);
  });

  it("repeats a held direction at a steady pace, and a held confirm only as repeats", () => {
    const readings = Math.ceil((REPEAT_AFTER_MS + 2.5 * REPEAT_EVERY_MS) / 16);
    expect(play(Array.from({ length: readings }, () => pad([13])))).toEqual(["down down", "down* down", "down* down", "down* down"]);
    expect(play(Array.from({ length: readings }, () => pad([0]))).filter((e) => e === "down confirm")).toHaveLength(1);
  });

  it("does not count what was already held when reading began", () => {
    const first = readPads({}, [pad([0])], 0, true);
    expect(first.events).toEqual([]);
    expect(readPads(first.state, [pad([0])], 5000).events).toEqual([]);
    const let_go = readPads(first.state, [pad()], 5016);
    expect(let_go.events).toEqual([]);
    expect(readPads(let_go.state, [pad([0])], 5032).events).toMatchObject([{ type: "down", key: "confirm" }]);
  });

  it("leaves a controller without the standard mapping alone", () => {
    expect(play([pad([0, 12], [0, 0], { mapping: "" }), pad([0], [0, 0], { connected: false })])).toEqual([]);
  });
});

describe("when it reads at all", () => {
  let frames: FrameRequestCallback[] = [];
  let pads: (PadLike | null)[] = [];
  let focused = true;
  const getGamepads = vi.fn(() => pads);
  const frame = () => frames.splice(0).forEach((f) => f(0));

  beforeEach(() => {
    frames = [];
    pads = [];
    focused = true;
    getGamepads.mockClear();
    Object.defineProperty(navigator, "getGamepads", { value: getGamepads, configurable: true });
    vi.spyOn(document, "hasFocus").mockImplementation(() => focused);
    vi.stubGlobal("requestAnimationFrame", (f: FrameRequestCallback) => frames.push(f));
    vi.stubGlobal("cancelAnimationFrame", () => { frames = []; });
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    delete (navigator as { getGamepads?: unknown }).getGamepads;
  });

  it("only with a controller connected and the page in front", () => {
    const on = vi.fn();
    const stop = watchPads(on);
    expect(frames).toHaveLength(0); // none connected
    pads = [pad()];
    dispatchEvent(new Event("gamepadconnected"));
    expect(frames).toHaveLength(1);
    frame();
    pads = [pad([13])];
    frame();
    expect(on).toHaveBeenLastCalledWith(expect.objectContaining({ type: "down", key: "down", by: "pad" }));
    focused = false;
    dispatchEvent(new Event("blur"));
    expect(frames).toHaveLength(0);
    expect(on).toHaveBeenLastCalledWith(expect.objectContaining({ type: "up", key: "down" }));
    const calls = on.mock.calls.length;
    focused = true;
    dispatchEvent(new Event("focus"));
    frame(); // still held from before: not a press
    frame();
    expect(on.mock.calls.length).toBe(calls);
    pads = [];
    dispatchEvent(new Event("gamepaddisconnected"));
    expect(frames).toHaveLength(0);
    pads = [pad()];
    dispatchEvent(new Event("gamepadconnected"));
    expect(frames).toHaveLength(1);
    stop();
    expect(frames).toHaveLength(0);
    dispatchEvent(new Event("gamepadconnected"));
    expect(frames).toHaveLength(0);
  });
});
