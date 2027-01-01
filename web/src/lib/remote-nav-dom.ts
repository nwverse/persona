// The page as a Layout (remote-nav-model.ts): which controls can be seen, what zone each is in, and what lies on top. It reads the
// landmarks and roles the page already has (main, the sidebar root, the side panel, the chat's scroller and dock,
// dialogs and menus), so a page needs no code of its own to work with six keys.
import { type Layer, type Layout, type Rect, type Stop, type Zone, type ZoneKind } from "./remote-nav-model";

export interface Scan {
  layout: Layout;
  el: (id: string) => HTMLElement | undefined;
  /** The stop an element is, when it is one. */
  id: (el: Element) => string | undefined;
  /** What scrolls a zone, when something does. */
  scroller: (zone: string) => HTMLElement | undefined;
  /** The element of the top layer; null for the page itself. */
  top: HTMLElement | null;
}

const EDITOR = "textarea, input:not([type=button], [type=submit], [type=reset], [type=checkbox], [type=radio], [type=file], [type=image], [type=color]), [contenteditable=true], [contenteditable=''], [role=slider], select";
const TERMINAL = ".xterm";
const STOPS = [
  "a[href]", "button", "summary", "input:not([type=hidden])", "textarea", "select", "[contenteditable=true]", "[contenteditable='']",
  ...["button", "link", "menuitem", "menuitemradio", "menuitemcheckbox", "option", "tab", "radio", "checkbox", "switch", "treeitem", "slider"].map((r) => `[role=${r}]`),
  TERMINAL,
].join(",");
const MESSAGE = "[data-chat-scroll] [data-user-bubble], [data-chat-scroll] [data-reply-anchor], [data-chat-scroll] [data-answer]";
/** Everything that could be a stop, in few and cheap terms; STOPS then decides. A long list of selectors is matched against
 *  every element of the page, which on a list of 1000 rows took longer than the rest of a key press. */
const LIKELY = "a[href], button, summary, input, textarea, select, [contenteditable], [role], .xterm, [data-user-bubble], [data-answer], [data-reply-anchor]";
const PLAIN = new Set(["BUTTON", "TEXTAREA", "SELECT", "SUMMARY"]);
const OVERLAY = '[role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"], dialog[open], [aria-modal="true"], [data-shortcut-layer]';
/** Every button of a card that waits for an answer, the send button, and anything painted as destructive. */
export const GUARDED = '[data-card-keys] button, [data-permission-action], [data-choice-index], [data-testid="composer-send"], [data-send-now], .bg-danger-fill, [role^="menuitem"].text-red';

export const isEditor = (el: Element) => el.matches(EDITOR) || el.matches(TERMINAL);
export const isTerminal = (el: Element) => el.matches(TERMINAL);

/** What typing goes into. */
export const typingTarget = (el: HTMLElement): HTMLElement => (isTerminal(el) ? el.querySelector<HTMLElement>(".xterm-helper-textarea") ?? el : el);

const shown = (el: Element) => el.checkVisibility({ opacityProperty: true, visibilityProperty: true, contentVisibilityAuto: false });

// ── ids ──────────────────────────────────────────────────

// An element keeps its id for as long as it lives, whatever its text turns into. A new element is named by what it is
// for, so the row a page draws again on the way back has the id the focus was left on. A button in a waiting card is
// named by the card, so the next card's Approve is never taken for this one's.
const ids = new WeakMap<Element, { id: string; card: string }>();
const firstSeen = new WeakMap<Element, { at: number; card: string }>();

const cardOf = (el: Element) => el.closest<HTMLElement>("[data-card]")?.dataset.card ?? "";

function nameOf(el: HTMLElement): string {
  const d = el.dataset;
  const stable = d.testid ?? d.sessionId ?? d.todoId ?? d.permissionAction ?? el.getAttribute("href") ?? (el.id && !/^[:«_]/.test(el.id) ? el.id : undefined);
  const label = el.getAttribute("aria-label") ?? el.getAttribute("placeholder") ?? "";
  const text = stable ?? (label || (el.textContent ?? "").trim().slice(0, 60));
  return `${el.getAttribute("role") ?? el.tagName.toLowerCase()}|${cardOf(el)}|${text}`;
}

/** Notes when each guarded control first came on screen: `Stop.age` counts from here. */
export function noteGuarded(now: number, root: ParentNode = document): void {
  for (const el of root.querySelectorAll(GUARDED)) noteOne(el, now);
}

function noteOne(el: Element, now: number): void {
  const card = cardOf(el);
  if (firstSeen.get(el)?.card !== card) firstSeen.set(el, { at: now, card });
}

// ── layers ───────────────────────────────────────────────

/** Whether an overlay floats over the page, rather than being a list or a card drawn in its flow. */
function floats(el: Element): boolean {
  for (let c: Element | null = el; c && c !== document.body; c = c.parentElement) {
    if (c.matches("main, [data-sidebar-root], [data-chat-scroll]")) return false;
    const { position } = getComputedStyle(c);
    if (position === "fixed" || position === "absolute") return true;
  }
  return !el.closest("main");
}

/** The open overlays, bottom to top. */
export function overlays(): HTMLElement[] {
  const open = [...document.querySelectorAll<HTMLElement>(OVERLAY)].filter(
    (el) => !el.closest("[data-closing], [inert], [hidden], [aria-hidden=true]") && shown(el) && el.getClientRects().length > 0 && floats(el));
  // A listbox inside a dialog is part of it; a dialog inside a backdrop marked modal is the same layer once.
  return open.filter((el) => !open.some((o) => o !== el && o.contains(el)) || (el.matches("[role=menu], [role=dialog], [role=alertdialog]") && el.querySelector(STOPS)));
}

// ── zones ────────────────────────────────────────────────

const rectOf = (el: Element): Rect => {
  const r = el.getBoundingClientRect();
  return [r.left, r.top, r.width, r.height];
};

const LANDMARKS: readonly [string, string, ZoneKind][] = [
  ["dock", "[data-chat-dock]", "input"],
  ["sidebar", "[data-sidebar-root]", "sidebar"],
  ["panel", "[data-side-panel]", "panel"],
  ["main", "main", "content"],
];

function clip(r: Rect, box: Rect): Rect {
  const x0 = Math.max(r[0], box[0]);
  const y0 = Math.min(Math.max(r[1], box[1]), box[1] + box[3]);
  const x1 = Math.min(r[0] + r[2], box[0] + box[2]);
  const y1 = Math.max(Math.min(r[1] + r[3], box[1] + box[3]), y0);
  return [x0, y0, Math.max(0, x1 - x0), y1 - y0];
}

interface Found {
  el: HTMLElement;
  stop: Stop;
  scroller: HTMLElement | null;
}

/** The box that scrolls a control up and down inside its landmark: the outermost one with something to scroll, else the
 *  outermost tall one that could (a short list is still a list), with the scrolling boxes further in. */
function scrollerFinder(root: Element) {
  const known = new Map<Element, readonly HTMLElement[]>();
  const chain = (el: Element): readonly HTMLElement[] => {
    const was = known.get(el);
    if (was) return was;
    const up = el === root || !el.parentElement ? [] : chain(el.parentElement);
    const at = el instanceof HTMLElement && el.clientHeight > 60 && (el.clientHeight >= 150 || overflows(el)) && /auto|scroll/.test(getComputedStyle(el).overflowY) ? [...up, el] : up;
    known.set(el, at);
    return at;
  };
  return (el: Element): { outer: HTMLElement | null; inner: readonly HTMLElement[] } => {
    const all = el.parentElement && el !== root ? chain(el.parentElement) : [];
    const outer = all.find((b) => b.hasAttribute("data-chat-scroll")) ?? all.find(overflows) ?? all[0] ?? null;
    return { outer, inner: all.filter((b) => b !== outer && overflows(b)) };
  };
}
const overflows = (el: Element) => el.scrollHeight > el.clientHeight + 1;

function split(name: string, kind: ZoneKind, root: HTMLElement, els: readonly HTMLElement[], now: number, out: Map<string, HTMLElement>, scrollers: Map<string, HTMLElement>, taken: Set<string>): Zone[] {
  const find = scrollerFinder(root);
  const rootRect = rectOf(root);
  const boxes = new Map<HTMLElement, Rect>();
  const box = (el: HTMLElement) => boxes.get(el) ?? (boxes.set(el, rectOf(el)), boxes.get(el)!);
  const found: Found[] = [];
  const messages = new Map<Element, string>();
  for (const el of els) {
    let rect = rectOf(el);
    if (rect[2] < 2 || rect[3] < 2) continue;
    const { outer, inner } = find(el);
    for (const b of inner) rect = clip(rect, box(b));
    // Cut off on the side with nothing to bring it back: it cannot be seen, so it is no place to stop.
    if (!outer && (rect[1] + rect[3] <= 0 || rect[1] >= innerHeight || rect[0] + rect[2] <= 0 || rect[0] >= innerWidth)) continue;
    const id = identify(el, taken);
    // What hangs on a message (its links, the row of buttons under it) belongs to it.
    const message = el.closest(MESSAGE) ?? el.closest(".group\\/msg")?.querySelector(MESSAGE) ?? null;
    if (message === el) messages.set(el, id);
    out.set(id, el);
    const guarded = el.matches(GUARDED);
    found.push({
      el, scroller: outer,
      stop: {
        id, rect,
        ...(isEditor(el) && { editor: true }),
        ...(guarded && { guarded: true, age: now - (firstSeen.get(el)?.at ?? now) }),
        ...(message && message !== el && messages.has(message) && { parent: messages.get(message)! }),
      },
    });
  }
  // A contents list or a rail standing beside what it is about is walked on its own, not row by row with it.
  const rails: { box: HTMLElement; id: string; found: Found[] }[] = [];
  for (const f of found) {
    const rail = f.el.closest<HTMLElement>("nav, aside");
    if (!rail || rail === root || !root.contains(rail) || !f.scroller?.contains(rail)) continue;
    const of = rails.find((r) => r.box === rail);
    if (of) of.found.push(f);
    else rails.push({ box: rail, id: `${name}:rail${rails.length}`, found: [f] });
  }
  for (let i = rails.length - 1; i >= 0; i--) {
    const { box: rail, found: its } = rails[i]!;
    const outer = box(its[0]!.scroller!);
    const r = box(rail);
    if (its.length < 3 || r[2] > outer[2] * 0.45 || r[3] < 80) rails.splice(i, 1);
    else for (const f of its) found.splice(found.indexOf(f), 1);
  }
  // The scrollers side by side, left to right; a page of two is a list and its details.
  const columns = [...new Set(found.map((f) => f.scroller).filter((s): s is HTMLElement => Boolean(s)))].sort((a, b) => box(a)[0] - box(b)[0]);
  const fixed = found.filter((f) => !f.scroller).map((f) => f.stop);
  if (!columns.length) return fixed.length ? [{ id: name, kind, rect: rootRect, stops: fixed }] : [];
  // What does not scroll belongs to the column it stands over: its head above, its foot below.
  const zones: Zone[] = [];
  const middle = (s: Stop) => s.rect[0] + s.rect[2] / 2;
  const away = (c: HTMLElement, s: Stop) => Math.max(0, box(c)[0] - middle(s), middle(s) - box(c)[0] - box(c)[2]);
  const home = new Map(fixed.map((s) => [s, columns.reduce((best, c) => (away(c, s) < away(best, s) ? c : best))]));
  columns.forEach((c, i) => {
    const [x, y, w, h] = box(c);
    const id = `${name}:${c.hasAttribute("data-chat-scroll") ? "chat" : i}`;
    const its = kind === "content" && columns.length > 1 && i === 0 ? "list" : kind;
    const area = kind === "content" ? id : name;
    const mine = fixed.filter((s) => home.get(s) === c);
    const above = mine.filter((s) => s.rect[1] + s.rect[3] / 2 < y + h / 2);
    const below = mine.filter((s) => !above.includes(s));
    // A button floating over the list ("Back to latest") is a step of its own between it and what follows.
    const head = Math.min(y - 1, ...above.map((s) => s.rect[1]));
    const foot = Math.max(...below.map((s) => s.rect[1] + s.rect[3]));
    if (above.length) zones.push({ id: `${id}:top`, area, kind: its, rect: [x, head, w, y - head], stops: above });
    scrollers.set(id, c);
    // A rail at one side takes that side's width with it, so Left and Right cross between the two.
    let [x0, x1] = [x, x + w];
    for (const r of rails.filter((r) => r.found[0]!.scroller === c)) {
      const at = clip(box(r.box), box(c));
      if (at[0] > x + w / 2) x1 = Math.min(x1, at[0]);
      else if (at[0] + at[2] < x + w / 2) x0 = Math.max(x0, at[0] + at[2]);
      zones.push({ id: r.id, rect: at, kind: its, stops: r.found.map((f) => f.stop) });
    }
    zones.push({
      id, area, rect: [x0, y, x1 - x0, h], kind: its,
      stops: found.filter((f) => f.scroller === c).map((f) => f.stop),
      more: { up: c.scrollTop > 2, down: c.scrollTop + c.clientHeight < c.scrollHeight - 2 },
    });
    if (below.length) zones.push({ id: `${id}:bottom`, area, kind: its, rect: foot <= y + h ? [x, y + h - 1, w, 1] : [x, y + h, w, foot - y - h], stops: below });
  });
  return zones;
}

function identify(el: HTMLElement, taken: Set<string>): string {
  const card = cardOf(el);
  const was = ids.get(el);
  if (was && was.card === card && !taken.has(was.id)) {
    taken.add(was.id);
    return was.id;
  }
  const name = nameOf(el);
  let id = name;
  for (let n = 2; taken.has(id); n++) id = `${name}#${n}`;
  taken.add(id);
  ids.set(el, { id, card });
  return id;
}

/** So many in a row out of reach, and the rest of the list is too. */
const FAR_RUN = 60;

/** Without what is more than two screens from `near`. In the list `near` is in, it looks outward from it and stops where
 *  everything is out of reach: measuring a thousand rows would take most of a key press. */
function around(els: HTMLElement[], near: HTMLElement | null | undefined): HTMLElement[] {
  const at = near ? els.indexOf(near) : -1;
  if (at < 0) return els;
  const far = (el: HTMLElement) => {
    const r = el.getBoundingClientRect();
    return r.bottom < -2 * innerHeight || r.top > 3 * innerHeight;
  };
  let list: Element | null = near!.parentElement;
  while (list && !(list.scrollHeight > list.clientHeight + 1 && /auto|scroll/.test(getComputedStyle(list).overflowY))) list = list.parentElement;
  const keep = new Set<HTMLElement>([near!]);
  let reach = [at, at];
  for (const side of [-1, 1] as const) {
    let run = 0;
    let i = at + side;
    for (; els[i] && run < FAR_RUN && list?.contains(els[i]!); i += side) {
      if (far(els[i]!)) run++;
      else {
        run = 0;
        keep.add(els[i]!);
      }
    }
    reach = side < 0 ? [i, reach[1]!] : [reach[0]!, i];
  }
  return els.filter((el, i) => keep.has(el) || ((i <= reach[0]! || i >= reach[1]!) && !list?.contains(el) && !far(el)));
}

/** What is on screen now. `near` (the element with the ring) leaves out what is more than two screens away: walking a
 *  long list looks at the rows around it, so its cost does not grow with the list. */
export function scan(now: number, near?: HTMLElement | null): Scan {
  const els = new Map<string, HTMLElement>();
  const scrollers = new Map<string, HTMLElement>();
  const taken = new Set<string>();
  const over = overlays();
  const top = over[over.length - 1] ?? null;
  const root = top ?? document.body;
  const all = around([...root.querySelectorAll<HTMLElement>(LIKELY)], near).filter((el) =>
    (PLAIN.has(el.tagName) || el.matches(STOPS) || el.matches(MESSAGE)) &&
    !el.matches(":disabled, [aria-disabled=true], .xterm *, [data-remote-skip], [data-remote-skip] *") && !el.closest("[inert], [aria-hidden=true]") && shown(el));
  for (const el of all) if (el.matches(GUARDED)) noteOne(el, now);
  let zones: Zone[] = [];
  if (top) {
    zones = split("over", "content", top, all, now, els, scrollers, taken);
  } else {
    const groups = new Map<HTMLElement, { name: string; kind: ZoneKind; els: HTMLElement[] }>();
    const count = new Map<string, number>();
    const rest: HTMLElement[] = [];
    for (const el of all) {
      const mark = LANDMARKS.find(([, sel]) => el.closest(sel));
      if (!mark) {
        rest.push(el);
        continue;
      }
      const home = el.closest<HTMLElement>(mark[1])!;
      let group = groups.get(home);
      if (!group) {
        const n = count.get(mark[0]) ?? 0;
        count.set(mark[0], n + 1);
        groups.set(home, group = { name: n ? `${mark[0]}${n + 1}` : mark[0], kind: mark[2], els: [] });
      }
      group.els.push(el);
    }
    for (const [home, g] of groups) zones.push(...split(g.name, g.kind, home, g.els, now, els, scrollers, taken));
    // Toasts and other loose controls stand on their own.
    if (rest.length) {
      const loose = split("loose", "panel", document.body, rest, now, els, scrollers, taken);
      zones.push(...loose.map((z) => ({ ...z, rect: bounds(z.stops) })));
    }
  }
  const layers: Layer[] = [{ id: "page", zones: top ? [] : zones }, ...over.map((o, i) => ({ id: `over${i}`, zones: o === top ? zones : [] }))];
  return { layout: { layers }, el: (id) => els.get(id), id: (el) => [...els].find(([, e]) => e === el || (isEditor(e) && typingTarget(e) === el))?.[0], scroller: (id) => scrollers.get(id), top };
}

function bounds(stops: readonly Stop[]): Rect {
  const x0 = Math.min(...stops.map((s) => s.rect[0]));
  const y0 = Math.min(...stops.map((s) => s.rect[1]));
  return [x0, y0, Math.max(...stops.map((s) => s.rect[0] + s.rect[2])) - x0, Math.max(...stops.map((s) => s.rect[1] + s.rect[3])) - y0];
}
