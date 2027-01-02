// Six-key navigation on the page: takes the keys before anything else does, asks remote-nav-model.ts what they mean for what
// remote-nav-dom.ts sees, and carries it out. It owns the ring and the DOM focus while the remote is in use, and steps aside for
// the mouse and for a field the user clicked or typed into. Loaded only while Settings › Labs › Remote control is on.
import { goBack } from "./nav-stack";
import { composing } from "./send-history";
import { GUARDED, isEditor, isTerminal, noteGuarded, overlays, scan, typingTarget, type Scan } from "./remote-nav-dom";
import { backEntries, onAndroid } from "./remote-nav-android-back";
import { watchPads, type PadEvent } from "./remote-nav-gamepad";
import { remoteKey } from "./remote-nav-keys";
import { backSteps, entry, press, repair, step, type Effect, type Held, type NavState, type Rect, type RemoteKey } from "./remote-nav-model";

const EDITABLE = "input, textarea, select, [contenteditable=true], [contenteditable='']";
const START: NavState = { focus: null, zone: null };
/** How long a page being opened may still move the focus to where it belongs (its rows are on their way). */
const ARRIVE_MS = 5000;

const where = () => location.pathname + location.search;
const now = () => performance.now();

export function startRemote(): () => void {
  let state: NavState = START;
  let held: Held = {};
  /** The remote moved the focus last; the mouse or typing clears it, and the ring goes with it. */
  let active = false;
  /** The field with the focus was clicked, tabbed to or typed into: every key in it is the keyboard's. */
  let typing = false;
  let lastInput: "remote" | "pointer" | "keyboard" | null = null;
  let current: HTMLElement | null = null;
  let parked: HTMLElement | null = null;
  let lastRect: Rect | undefined;
  let page = where();
  let depth = overlays().length;
  /** The state of what lies under each open layer. */
  let under: NavState[] = [];
  const pages = new Map<string, NavState>();
  let arriving: { until: number; back: boolean } | null = null;
  let ours = false; // our own focus() and Escape, on their way through the listeners below
  let frame = 0;
  let stopped = false;

  const ring = document.createElement("div");
  ring.setAttribute("aria-hidden", "true");
  ring.dataset.remoteRing = "";
  ring.dataset.remoteSkip = "";
  ring.hidden = true;
  const style = document.createElement("style");
  // Two tones, so one of them stands out on any background: the theme's accent, edged with the page's opposite.
  style.textContent = `
[data-remote-ring]{position:fixed;left:0;top:0;z-index:2147483647;pointer-events:none;box-sizing:border-box;border-radius:10px;transition:none!important;
border:3px solid var(--accent);box-shadow:0 0 0 2px var(--surface),0 0 0 3px var(--ink),0 0 14px 2px color-mix(in srgb,var(--accent) 45%,transparent)}
[data-remote-ring=typing]{border-style:dashed}
[data-remote-ring=unsure]{border-style:dotted}
html[data-remote-on] :focus-visible{outline-color:transparent!important}
html[data-remote-on]{cursor:none}`;
  document.head.append(style);
  document.body.append(ring);

  // ── the ring ───────────────────────────────────────────

  const draw = () => {
    frame = 0;
    if (stopped || !active) return;
    if (current?.isConnected) {
      const r = current.getBoundingClientRect();
      const box: Rect = [r.left, r.top, r.width, r.height];
      if (!lastRect || ring.hidden || box.some((v, i) => Math.abs(v - lastRect![i]!) > 0.5)) {
        const x0 = Math.max(r.left - 4, 2);
        const y0 = Math.max(r.top - 4, 2);
        ring.style.transform = `translate(${x0}px, ${y0}px)`;
        ring.style.width = `${Math.max(12, Math.min(r.right + 4, innerWidth - 2) - x0)}px`;
        ring.style.height = `${Math.max(12, Math.min(r.bottom + 4, innerHeight - 2) - y0)}px`;
        ring.hidden = false;
        lastRect = box;
      }
    }
    frame = requestAnimationFrame(draw);
  };

  const mark = () => {
    const unsure = Boolean(current?.matches(GUARDED)) && state.by !== "arrow";
    ring.dataset.remoteRing = state.editing ? "typing" : unsure ? "unsure" : "";
  };

  // ── Android's Back ─────────────────────────────────────

  const entries = onAndroid() ? backEntries(() => act("back")) : null;
  let counted = "";
  let steps = 0;
  /** A layer told to close is on its way out until then: it is not given its entry back meanwhile. */
  let closing = 0;
  /** The button just confirmed is gone: until then, a field the page opens takes its place. */
  let opening = 0;
  let confirmed = 0;
  const syncBack = () => {
    if (!entries) return;
    if (!active || stopped) {
      counted = "";
      entries.sync([]);
      return;
    }
    if (now() < closing && overlays().length === depth) return;
    // Counting looks at the whole page, so only when something Back depends on has changed.
    const key = JSON.stringify([page, depth, state.zone, state.trail, state.editing, state.focus && current?.closest("[data-chat-scroll]") ? state.focus : ""]);
    if (key !== counted) {
      counted = key;
      steps = backSteps(scan(now()).layout, state);
    }
    entries.sync([...under.map(() => 0), steps]);
  };

  const setActive = (on: boolean) => {
    if (active === on) return;
    active = on;
    if (!on) syncBack();
    document.documentElement.toggleAttribute("data-remote-on", on);
    if (on) frame ||= requestAnimationFrame(draw);
    else ring.hidden = true;
  };

  // ── carrying out ───────────────────────────────────────

  const unpark = () => {
    parked?.removeAttribute("tabindex");
    parked = null;
  };

  const focusEl = (el: HTMLElement) => {
    ours = true;
    el.focus({ preventScroll: true });
    ours = false;
  };

  /** The DOM focus follows the ring. A field is not given it before confirm: its box is, so no caret, no soft keyboard
   *  and no key goes into the text (a popover holding it still sees the focus inside). */
  const land = (view: Scan, scroll: boolean) => {
    const el = state.focus ? view.el(state.focus) : undefined;
    current = el ?? null;
    if (!el) {
      ring.hidden = true;
      return;
    }
    if (isEditor(el)) {
      const box = el.parentElement ?? el;
      if (parked !== box) {
        unpark();
        if (!box.hasAttribute("tabindex")) {
          box.tabIndex = -1;
          parked = box;
        }
      }
      focusEl(box);
    } else {
      unpark();
      focusEl(el);
      if (document.activeElement !== el && !el.hasAttribute("tabindex")) {
        el.tabIndex = -1;
        parked = el;
        focusEl(el);
      }
    }
    // After the focus: measuring for the scroll lays the page out again, and the focus should not wait for that.
    if (scroll) reveal(view, el);
    lastRect = undefined;
    mark();
  };

  const scrollBy = (view: Scan, dir: 1 | -1, amount: number) => {
    const box = state.zone ? view.scroller(state.zone) : undefined;
    if (!box) return;
    // A chat that follows its newest words lets go only for the reader's own gesture: tell it which way this one goes.
    box.dispatchEvent(new WheelEvent("wheel", { deltaY: dir * amount, bubbles: true, cancelable: true }));
    box.scrollBy({ top: dir * amount, behavior: "instant" });
  };

  const reveal = (view: Scan, el: HTMLElement) => {
    const box = state.zone ? view.scroller(state.zone) : undefined;
    if (!box) return el.scrollIntoView({ block: "nearest", inline: "nearest" });
    const b = box.getBoundingClientRect();
    const r = el.getBoundingClientRect();
    const margin = Math.min(48, b.height / 6);
    const above = b.top + margin - r.top;
    const past = r.bottom - (b.bottom - margin);
    const tall = r.height > b.height - 2 * margin;
    // Coming up to something taller than the box shows its end first, going down its beginning.
    if (tall ? r.bottom < b.top + margin * 2 || (above > 0 && past < 0) : above > 0) {
      const by = tall ? b.bottom - margin - r.bottom : above;
      if (by > 0) scrollBy(view, -1, by);
    } else if (tall ? r.top > b.bottom - margin * 2 || (past > 0 && above < 0) : past > 0) {
      const by = tall ? r.top - b.top - margin : past;
      if (by > 0) scrollBy(view, 1, by);
    }
    el.scrollIntoView({ block: "nearest", inline: "nearest" });
  };

  /** Esc for the layer on top. Marked as a held key: every overlay closes on it, and a chat stops its reply only for a
   *  fresh press (ChatView's Escape handler), so Back can never stop one. */
  const escape = (el: HTMLElement) => {
    ours = true;
    el.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", code: "Escape", keyCode: 27, repeat: true, bubbles: true, cancelable: true } as KeyboardEventInit));
    ours = false;
  };

  const closeLayer = (view: Scan) => {
    const layer = view.top;
    if (!layer) return;
    closing = now() + 600;
    const inside = layer.contains(document.activeElement) ? (document.activeElement as HTMLElement) : layer;
    escape(inside);
    // One that takes no Escape: its own close button.
    setTimeout(() => {
      if (stopped || !overlays().includes(layer)) return;
      layer.querySelector<HTMLElement>("[data-dialog-close], [data-close]")?.click();
    }, 250);
  };

  const activate = (el: HTMLElement) => {
    if (el.matches("[data-chat-scroll] [data-user-bubble], [data-chat-scroll] [data-reply-anchor], [data-chat-scroll] [data-answer]")) {
      // A message opens its menu, as the context-menu key does.
      const r = el.getBoundingClientRect();
      const x = Math.min(Math.max(r.left + 24, 8), innerWidth - 8);
      const y = Math.min(Math.max(r.top + 24, 80), innerHeight - 160);
      el.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: x, clientY: y, button: 2 }));
      return;
    }
    el.click();
  };

  const carryOut = (effect: Effect, view: Scan, key: RemoteKey) => {
    const el = state.focus ? view.el(state.focus) : undefined;
    switch (effect.type) {
      case "focus":
      case "end_edit":
        land(view, key !== "back" || effect.type === "focus");
        break;
      case "activate":
        if (el) activate(el);
        break;
      case "edit":
        if (!el) break;
        unpark();
        focusEl(typingTarget(el));
        if (el instanceof HTMLSelectElement) {
          try {
            el.showPicker();
          } catch {
            // No picker here: the arrows change its value.
          }
        }
        break;
      case "scroll": {
        const box = state.zone ? view.scroller(state.zone) : undefined;
        if (box) scrollBy(view, effect.dir === "down" ? 1 : -1, Math.round(box.clientHeight * 0.7));
        break;
      }
      case "close_layer":
        closeLayer(view);
        break;
      case "page_back":
        if (goBack()) arriving = { until: now() + ARRIVE_MS, back: true };
        break;
    }
    mark();
  };

  // ── what changes under the ring ────────────────────────

  let settling = false;
  let grown = true; // something was added since the guarded buttons were last looked for
  const settle = () => {
    settling = false;
    if (stopped) return;
    if (grown) noteGuarded(now());
    grown = false;
    if (lastInput !== "remote" || typing) return;
    const over = overlays().length;
    const at = where();
    if (at !== page) {
      pages.set(page, state);
      page = at;
      const was = arriving?.back ? pages.get(at) : undefined;
      // The sidebar stays through a page change, so Back can still return to the row that opened the page.
      state = was ?? { ...START, memory: state.memory, trail: state.zone ? [...(state.trail ?? []).filter((z) => z !== state.zone), state.zone] : [] };
      arriving = { until: now() + ARRIVE_MS, back: Boolean(was) };
      under = [];
      depth = over;
    }
    if (over > depth) {
      for (let i = depth; i < over; i++) under.push(i === depth ? state : START);
      depth = over;
      state = START;
      place(entry);
      return;
    }
    if (over < depth) {
      const back = under[over];
      under.length = over;
      depth = over;
      if (back) state = { ...back, by: "page", editing: false };
      const view = scan(now());
      if (state.focus && view.el(state.focus)) land(view, false);
      else place(entry, view);
      return;
    }
    const gone = !current?.isConnected || current.closest("[inert]") || !current.checkVisibility() || current.matches(":disabled");
    if (arriving) {
      if (now() > arriving.until) arriving = null;
      else {
        const view = scan(now());
        const next = entry(view.layout, arriving.back ? state : { ...state, zone: null });
        // Rows still loading: stay ready until the remembered one is drawn.
        if (next.focus !== state.focus || gone) {
          const settled = arriving.back && state.focus && view.el(state.focus);
          if (settled) land(view, true);
          else {
            const keep = arriving.back ? state : null;
            if (keep) {
              const shownNow = state;
              state = next;
              land(view, false);
              state = shownNow;
            } else {
              state = next;
              land(view, false);
            }
          }
        } else if (current !== view.el(state.focus!)) land(view, true);
        return;
      }
    }
    if (gone && !state.editing) {
      const view = scan(now());
      if (state.focus && view.el(state.focus)) land(view, false); // drawn again under the same name
      else {
        // A button that turned into a field (a phone's folded message box): the ring goes on to the field the page opened.
        const opened = document.activeElement && view.id(document.activeElement);
        const zone = opened && view.layout.layers.at(-1)?.zones.find((z) => z.stops.some((s) => s.id === opened && s.editor));
        if (!zone && now() - confirmed < 1500) opening = now() + 1000;
        state = zone ? { ...state, zone: zone.id, focus: opened, editing: false, by: "page" } : repair(view.layout, state, lastRect);
        land(view, false);
      }
    }
  };
  const place = (how: typeof entry, view = scan(now())) => {
    state = how(view.layout, state);
    land(view, false);
  };
  let later: ReturnType<typeof setTimeout>[] = [];
  const check = () => {
    if (settling || stopped) return;
    settling = true;
    requestAnimationFrame(() => {
      settle();
      if (active) syncBack();
      // Nothing to stand on yet (a menu still fading in on a busy computer): keep looking, or the ring stays lost.
      if (active && !state.focus && !stopped) later.push(setTimeout(check, 150));
    });
  };
  /** Looks again now and once things have faded in or out: a menu that appears by an animation changes no attribute. */
  const soon = () => {
    check();
    later.forEach(clearTimeout);
    later = [120, 400].map((ms) => setTimeout(check, ms));
  };

  // ── listeners ──────────────────────────────────────────

  /** A list open under the field being typed in (mentions, search results) picks with Enter as it always did. */
  const picking = (el: Element | null) =>
    Boolean(el?.getAttribute("aria-activedescendant") || (el?.getAttribute("aria-expanded") === "true" && el.getAttribute("aria-controls")));

  const onKey = (e: KeyboardEvent) => {
    if (ours) return;
    const key = remoteKey(e);
    const at = document.activeElement;
    const inField = at instanceof HTMLElement && (at.matches(EDITABLE) || at.isContentEditable);
    if (!key || composing(e)) {
      if (e.key.length === 1 || e.key === "Tab") {
        lastInput = "keyboard";
        if (state.editing) return; // still the visit the remote began: Back ends it
        // Letters typed on a real keyboard while a field is only marked go into it, as if it had been clicked.
        if (current && isEditor(current) && e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey && active) {
          unpark();
          focusEl(typingTarget(current));
          typing = true;
        }
        setActive(false);
      }
      return;
    }
    if (typing && inField) return;
    typing = false;
    // In a field the remote opened: the text keeps its arrows and its Backspace, a terminal its Enter.
    if (state.editing && inField) {
      if (e.key === "Backspace") return;
      if (key === "confirm" && ((current && isTerminal(current)) || picking(at))) return;
      if (key !== "confirm" && key !== "back") return;
    } else if (state.editing) state = { ...state, editing: false };
    e.preventDefault();
    e.stopImmediatePropagation();
    const pressed = press(held, { type: "down", key, repeat: e.repeat, at: e.timeStamp });
    held = pressed.held;
    lastInput = "remote";
    if (pressed.counts) act(key);
  };

  /** One press, wherever it came from: a key, a controller, or Android's Back. */
  const act = (key: RemoteKey) => {
    if (stopped) return;
    lastInput = "remote";
    opening = 0;
    if (key === "confirm") confirmed = now();
    const view = scan(now(), key === "up" || key === "down" ? current : null);
    const first = !active;
    if (!first && where() !== page) soon();
    arriving = null;
    setActive(true);
    // Nothing is marked yet, or not since the mouse was used: an arrow or a confirm shows where the ring is and does no
    // more. No press ever acts on something the user had not seen marked.
    if (first && (key === "confirm" || (key !== "back" && !(state.focus && view.el(state.focus))))) {
      if (!(state.focus && view.el(state.focus))) state = entry(view.layout, { ...state, zone: null });
      land(view, true);
    } else {
      const out = step(view.layout, state, key);
      state = out.state;
      carryOut(out.effect, view, key);
    }
    syncBack();
    soon();
  };

  /** A direction or a confirm inside an open field. A controller types nothing by itself, so the field gets the key, and
   *  what a browser would do with a real one is done here. */
  const typeInto = (el: HTMLElement, key: RemoteKey) => {
    const name = { up: "ArrowUp", down: "ArrowDown", left: "ArrowLeft", right: "ArrowRight", confirm: "Enter", back: "Escape" }[key];
    const keyCode = { up: 38, down: 40, left: 37, right: 39, confirm: 13, back: 27 }[key];
    ours = true;
    const free = el.dispatchEvent(new KeyboardEvent("keydown", { key: name, code: name, keyCode, bubbles: true, cancelable: true } as KeyboardEventInit));
    ours = false;
    const by = key === "right" || key === "down" ? 1 : key === "left" || key === "up" ? -1 : 0;
    if (!free || !by) return;
    if (el instanceof HTMLSelectElement) {
      const to = Math.min(Math.max(el.selectedIndex + by, 0), el.options.length - 1);
      if (to === el.selectedIndex) return;
      el.selectedIndex = to;
      el.dispatchEvent(new Event("change", { bubbles: true }));
    } else if (el instanceof HTMLInputElement && el.type === "range") {
      if ((by > 0) === (key === "right" || key === "up")) el.stepUp();
      else el.stepDown();
      el.dispatchEvent(new Event("input", { bubbles: true }));
    } else if ((el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement) && el.selectionStart !== null && (key === "left" || key === "right")) {
      const to = Math.min(Math.max((by > 0 ? el.selectionEnd! : el.selectionStart) + by, 0), el.value.length);
      el.setSelectionRange(to, to);
    }
  };

  const onPad = (e: PadEvent) => {
    const pressed = press(held, e);
    held = pressed.held;
    if (!pressed.counts) return;
    const at = document.activeElement;
    const inField = at instanceof HTMLElement && (at.matches(EDITABLE) || at.isContentEditable);
    lastInput = "remote";
    if (typing && inField) {
      // A field the keyboard was in: the controller first takes the ring back, as its first press always does.
      typing = false;
      state = { ...state, editing: false };
      act("confirm");
      return;
    }
    typing = false;
    if (state.editing && inField) {
      if (e.key !== "back" && (e.key !== "confirm" || (current && isTerminal(current)) || picking(at))) return typeInto(at, e.key);
    } else if (state.editing) state = { ...state, editing: false };
    act(e.key);
  };

  const onKeyUp = (e: KeyboardEvent) => {
    const key = remoteKey(e);
    if (!key || ours) return;
    held = press(held, { type: "up", key, at: e.timeStamp }).held;
    if (lastInput === "remote" && !typing && !state.editing) e.stopImmediatePropagation();
  };

  const onBlur = () => {
    held = press(held, { type: "blur", key: "confirm", at: now() }).held;
  };

  const onPointer = (e: PointerEvent) => {
    if (e.type === "pointermove" && !e.movementX && !e.movementY) return;
    lastInput = "pointer";
    setActive(false);
    if (e.type === "pointerdown") {
      const el = e.target instanceof Element ? e.target.closest(EDITABLE) : null;
      typing = Boolean(el);
      state = { ...state, editing: false };
    }
  };

  /** The page moves the focus by itself (a new card, a composer taking it): it does not move the ring. Only where the
   *  ring has nothing left to stand on does `settle` find it a new place. */
  const onFocusIn = (e: FocusEvent) => {
    if (ours || lastInput !== "remote" || typing) return;
    const el = e.target;
    if (!(el instanceof HTMLElement) || state.editing) return;
    if (now() < opening && isEditor(el)) {
      const view = scan(now());
      const id = view.id(el);
      const zone = id && view.layout.layers.at(-1)?.zones.find((z) => z.stops.some((s) => s.id === id));
      if (zone) {
        opening = 0;
        state = { ...state, zone: zone.id, focus: id, editing: false, by: "page" };
        land(view, false);
        return;
      }
    }
    if (current && el === typingTarget(current)) focusEl(current.parentElement ?? current); // marked, not opened
    else if (current?.isConnected && active && current.checkVisibility() && !current.closest("[inert]") && depth === overlays().length && where() === page) {
      focusEl(isEditor(current) ? current.parentElement ?? current : current);
    } else soon();
  };

  /** The browser's own Back or Forward brought the page back: the ring goes to where it was left there. */
  const onPop = () => {
    if (where() !== page && pages.has(where())) arriving = { until: now() + ARRIVE_MS, back: true };
    soon();
  };

  const stopPads = watchPads(onPad);
  const watch = new MutationObserver((all) => {
    const records = all.filter((r) => r.target !== ring);
    if (!records.length) return;
    grown ||= records.some((r) => r.type === "childList" && r.addedNodes.length > 0);
    soon();
  });
  watch.observe(document.body, { subtree: true, childList: true, attributes: true });
  addEventListener("keydown", onKey, true);
  addEventListener("keyup", onKeyUp, true);
  addEventListener("blur", onBlur);
  addEventListener("pointermove", onPointer, true);
  addEventListener("pointerdown", onPointer, true);
  addEventListener("focusin", onFocusIn, true);
  addEventListener("popstate", onPop);

  return () => {
    stopped = true;
    cancelAnimationFrame(frame);
    later.forEach(clearTimeout);
    watch.disconnect();
    removeEventListener("keydown", onKey, true);
    removeEventListener("keyup", onKeyUp, true);
    removeEventListener("blur", onBlur);
    removeEventListener("pointermove", onPointer, true);
    removeEventListener("pointerdown", onPointer, true);
    removeEventListener("focusin", onFocusIn, true);
    removeEventListener("popstate", onPop);
    stopPads();
    syncBack();
    unpark();
    document.documentElement.removeAttribute("data-remote-on");
    ring.remove();
    style.remove();
  };
}
