import { describe, expect, it } from "vitest";
import cases from "../../../spec/fixtures/remote-navigation/cases.json";
import { backSteps, entry, press, repair, rowsOf, step, type Held, type Layout, type NavState, type PressEvent, type Rect, type RemoteKey } from "./remote-nav-model";

const layouts = cases.layouts as unknown as Record<string, Layout>;
const START: NavState = { focus: null, zone: null };

describe("the cases every client shares", () => {
  it.each(cases.steps.map((c) => [c.name, c] as const))("%s", (_, c) => {
    const out = step(layouts[c.layout]!, c.state as NavState, c.key as RemoteKey);
    const { effect, dir, why, ...state } = c.expect as { effect: string; dir?: string; why?: string };
    expect(out.effect).toMatchObject({ type: effect, ...(dir && { dir }), ...(why && { why }) });
    expect(out.state).toMatchObject(state);
  });

  it.each(cases.presses.map((c) => [c.name, c] as const))("%s", (_, c) => {
    let held: Held = {};
    const counts = c.events.map((e) => {
      const out = press(held, e as PressEvent);
      held = out.held;
      return out.counts;
    });
    expect(counts).toEqual(c.counts);
  });

  it.each(cases.repairs.map((c) => [c.name, c] as const))("%s", (_, c) => {
    expect(repair(layouts[c.layout]!, c.state as NavState, c.last as unknown as Rect)).toMatchObject(c.expect);
  });
});

const stopsOf = (layout: Layout) => layout.layers.at(-1)!.zones.flatMap((z) => z.stops);

/** Every stop the four arrows reach from `from`, with zones remembering nothing (memory only adds ways in). */
function reach(layout: Layout, from: NavState): Map<string, NavState> {
  const found = new Map([[from.focus!, from]]);
  const queue = [from];
  while (queue.length) {
    const state = queue.shift()!;
    for (const key of ["up", "down", "left", "right"] as const) {
      const next = step(layout, { ...state, memory: {}, trail: [] }, key);
      if (next.effect.type !== "focus" || found.has(next.state.focus!)) continue;
      found.set(next.state.focus!, next.state);
      queue.push(next.state);
    }
  }
  return found;
}

describe("reachability", () => {
  // The scroll cases stand still in a fixed layout: the page moves under them, not the focus.
  const still = new Set(["tall_message", "text_between", "empty", "dialog_only_guarded"]);
  it.each(Object.keys(layouts).filter((k) => !still.has(k)))("%s: every stop is reached from every other", (name) => {
    const layout = layouts[name]!;
    const all = stopsOf(layout).map((s) => s.id).sort();
    const first = entry(layout, START);
    for (const state of reach(layout, first).values()) expect([...reach(layout, state).keys()].sort()).toEqual(all);
  });

  it("puts every stop in exactly one row, whatever their boxes", () => {
    let seed = 7;
    const rnd = (n: number) => (seed = (seed * 48271) % 2147483647) % n;
    for (let round = 0; round < 200; round++) {
      const stops = Array.from({ length: 1 + rnd(30) }, (_, i) => ({ id: `s${i}`, rect: [rnd(900), rnd(900), 1 + rnd(400), rnd(200)] as const }));
      const zone = { id: "z", kind: "content" as const, rect: [0, 0, 1400, 1400] as const, stops };
      expect(rowsOf(stops).flat().map((s) => s.id).sort()).toEqual(stops.map((s) => s.id).sort());
      const layout: Layout = { layers: [{ id: "page", zones: [zone] }] };
      expect(reach(layout, entry(layout, START)).size).toBe(stops.length);
    }
  });

  it("counts what Back undoes before it leaves", () => {
    const layout = layouts.conversation!;
    const at = (more: object): NavState => ({ zone: "dock", focus: "box", trail: ["sidebar", "chat"], memory: { sidebar: "home", chat: "m4" }, ...more });
    expect(backSteps(layout, at({}))).toBe(2);
    expect(backSteps(layout, at({ editing: true }))).toBe(3);
    expect(backSteps(layout, at({ trail: [] }))).toBe(0);
    expect(backSteps(layout, { zone: "chat", focus: "m3-copy", trail: [], memory: {} })).toBe(1);
    expect(backSteps(layouts.dialog!, { zone: "over", focus: "cancel", trail: [] })).toBe(0); // closing the layer is its own
  });

  it("Back always ends: no sequence of zones keeps it going round", () => {
    const layout = layouts.list_and_details!;
    let state = entry(layout, START);
    for (const key of ["left", "right", "right", "up", "left", "left", "right", "right", "left", "down"] as const) state = step(layout, state, key).state;
    let presses = 0;
    for (; presses < 20; presses++) {
      const out = step(layout, state, "back");
      state = out.state;
      if (out.effect.type === "page_back") break;
    }
    expect(presses).toBeLessThan(5);
  });
});
