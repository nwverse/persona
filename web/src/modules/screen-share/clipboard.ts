// The clipboard between this browser and the live screen (#34991). noVNC carries it on the wire both ways: ServerCutText
// (and the Extended Clipboard pseudo-encoding, UTF-8) arrives as its `clipboard` event, and `clipboardPasteFrom` sends
// ClientCutText. Both work only while the user is in control (noVNC drops them view only). What the browser lets the
// page do with its own clipboard decides the rest:
//
// - Remote → here: each text the remote desktop copies is written to this clipboard (Async Clipboard API). A browser
//   that refuses (no recent key press or click, as Safari asks) writes it on the next click or key press on the
//   screen (`gesture`), within GESTURE_RETRY_MS: later, it could overwrite something copied here since.
// - A Mac's text goes through its node instead (`node`, ./clipboard-node): RFB cut text is Latin-1 alone there, so
//   Chinese or emoji arrived as "?". A copy there is read back through it, and RFB's path is the fallback both ways.
// - The paste itself is pressed afresh: the modifiers this browser's key presses put down on the remote go up (noVNC
//   sends a Mac's left Cmd as Alt), then Cmd+V on a Mac, Ctrl+V on Linux or Windows.
// - Here → remote: Ctrl/Cmd+V while in control lets the browser paste natively into a hidden box (`catchPaste`): its
//   `paste` event carries the text with no permission and no prompt in any browser (Guacamole's and xterm.js's way).
//   Where no paste comes, the Async Clipboard read is tried (the key press is the gesture it asks for). The text goes
//   over, then the paste shortcut is pressed on the remote so its app pastes it. Coming back to the page sends what changed, but only
//   where reading is already allowed: it never asks for permission or shows a paste prompt by itself.
// A manual clipboard panel (noVNC's, Guacamole's and KasmVNC's way) waits on the screen page's UI-governance audit
// (#34991's follow-up); everything here works without a control.

import type { NodeClipboard } from "./clipboard-node";

/** The part of noVNC's RFB this uses. */
export type ClipboardRFB = Pick<EventTarget, "addEventListener" | "removeEventListener"> & {
  clipboardPasteFrom(text: string): void;
  sendKey(keysym: number, code: string | null, down?: boolean): void;
};

/** This browser's clipboard, as far as it lets the page at it. */
export type LocalClipboard = {
  read?: () => Promise<string>;
  write?: (text: string) => Promise<void>;
  /** Whether reading is allowed without asking: "granted", or anything else (asked, refused, or no way to tell). */
  readAllowed?: () => Promise<boolean>;
};

export function browserClipboard(nav: Navigator | undefined = typeof navigator === "undefined" ? undefined : navigator): LocalClipboard {
  const c = nav?.clipboard;
  return {
    read: c?.readText ? () => c.readText() : undefined,
    write: c?.writeText ? (text) => c.writeText(text) : undefined,
    readAllowed: async () => {
      try {
        const s = await nav?.permissions?.query({ name: "clipboard-read" as PermissionName });
        return s?.state === "granted";
      } catch {
        return false; // Firefox and Safari know no such permission: they ask on every read
      }
    },
  };
}

export type ClipboardState = {
  /** The remote desktop's last copied text, and whether it is on this clipboard too. */
  remote: string | null;
  copied: boolean;
  /** The last text sent to the remote clipboard. */
  sent: string | null;
};

export const emptyClipboard: ClipboardState = { remote: null, copied: false, sent: null };

const XK_v = 0x76;
const XK_V = 0x56;
const XK_Shift_L = 0xffe1;
const XK_Control_L = 0xffe3;
const XK_Super_L = 0xffeb; // Command, to macOS's Screen Sharing
/** The modifier keys by `code`: what noVNC 1.7 sends for each, from a Mac or iOS browser and from any other. */
const MODIFIERS: Record<string, [mac: number, other: number]> = {
  ShiftLeft: [0xffe1, 0xffe1],
  ShiftRight: [0xffe2, 0xffe2],
  ControlLeft: [0xffe3, 0xffe3],
  ControlRight: [0xffe4, 0xffe4],
  AltLeft: [0xff7e, 0xffe9],
  AltRight: [0xfe03, 0xffea],
  MetaLeft: [0xffe9, 0xffeb],
  MetaRight: [0xffeb, 0xffec],
};
/** Keys that can submit or move away from where a paste was meant to go. */
const movesOn = (e: KeyboardEvent) => e.ctrlKey || e.metaKey || e.altKey || /^(Enter|NumpadEnter|Tab|Escape)$/.test(e.code);
const modifierCode = (code: string): string | null => {
  const c = code.replace(/^OS(Left|Right)$/, "Meta$1");
  return Object.hasOwn(MODIFIERS, c) ? c : null;
};
const appleBrowser = () => typeof navigator !== "undefined" && /mac|iphone|ipad|ipod/i.test(navigator.platform);
/** What a Mac's Latin-1 cut text makes of a string. */
const latin1 = (text: string) => text.replace(/[^\x00-\xff]/gu, "?");
/** How long the remote gets to take the text before V is pressed there. With the Extended Clipboard the server asks
 *  for the text after a notify, a round trip; pressed at once, the remote app could paste what was there before. */
export const PASTE_DELAY_MS = 120;
/** How long after the remote copied a refused text the next gesture on the screen still writes it here. */
export const GESTURE_RETRY_MS = 30_000;

/** Whether a key press is the paste shortcut: Ctrl+V or Cmd+V (Shift too, a terminal's paste), not with Alt. */
export function isPasteKey(e: Pick<KeyboardEvent, "code" | "key" | "ctrlKey" | "metaKey" | "altKey">): boolean {
  if (e.altKey || !(e.ctrlKey || e.metaKey)) return false;
  return e.code === "KeyV" || e.key === "v" || e.key === "V";
}

export type ClipboardSync = {
  /** A click or key press on the screen: a remote text the browser refused to write goes now, inside the gesture. */
  gesture(): void;
  /** Coming back to the page: what this clipboard holds now goes over when reading needs no prompt and it changed. */
  pull(): Promise<void>;
  /** A key press on the screen. "native": the paste shortcut, left to the browser to paste into the hidden box (the
   *  caller stops it reaching noVNC, but not its default); "taken": the paste shortcut, handled here (the caller stops
   *  it and its default); false: not for the clipboard. */
  key(e: KeyboardEvent): "native" | "taken" | false;
  /** A key released anywhere on the page. */
  keyUp(e: KeyboardEvent): void;
  /** Before a click: a paste still on its way is not pressed after it (it would land wherever the click goes), and a
   *  modifier still held here, let go on the remote by a paste, goes down there again. */
  pointer(): void;
  /** The window lost focus: no modifier stays down. */
  blur(): void;
  /** Control is being given up: the same, and nothing still on its way is sent or pressed, now or once taken again. */
  release(): void;
  stop(): void;
};

export function clipboardSync({
  rfb,
  local,
  inControl,
  onState,
  catchPaste,
  wait = (ms) => new Promise((r) => setTimeout(r, ms)),
  now = () => Date.now(),
  node,
  remoteMac = false,
  localMac = appleBrowser(),
}: {
  rfb: ClipboardRFB;
  local: LocalClipboard;
  inControl: () => boolean;
  /** What the sync knows, after each change (tests read it; the page shows nothing of it). */
  onState?: (s: ClipboardState) => void;
  /** Called during the paste shortcut's keydown: moves focus where the browser's own paste lands and resolves with
   *  its text, or null when none came (an empty or non-text clipboard). */
  catchPaste?: () => Promise<string | null>;
  wait?: (ms: number) => Promise<void>;
  now?: () => number;
  /** A Mac's clipboard through its node; absent for a Linux or Windows desktop. */
  node?: NodeClipboard;
  /** The remote is a Mac: it pastes with Cmd+V, any other with Ctrl+V. */
  remoteMac?: boolean;
  /** This browser is on a Mac or iOS (noVNC maps its modifiers differently). */
  localMac?: boolean;
}): ClipboardSync {
  let state = emptyClipboard;
  let stopped = false;
  let copyGen = 0;
  let syncEpoch = 0;
  let pullSeq = 0;
  let pasteSeq = 0;
  let remoteHas: string | null = null; // what the remote clipboard holds as far as this page knows: copied there, or sent
  let pending: { text: string; at: number } | null = null; // a remote text the browser refused to write, for the next gesture
  let sentToNode: string | null = null; // written through the node: the Mac announces it back, maybe as Latin-1
  let reading = 0; // the copyGen of a Mac copy announced and still being read through the node
  const held = new Map<string, number>(); // modifiers down on this keyboard: code → the keysym noVNC sent
  const released = new Set<string>(); // of those, the ones a paste let go on the remote
  const restored = new Map<string, number>(); // put down again here: noVNC may never release these itself
  let inputSeq = 0; // clicks, and keys that move on: a paste still on its way is not pressed after one

  const set = (s: Partial<ClipboardState>) => {
    if (stopped) return;
    state = { ...state, ...s };
    onState?.(state);
  };
  const write = async (text: string): Promise<boolean> => {
    if (!local.write) return false;
    try {
      await local.write(text);
      return true;
    } catch {
      return false;
    }
  };
  const read = async (): Promise<string | null> => {
    if (!local.read) return null;
    try {
      return await local.read();
    } catch {
      return null;
    }
  };
  /** Puts text on the remote clipboard: which way it went, or null when `stale` said to leave it. */
  const send = async (text: string, stale: () => boolean, yieldsToCopy = false): Promise<"node" | "rfb" | null> => {
    if (stale()) return null;
    syncEpoch++;
    const gen = copyGen;
    let way: "node" | "rfb" = "rfb";
    if (node) {
      sentToNode = text;
      try {
        await node.write(text, () => !stale());
        way = "node";
      } catch {
        // an older hub or node, or out of reach: RFB's own clipboard, which announces nothing back
        sentToNode = null;
        // a focus sync gives way to what the remote copied meanwhile
        if (yieldsToCopy && gen !== copyGen) return null;
      }
      if (stale()) return null;
    }
    if (way === "rfb") rfb.clipboardPasteFrom(text);
    // whether a Mac took RFB's text nothing says (some of its apps do not): the node is tried again next time
    remoteHas = way === "rfb" && node ? null : text;
    set({ sent: text });
    return way;
  };
  // What the remote already holds needs no trip (and a text it just copied is not sent back to it).
  const fresh = (text: string) => text !== "" && text !== remoteHas;

  const take = (text: string, gen: number) => {
    remoteHas = text;
    set({ remote: text, copied: false });
    const at = now();
    void write(text).then((ok) => {
      if (stopped || gen !== copyGen) return;
      if (ok) set({ copied: true });
      else pending = { text, at };
    });
  };
  const onClipboard = (e: Event) => {
    const text = (e as CustomEvent<{ text?: string }>).detail?.text;
    if (typeof text !== "string") return;
    const gen = ++copyGen;
    syncEpoch++;
    pending = null;
    if (!node) return take(text, gen);
    if (!inControl()) return;
    if (sentToNode === null) reading = gen;
    const done = () => {
      if (reading === gen) reading = 0;
    };
    const late = () => stopped || !inControl() || gen !== copyGen;
    const cutText = () => {
      // our own write announced back as Latin-1, once
      const echo = sentToNode !== null && text === latin1(sentToNode);
      sentToNode = null;
      if (!echo && text !== "") take(text, gen);
    };
    void node.read().then(
      (real) => {
        done();
        if (late()) return;
        if (real === "") return cutText();
        if (real !== sentToNode) return take(real, gen);
        // our own write coming back: this clipboard is where it came from
        sentToNode = null;
        remoteHas = real;
        set({ remote: real, copied: true });
      },
      () => {
        done();
        if (!late()) cutText();
      },
    );
  };
  rfb.addEventListener("clipboard", onClipboard);

  const restore = () => {
    if (stopped || !inControl()) return;
    for (const code of released) {
      const keysym = held.get(code);
      if (keysym === undefined) continue;
      rfb.sendKey(keysym, code, true);
      restored.set(code, keysym);
    }
    released.clear();
  };
  // noVNC never sees a release that lands in the hidden paste box, nor knows of a key put down again here: release it
  // here too (one it does release as well is up already)
  const letGo = (code: string) => {
    const keysym = restored.get(code) ?? held.get(code);
    restored.delete(code);
    held.delete(code);
    released.delete(code);
    if (keysym !== undefined) rfb.sendKey(keysym, code, false);
  };
  const letAllGo = () => {
    for (const code of new Set([...held.keys(), ...restored.keys()])) letGo(code);
  };

  /** The remote's own paste shortcut, with nothing else held there. `before`: the modifiers down at the key press (one
   *  let go since may have been released into the hidden box, where noVNC never saw it). */
  const pressPaste = (keysym: number, shift: boolean, before: [string, number][]) => {
    const [mod, modCode] = remoteMac ? [XK_Super_L, "MetaLeft"] : [XK_Control_L, "ControlLeft"];
    const down = new Map([...before, ...held]);
    const same = (code: string, sym: number) => code === modCode || sym === mod;
    for (const [code, sym] of down) if (same(code, sym)) rfb.sendKey(sym, code, false);
    // the paste modifier first: an Alt or Windows key let go on its own would open a menu there
    rfb.sendKey(mod, modCode, true);
    for (const [code, sym] of down) if (!same(code, sym)) rfb.sendKey(sym, code, false);
    if (shift) rfb.sendKey(XK_Shift_L, "ShiftLeft", true);
    rfb.sendKey(keysym, "KeyV");
    if (shift) rfb.sendKey(XK_Shift_L, "ShiftLeft", false);
    rfb.sendKey(mod, modCode, false);
    restored.clear();
    for (const code of held.keys()) released.add(code);
  };

  return {
    pointer() {
      inputSeq++;
      restore();
    },
    keyUp(e) {
      const code = modifierCode(e.code);
      if (code) letGo(code);
    },
    blur: letAllGo,
    release() {
      letAllGo();
      pending = null;
      copyGen++;
      syncEpoch++;
      pullSeq++;
      pasteSeq++;
    },
    gesture() {
      const p = pending;
      if (!p || stopped || !inControl()) return;
      const gen = copyGen;
      pending = null;
      if (now() - p.at > GESTURE_RETRY_MS) return;
      // called inside the event handler: the write starts while the gesture counts
      void write(p.text).then((ok) => {
        if (ok && !stopped && gen === copyGen) set({ copied: true });
      });
    },
    async pull() {
      if (stopped || !inControl() || !local.read || !local.readAllowed) return;
      const seq = ++pullSeq;
      const epoch = syncEpoch;
      let allowed = false;
      try {
        allowed = await local.readAllowed();
      } catch {
        return;
      }
      if (!allowed || stopped || !inControl() || seq !== pullSeq || epoch !== syncEpoch) return;
      const text = await read();
      if (stopped || !inControl() || seq !== pullSeq || epoch !== syncEpoch) return;
      if (text !== null && fresh(text)) await send(text, () => stopped || !inControl() || seq !== pullSeq, true);
    },
    key(e) {
      if (stopped || !inControl() || e.type !== "keydown") return false;
      const modifier = modifierCode(e.code);
      if (modifier) {
        held.set(modifier, MODIFIERS[modifier][localMac ? 0 : 1]);
        released.delete(modifier);
        return false;
      }
      if (!isPasteKey(e)) {
        if (movesOn(e)) inputSeq++;
        restore();
        return false;
      }
      // nothing to read: the key goes on as it is, and pastes the remote's own clipboard
      if (!catchPaste && !local.read) return false;
      const shift = e.shiftKey;
      const keysym = shift ? XK_V : XK_v;
      const before = [...held];
      const input = inputSeq;
      // the Mac copied something this clipboard does not have yet: the shortcut alone pastes it, never the older text
      const newerThere = reading !== 0 && reading === copyGen;
      const seq = ++pasteSeq;
      syncEpoch++;
      const caught = catchPaste?.(); // now, while the key is down: the browser pastes after this handler
      void (async () => {
        let text = caught ? await caught : null;
        if (stopped || !inControl() || seq !== pasteSeq) return;
        if (text === null) text = await read();
        if (stopped || !inControl() || seq !== pasteSeq) return;
        // nothing to send (refused, empty or not text): the shortcut alone pastes what the remote holds
        if (!newerThere && text !== null && fresh(text)) {
          const way = await send(text, () => stopped || !inControl() || seq !== pasteSeq);
          // the node answers once the Mac has the text; RFB's clipboard says nothing
          if (way === "rfb") await wait(PASTE_DELAY_MS);
        }
        if (!stopped && inControl() && seq === pasteSeq && input === inputSeq) pressPaste(keysym, shift, before);
      })();
      return caught ? "native" : "taken";
    },
    stop() {
      stopped = true;
      pending = null;
      held.clear();
      released.clear();
      copyGen++;
      syncEpoch++;
      pullSeq++;
      pasteSeq++;
      (catchPaste as PasteCatcherFn | undefined)?.cancel?.();
      rfb.removeEventListener("clipboard", onClipboard);
    },
  };
}

/** How long the hidden box waits for the browser's paste before the Async Clipboard read is tried. */
export const PASTE_WAIT_MS = 300;

export type PasteCatcherFn = (() => Promise<string | null>) & {
  /** Cancels any pending hidden paste box without calling `refocus`. */
  cancel?: () => void;
};

/** The hidden box the browser's own paste lands in (`catchPaste`): focused at once, resolved with the pasted text (or
 *  null after PASTE_WAIT_MS), then removed and `refocus` called so the screen takes the keys again. */
export function pasteCatcher(doc: Document, refocus: () => void): PasteCatcherFn {
  let activeCancel: (() => void) | null = null;
  const catchOne: PasteCatcherFn = () => {
    activeCancel?.();
    const box = doc.createElement("textarea");
    box.setAttribute("aria-hidden", "true");
    box.tabIndex = -1;
    box.style.cssText = "position:fixed;top:0;left:0;width:1px;height:1px;opacity:0;pointer-events:none";
    doc.body.append(box);
    box.focus({ preventScroll: true });
    return new Promise((resolve) => {
      let done = false;
      const finish = (text: string | null, shouldRefocus: boolean) => {
        if (done) return;
        done = true;
        if (activeCancel === cancel) activeCancel = null;
        clearTimeout(timer);
        box.remove();
        if (shouldRefocus) refocus();
        resolve(text);
      };
      const cancel = () => finish(null, false);
      activeCancel = cancel;
      const timer = setTimeout(() => finish(null, true), PASTE_WAIT_MS);
      box.addEventListener("paste", (e) => {
        const text = e.clipboardData?.getData("text/plain") ?? "";
        e.preventDefault();
        finish(text === "" ? null : text, true);
      });
    });
  };
  catchOne.cancel = () => {
    activeCancel?.();
  };
  return catchOne;
}
