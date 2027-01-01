// Six-key navigation (up, down, left, right, confirm, back): the rules, with no DOM, clock or React in them. The page's
// side (remote-nav-dom.ts, remote-nav-controller.ts) describes what is on screen as a Layout, asks `step` what a key does, and carries out the
// Effect. spec/fixtures/remote-navigation/cases.json holds "layout + focus + key -> new focus" for every client to test
// against, so a rule changes there first.
//
// The rules in one paragraph: Up / Down walk the rows of a zone and pass to the zone above / below at its end. Left /
// Right walk along a row, then change zones. Confirm opens what has the focus, and starts typing in an editor. Back
// undoes one thing: stop typing, close the top layer, leave a message's own controls, return to the zone before, and
// only then the page before. A zone remembers where the focus was.

export type RemoteKey = "up" | "down" | "left" | "right" | "confirm" | "back";

/** x, y, width, height in one coordinate space for the whole layout. */
export type Rect = readonly [number, number, number, number];

export interface Stop {
  id: string;
  rect: Rect;
  /** A text field: confirm starts typing instead of pressing it. */
  editor?: boolean;
  /** Approve, deny, send or delete: a press needs the focus to have been moved here with an arrow (see `confirm`). */
  guarded?: boolean;
  /** How long this stop has been on screen, in ms; missing means long enough. */
  age?: number;
  /** The stop this one belongs to (a message's own buttons): walking past the message skips it, Right goes in. */
  parent?: string;
}

/** Left to right in reading order; Right with nothing beside it goes to the next kind. */
export type ZoneKind = "sidebar" | "list" | "content" | "input" | "panel";
const ORDER: readonly ZoneKind[] = ["sidebar", "list", "content", "input", "panel"];

export interface Zone {
  id: string;
  kind: ZoneKind;
  /** Zones of one place (a column with its head and foot): moving between them is not a step Back returns over. */
  area?: string;
  /** The part of the zone that can be seen. Its stops may lie outside: they are scrolled away. */
  rect: Rect;
  stops: readonly Stop[];
  /** More rows exist past the first / last stop (a windowed list, older messages): scroll before leaving the zone. */
  more?: { up?: boolean; down?: boolean };
}

export interface Layer {
  id: string;
  zones: readonly Zone[];
}

/** The page first, then every dialog, menu or panel over it. Only the last one takes keys. */
export interface Layout {
  layers: readonly Layer[];
}

export interface NavState {
  focus: string | null;
  zone: string | null;
  /** The editor being typed in; arrows then belong to the text. */
  editing?: boolean;
  /** How the focus came here: an arrow the user pressed, or the page putting it back. */
  by?: "arrow" | "page";
  /** Zones to go back to, oldest first. */
  trail?: readonly string[];
  /** Zone -> the stop it was left on. */
  memory?: Readonly<Record<string, string>>;
}

export type Effect =
  | { type: "none"; why?: "edge" | "too_new" | "not_chosen" }
  | { type: "focus" }
  | { type: "activate" }
  | { type: "edit" }
  | { type: "end_edit" }
  | { type: "text" }
  | { type: "scroll"; dir: "up" | "down" }
  | { type: "close_layer" }
  | { type: "page_back" };

export interface Step {
  state: NavState;
  effect: Effect;
}

/** A guarded stop answers only after being on screen this long: a card that appears under a press is not answered by it. */
export const GUARD_MS = 800;

const right = (r: Rect) => r[0] + r[2];
const bottom = (r: Rect) => r[1] + r[3];
const midX = (r: Rect) => r[0] + r[2] / 2;
const midY = (r: Rect) => r[1] + r[3] / 2;
const overlap = (a0: number, a1: number, b0: number, b1: number) => Math.min(a1, b1) - Math.max(a0, b0);

/** A card up to this tall has the buttons at its side in its row; beside anything taller they are a column to walk. */
const SIDE_BUTTON_ROW = 160;

/**
 * The stops as rows, top to bottom, each left to right. Every stop is in exactly one row, which is what makes every stop
 * reachable: Up / Down visit every row and Left / Right every stop of one. Two stops share a row when the shorter one is
 * at least half beside the row's first stop and neither is much taller (a tall card is a row, and its buttons are rows
 * after it). A small button at the side of a list card shares the card's row, or Down would stop at it between any two.
 */
export function rowsOf(stops: readonly Stop[]): Stop[][] {
  const order = stops.map((stop, i) => ({ stop, i })).sort((a, b) => a.stop.rect[1] - b.stop.rect[1] || a.i - b.i);
  const rows: { first: Rect; stops: { stop: Stop; i: number }[] }[] = [];
  for (const item of order) {
    const r = item.stop.rect;
    let home: (typeof rows)[number] | undefined;
    for (let k = rows.length - 1; k >= 0 && k >= rows.length - 4 && !home; k--) {
      const f = rows[k]!.first;
      const short = Math.min(f[3], r[3]);
      const tall = Math.max(f[3], r[3]);
      const atSide = tall <= SIDE_BUTTON_ROW && overlap(f[0], right(f), r[0], right(r)) <= 0;
      if (short > 0 && (tall <= short * 2.5 || atSide) && overlap(f[1], bottom(f), r[1], bottom(r)) >= short / 2) home = rows[k];
    }
    if (home) home.stops.push(item);
    else rows.push({ first: r, stops: [item] });
  }
  return rows.map((row) => row.stops.sort((a, b) => a.stop.rect[0] - b.stop.rect[0] || a.i - b.i).map((x) => x.stop));
}

/** The stop of a row to land on from above or below: the first of those under where the ring was, passing over slivers (a
 *  row's fold arrow before its name); with none under it, the nearest. */
function nearestX(row: readonly Stop[], from: Rect): Stop {
  const shared = (s: Stop) => overlap(s.rect[0], right(s.rect), from[0], right(from));
  const most = Math.max(...row.map(shared));
  if (most > 0) return row.find((s) => shared(s) >= most / 2)!;
  return row.reduce((best, s) => (shared(s) > shared(best) ? s : best));
}

const areaOf = (z: Zone) => z.area ?? z.id;
const sameArea = (zones: readonly Zone[], id: string, zone: Zone) => {
  const other = zones.find((z) => z.id === id);
  return id === zone.id || Boolean(other && areaOf(other) === areaOf(zone));
};
const topLevel = (zone: Zone) => zone.stops.filter((s) => !s.parent);
const childrenOf = (zone: Zone, id: string) => zone.stops.filter((s) => s.parent === id);

/** The zone beside `from` on that side: the nearest one that lies wholly past it and shares some of its other axis. Of
 *  two as near, a thin one comes first (a button floating between a list and what follows it), then the better aligned. */
function beside(zones: readonly Zone[], from: Zone, key: "up" | "down" | "left" | "right"): Zone | undefined {
  const a = from.rect;
  const slack = 8; // zones may overlap by a border or a shadow
  let best: { zone: Zone; gap: number; off: number } | undefined;
  for (const zone of zones) {
    if (zone.id === from.id) continue;
    const b = zone.rect;
    const gap = key === "up" ? a[1] - bottom(b) : key === "down" ? b[1] - bottom(a) : key === "left" ? a[0] - right(b) : b[0] - right(a);
    const shared = key === "up" || key === "down" ? overlap(a[0], right(a), b[0], right(b)) : overlap(a[1], bottom(a), b[1], bottom(b));
    if (gap < -slack || shared <= 0) continue;
    const off = key === "up" || key === "down" ? Math.abs(midX(a) - midX(b)) : Math.abs(midY(a) - midY(b));
    const thin = (z: Zone) => (z.rect[3] <= slack ? 0 : 1);
    const tie = best && Math.abs(gap - best.gap) <= slack;
    if (!best || (tie ? thin(zone) - thin(best.zone) || off - best.off : gap - best.gap) < 0) best = { zone, gap, off };
  }
  return best?.zone;
}

function inOrder(zones: readonly Zone[], from: Zone, dir: 1 | -1): Zone | undefined {
  const rank = (z: Zone) => ORDER.indexOf(z.kind);
  return zones
    .filter((z) => z.id !== from.id && (rank(z) - rank(from)) * dir > 0)
    .sort((a, b) => (rank(a) - rank(b)) * dir || a.rect[1] - b.rect[1])[0];
}

const seen = (zone: Zone, s: Stop) => overlap(zone.rect[1], bottom(zone.rect), s.rect[1], bottom(s.rect)) > Math.min(s.rect[3], zone.rect[3]) / 2;

/** Where the focus lands in a zone entered sideways: where it was, else the visible row level with where it came from. */
function sideways(zone: Zone, from: Rect, memory: NavState["memory"]): Stop {
  const kept = zone.stops.find((s) => s.id === memory?.[zone.id]);
  if (kept && !kept.guarded) return kept;
  const all = topLevel(zone);
  const pool = all.some((s) => seen(zone, s)) ? all.filter((s) => seen(zone, s)) : all;
  const off = (row: Stop[]) => Math.abs(midY(row[0]!.rect) - midY(from));
  return rowsOf(pool).reduce((best, row) => (off(row) < off(best) ? row : best))[0]!;
}

/** Where a page or a layer puts the focus when no key moved it there: what `state.zone` was left on, else the first stop
 *  of the content that is not guarded, so nothing new is ever one press from being approved. A conversation starts at its
 *  box. A page opened for the first time passes `zone: null`. */
export function entry(layout: Layout, state: NavState): NavState {
  const layer = layout.layers[layout.layers.length - 1];
  const zones = layer?.zones.filter((z) => z.stops.length > 0) ?? [];
  const at = (zone: Zone, stop: Stop): NavState => ({ ...state, zone: zone.id, focus: stop.id, editing: false, by: "page" });
  const kept = zones.find((z) => z.id === state.zone);
  const stop = kept?.stops.find((s) => s.id === state.memory?.[kept.id] && !s.guarded);
  if (kept && stop) return at(kept, stop);
  const free = (z: Zone) => topLevel(z).filter((s) => !s.guarded);
  const editor = layout.layers.length === 1 ? zones.find((z) => z.kind === "input" && free(z).some((s) => s.editor)) : undefined;
  const pick = editor ?? (["content", "list", "input", "panel", "sidebar"] as const)
    .map((k) => zones.filter((z) => z.kind === k && free(z).length).sort((a, b) => b.rect[3] - a.rect[3])[0]) // a list, not its head
    .find(Boolean);
  if (pick) {
    const stops = free(pick);
    const inView = stops.filter((s) => seen(pick, s));
    return at(pick, editor ? stops.find((s) => s.editor)! : rowsOf(inView.length ? inView : stops)[0]![0]!);
  }
  return { ...state, zone: null, focus: null, editing: false, by: "page" };
}

/** The focused stop is gone (its card was answered, its row deleted): the nearest stop of the same zone that is not
 *  guarded, else where the page would start. `last` is where the lost stop was. */
export function repair(layout: Layout, state: NavState, last?: Rect): NavState {
  const layer = layout.layers[layout.layers.length - 1];
  const zone = layer?.zones.find((z) => z.id === state.zone);
  const stops = zone && last ? topLevel(zone).filter((s) => !s.guarded && seen(zone, s)) : [];
  if (!zone || !last || !stops.length) return entry(layout, { ...state, zone: null });
  const far = (s: Stop) => Math.hypot(midX(s.rect) - midX(last), midY(s.rect) - midY(last));
  const near = stops.reduce((best, s) => (far(s) < far(best) ? s : best));
  return { ...state, focus: near.id, editing: false, by: "page" };
}

/** What a key does. `layout` is what is on screen now; a focus that is no longer there is put back first, and the key
 *  does nothing else: a press never lands on something the user has not seen marked. */
export function step(layout: Layout, state: NavState, key: RemoteKey): Step {
  const layer = layout.layers[layout.layers.length - 1];
  const zones = layer?.zones.filter((z) => z.stops.length > 0) ?? [];
  const none = (why?: "edge" | "too_new"): Step => ({ state, effect: { type: "none", ...(why && { why }) } });
  const zone = zones.find((z) => z.stops.some((s) => s.id === state.focus) && (z.id === state.zone || !zones.some((o) => o.id === state.zone)));
  const stop = zone?.stops.find((s) => s.id === state.focus);

  if (stop && state.editing) {
    if (key !== "back" && key !== "confirm") return { state, effect: { type: "text" } };
    return { state: { ...state, editing: false }, effect: { type: "end_edit" } };
  }
  if (key === "back") return back(layout, zones, state, stop);
  if (!zone || !stop) {
    const next = entry(layout, state);
    return next.focus ? { state: next, effect: { type: "focus" } } : none("edge");
  }

  const go = (to: Zone, s: Stop): Step => ({
    state: {
      zone: to.id,
      focus: s.id,
      editing: false,
      by: "arrow",
      trail: areaOf(to) === areaOf(zone) ? state.trail ?? [] : [...(state.trail ?? []).filter((id) => !sameArea(zones, id, to) && !sameArea(zones, id, zone)), zone.id],
      memory: { ...state.memory, [zone.id]: stop.id, [to.id]: s.id },
    },
    effect: { type: "focus" },
  });

  if (key === "confirm") {
    if (stop.editor) return { state: { ...state, editing: true }, effect: { type: "edit" } };
    // The page put the focus here (a dialog closed, say): this press only says "yes, this one", the next one acts.
    if (stop.guarded && state.by !== "arrow") return { state: { ...state, by: "arrow" }, effect: { type: "none", why: "not_chosen" } };
    if (stop.guarded && stop.age !== undefined && stop.age < GUARD_MS) return none("too_new");
    return { state: { ...state, memory: { ...state.memory, [zone.id]: stop.id } }, effect: { type: "activate" } };
  }

  const peers = stop.parent ? childrenOf(zone, stop.parent) : topLevel(zone);
  const rows = rowsOf(peers);
  const at = rows.findIndex((row) => row.includes(stop));
  const row = rows[at]!;

  if (key === "left" || key === "right") {
    const next = row[row.indexOf(stop) + (key === "right" ? 1 : -1)];
    if (next) return go(zone, next);
    const inside = key === "right" && !stop.parent ? childrenOf(zone, stop.id) : [];
    if (inside.length) return go(zone, rowsOf(inside)[0]![0]!);
    const parent = key === "left" && stop.parent ? zone.stops.find((s) => s.id === stop.parent) : undefined;
    if (parent) return go(zone, parent);
    const to = beside(zones, zone, key) ?? inOrder(zones, zone, key === "right" ? 1 : -1);
    return to ? go(to, sideways(to, stop.rect, state.memory)) : none("edge");
  }

  const dir = key === "down" ? 1 : -1;
  // A stop taller than the zone (a long answer) is read to its end before the focus moves on.
  const hidden = dir === 1 ? bottom(stop.rect) - bottom(zone.rect) : zone.rect[1] - stop.rect[1];
  if (zone.more?.[key] && stop.rect[3] > zone.rect[3] * 0.9 && hidden > 2) return { state, effect: { type: "scroll", dir: key } };
  const next = rows[at + dir];
  if (next) {
    const to = nearestX(next, stop.rect);
    // Text with nothing to press in it is read on the way, not jumped over.
    const ahead = dir === 1 ? to.rect[1] - bottom(zone.rect) : zone.rect[1] - bottom(to.rect);
    if (ahead > zone.rect[3] * 0.9 && zone.more?.[key]) return { state, effect: { type: "scroll", dir: key } };
    return go(zone, to);
  }
  if (stop.parent) {
    // out of a message's own controls, on to the message before or after it
    const all = rowsOf(topLevel(zone));
    const home = all.findIndex((r) => r.some((s) => s.id === stop.parent));
    const past = all[home + dir];
    if (past) return go(zone, nearestX(past, stop.rect));
  }
  if (zone.more?.[key]) return { state, effect: { type: "scroll", dir: key } };
  const to = beside(zones, zone, key);
  if (!to) return none("edge");
  const edge = rowsOf(topLevel(to));
  return go(to, nearestX(edge[dir === 1 ? 0 : edge.length - 1]!, stop.rect));
}

/** How many things Back undoes in the top layer before it closes it or, on the page itself, leaves the page. */
export function backSteps(layout: Layout, state: NavState): number {
  let n = 0;
  for (let at = state; n < 50; n++) {
    const out = step(layout, at, "back");
    if (out.effect.type !== "focus" && out.effect.type !== "end_edit") return n;
    at = out.state;
  }
  return n;
}

function back(layout: Layout, zones: readonly Zone[], state: NavState, stop: Stop | undefined): Step {
  const parent = stop?.parent;
  if (parent) return { state: { ...state, focus: parent, by: "page" }, effect: { type: "focus" } };
  if (layout.layers.length > 1) return { state: { ...state, editing: false }, effect: { type: "close_layer" } };
  const trail = [...(state.trail ?? [])];
  while (trail.length) {
    const id = trail.pop()!;
    const here = zones.find((z) => z.id === state.zone);
    const zone = zones.find((z) => z.id === id && z.id !== state.zone);
    if (!zone || (here && areaOf(here) === areaOf(zone))) continue;
    const memory = stop && state.zone ? { ...state.memory, [state.zone]: stop.id } : state.memory;
    // The same place on another page can carry the same zone id: only a stop that is still there is a way back.
    const to = zone.stops.find((s) => s.id === memory?.[id] && !s.guarded);
    if (to) return { state: { zone: id, focus: to.id, editing: false, by: "page", trail, memory }, effect: { type: "focus" } };
  }
  return { state: { ...state, trail: [] }, effect: { type: "page_back" } };
}

// ── presses ──────────────────────────────────────────────

export interface PressEvent {
  type: "down" | "up" | "blur";
  key: RemoteKey;
  repeat?: boolean;
  /** ms, any origin */
  at: number;
  /** Where it came from: one press can arrive as a key and from the controller too. */
  by?: "key" | "pad";
}

/** What each key is doing: when it last went down, and whether it is still held. */
export type Held = Readonly<Partial<Record<RemoteKey, { at: number; down: boolean; by: "key" | "pad" }>>>;

/** A remote that loses its key-up (sleep, out of range) is believed released after this long without another down. */
export const LOST_UP_MS = 1500;
/** Remotes that report a held key as quick down / up pairs send the next one within this time. */
export const BOUNCE_MS = 120;

/** Whether an event counts as a press. Arrows repeat while held; confirm and back count once per hold. What one source
 *  holds, or has only just let go of, the other does not press again. */
export function press(held: Held, e: PressEvent): { held: Held; counts: boolean } {
  if (e.type === "blur") return { held: {}, counts: false };
  const was = held[e.key];
  const by = e.by ?? "key";
  if (was && was.by !== by && (was.down ? e.at - was.at < LOST_UP_MS : e.at - was.at < BOUNCE_MS)) return { held, counts: false };
  const next = { ...held, [e.key]: { at: e.at, down: e.type === "down", by } };
  if (e.type === "up") return { held: next, counts: false };
  if (e.key !== "confirm" && e.key !== "back") return { held: next, counts: true };
  const again = Boolean(was && (was.down ? e.at - was.at < LOST_UP_MS : e.at - was.at < BOUNCE_MS));
  return { held: next, counts: !e.repeat && !again };
}
