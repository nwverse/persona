// The clipboard between this browser and the live screen (#34991). noVNC carries it on the wire both ways: ServerCutText
// (and the Extended Clipboard pseudo-encoding, UTF-8) arrives as its `clipboard` event, and `clipboardPasteFrom` sends
// ClientCutText. Both work only while the user is in control (noVNC drops them view only). What the browser lets the
// page do with its own clipboard decides the rest:
//
// - Remote → here: each text the remote desktop copies is written to this clipboard (Async Clipboard API). A browser
//   that refuses (no recent key press or click, as Safari asks) keeps it for the clipboard panel's Copy button.
// - Here → remote: Ctrl/Cmd+V while in control reads this clipboard (the key press is the gesture every browser asks
//   for), sends it, then presses V on the remote so its app pastes it. Coming back to the page sends what changed, but
//   only where reading is already allowed: it never asks for permission or shows a paste prompt by itself.
// - Either way refused: the panel's boxes copy and send by hand (as noVNC's own clipboard panel, Guacamole's and
//   KasmVNC's do).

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
  /** The browser refused to read its clipboard: the panel's box is the way left. */
  readRefused: boolean;
};

export const emptyClipboard: ClipboardState = { remote: null, copied: false, sent: null, readRefused: false };

const XK_v = 0x76;
const XK_V = 0x56;
/** How long the remote gets to take the text before V is pressed there. With the Extended Clipboard the server asks
 *  for the text after a notify, a round trip; pressed at once, the remote app could paste what was there before. */
export const PASTE_DELAY_MS = 120;

/** Whether a key press is the paste shortcut: Ctrl+V or Cmd+V (Shift too, a terminal's paste), not with Alt. */
export function isPasteKey(e: Pick<KeyboardEvent, "code" | "key" | "ctrlKey" | "metaKey" | "altKey">): boolean {
  if (e.altKey || !(e.ctrlKey || e.metaKey)) return false;
  return e.code === "KeyV" || e.key === "v" || e.key === "V";
}

export type ClipboardSync = {
  /** Copies the remote text here from a click (the panel's Copy): true once it is on this clipboard. */
  copyRemote(): Promise<boolean>;
  /** Sends text to the remote clipboard (the panel's box). */
  send(text: string): void;
  /** Coming back to the page: what this clipboard holds now goes over when reading needs no prompt and it changed. */
  pull(): Promise<void>;
  /** A key press on the screen; true when it was the paste shortcut and is taken (the caller stops the event). */
  key(e: KeyboardEvent): boolean;
  stop(): void;
};

export function clipboardSync({
  rfb,
  local,
  inControl,
  onState,
  writeFallback,
  wait = (ms) => new Promise((r) => setTimeout(r, ms)),
}: {
  rfb: ClipboardRFB;
  local: LocalClipboard;
  inControl: () => boolean;
  onState: (s: ClipboardState) => void;
  /** A copy that needs no Async Clipboard (a click's execCommand), for the Copy button only. */
  writeFallback?: (text: string) => Promise<boolean>;
  wait?: (ms: number) => Promise<void>;
}): ClipboardSync {
  let state = emptyClipboard;
  let stopped = false;
  let remoteHas: string | null = null; // what the remote clipboard holds as far as this page knows: copied there, or sent

  const set = (s: Partial<ClipboardState>) => {
    if (stopped) return;
    state = { ...state, ...s };
    onState(state);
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
  const send = (text: string) => {
    if (stopped || !inControl()) return;
    rfb.clipboardPasteFrom(text);
    remoteHas = text;
    set({ sent: text });
  };
  // What the remote already holds needs no trip (and a text it just copied is not sent back to it).
  const fresh = (text: string) => text !== "" && text !== remoteHas;

  const onClipboard = (e: Event) => {
    const text = (e as CustomEvent<{ text?: string }>).detail?.text;
    if (typeof text !== "string") return;
    remoteHas = text;
    set({ remote: text, copied: false });
    void write(text).then((ok) => {
      if (ok && state.remote === text) set({ copied: true });
    });
  };
  rfb.addEventListener("clipboard", onClipboard);

  return {
    async copyRemote() {
      const text = state.remote;
      if (text === null) return false;
      const ok = (await write(text)) || (writeFallback ? await writeFallback(text) : false);
      if (ok && state.remote === text) set({ copied: true });
      return ok;
    },
    send,
    async pull() {
      if (stopped || !inControl() || !local.read || !local.readAllowed || !(await local.readAllowed())) return;
      const text = await read();
      if (text !== null && fresh(text)) send(text);
    },
    key(e) {
      if (stopped || !inControl() || e.type !== "keydown" || !isPasteKey(e)) return false;
      if (!local.read) return false; // nothing to read: the key goes on as it is, and pastes the remote's own clipboard
      const keysym = e.shiftKey ? XK_V : XK_v;
      void (async () => {
        const text = await read();
        if (text === null) set({ readRefused: true });
        else {
          if (state.readRefused) set({ readRefused: false });
          if (fresh(text)) {
            send(text);
            await wait(PASTE_DELAY_MS);
          }
        }
        // The modifier went to the remote with its own key press: V there now, down and up (its release here is one
        // noVNC never saw go down, so it drops it).
        if (!stopped && inControl()) rfb.sendKey(keysym, "KeyV");
      })();
      return true;
    },
    stop() {
      stopped = true;
      rfb.removeEventListener("clipboard", onClipboard);
    },
  };
}
