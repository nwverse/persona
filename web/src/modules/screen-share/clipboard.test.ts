// @vitest-environment jsdom
// The clipboard between the browser and the live screen (#34991): what the remote copies lands here, Ctrl/Cmd+V sends
// this clipboard before V reaches the remote, and a refusing browser leaves the panel's way.
import { describe, expect, it, vi } from "vitest";
import { clipboardSync, isPasteKey, PASTE_DELAY_MS, type ClipboardRFB, type ClipboardState, type LocalClipboard } from "./clipboard";

class FakeRFB extends EventTarget implements ClipboardRFB {
  pasted: string[] = [];
  keys: [number, string | null, boolean | undefined][] = [];
  log: string[] = [];
  clipboardPasteFrom(text: string) {
    this.pasted.push(text);
    this.log.push(`paste:${text}`);
  }
  sendKey(keysym: number, code: string | null, down?: boolean) {
    this.keys.push([keysym, code, down]);
    this.log.push(`key:${keysym.toString(16)}`);
  }
  copy(text: string) {
    this.dispatchEvent(new CustomEvent("clipboard", { detail: { text } }));
  }
}

const flush = async () => {
  for (let i = 0; i < 5; i++) await Promise.resolve();
};
const keydown = (init: KeyboardEventInit) => new KeyboardEvent("keydown", { code: "KeyV", key: "v", ...init });

function setup(local: LocalClipboard, opts: { control?: boolean; fallback?: (t: string) => Promise<boolean> } = {}) {
  const rfb = new FakeRFB();
  const states: ClipboardState[] = [];
  let control = opts.control ?? true;
  const waits: number[] = [];
  const sync = clipboardSync({
    rfb,
    local,
    inControl: () => control,
    onState: (s) => states.push(s),
    writeFallback: opts.fallback,
    wait: async (ms) => void waits.push(ms),
  });
  return { rfb, sync, states, waits, last: () => states.at(-1)!, setControl: (on: boolean) => (control = on) };
}

describe("isPasteKey", () => {
  it("is Ctrl+V or Cmd+V, with Shift too, never with Alt or bare", () => {
    expect(isPasteKey({ code: "KeyV", key: "v", ctrlKey: true, metaKey: false, altKey: false })).toBe(true);
    expect(isPasteKey({ code: "KeyV", key: "v", ctrlKey: false, metaKey: true, altKey: false })).toBe(true);
    expect(isPasteKey({ code: "KeyV", key: "V", ctrlKey: true, metaKey: false, altKey: false })).toBe(true);
    // a layout where V sits elsewhere still says key "v"
    expect(isPasteKey({ code: "Period", key: "v", ctrlKey: true, metaKey: false, altKey: false })).toBe(true);
    expect(isPasteKey({ code: "KeyV", key: "v", ctrlKey: false, metaKey: false, altKey: false })).toBe(false);
    expect(isPasteKey({ code: "KeyV", key: "v", ctrlKey: true, metaKey: false, altKey: true })).toBe(false);
    expect(isPasteKey({ code: "KeyC", key: "c", ctrlKey: true, metaKey: false, altKey: false })).toBe(false);
  });
});

describe("remote → this clipboard", () => {
  it("writes what the remote copies, UTF-8 included, and says it is here", async () => {
    const write = vi.fn(async () => {});
    const { rfb, last } = setup({ write });
    rfb.copy("héllo 中文 🙂");
    expect(last()).toMatchObject({ remote: "héllo 中文 🙂", copied: false });
    await flush();
    expect(write).toHaveBeenCalledWith("héllo 中文 🙂");
    expect(last()).toMatchObject({ remote: "héllo 中文 🙂", copied: true });
  });

  it("keeps it for the panel when the browser refuses, and the panel's Copy falls back to a click's copy", async () => {
    const write = vi.fn(async () => {
      throw new DOMException("not allowed", "NotAllowedError");
    });
    const fallback = vi.fn(async () => true);
    const { rfb, sync, last } = setup({ write }, { fallback });
    rfb.copy("token-123");
    await flush();
    expect(last()).toMatchObject({ remote: "token-123", copied: false });
    expect(await sync.copyRemote()).toBe(true);
    expect(fallback).toHaveBeenCalledWith("token-123");
    expect(last().copied).toBe(true);
  });

  it("a browser with no Async Clipboard keeps the text too", async () => {
    const { rfb, sync, last } = setup({});
    rfb.copy("x");
    await flush();
    expect(last()).toMatchObject({ remote: "x", copied: false });
    expect(await sync.copyRemote()).toBe(false);
  });

  it("stops listening when stopped", async () => {
    const { rfb, sync, states } = setup({ write: async () => {} });
    sync.stop();
    rfb.copy("late");
    await flush();
    expect(states).toEqual([]);
  });
});

describe("this clipboard → remote", () => {
  it("Ctrl+V reads this clipboard, sends it, waits, then presses V on the remote", async () => {
    const { rfb, sync, waits } = setup({ read: async () => "from here" });
    expect(sync.key(keydown({ ctrlKey: true }))).toBe(true);
    await flush();
    expect(rfb.log).toEqual(["paste:from here", "key:76"]);
    expect(rfb.keys).toEqual([[0x76, "KeyV", undefined]]);
    expect(waits).toEqual([PASTE_DELAY_MS]);
  });

  it("Ctrl+Shift+V presses Shift's V, and text the remote already holds is not sent again", async () => {
    const { rfb, sync, waits } = setup({ read: async () => "same", write: async () => {} });
    rfb.copy("same");
    expect(sync.key(keydown({ ctrlKey: true, shiftKey: true, key: "V" }))).toBe(true);
    await flush();
    expect(rfb.pasted).toEqual([]);
    expect(rfb.keys).toEqual([[0x56, "KeyV", undefined]]);
    expect(waits).toEqual([]);
  });

  it("sends local text again after the remote copied something else", async () => {
    let local = "A";
    const { rfb, sync } = setup({ read: async () => local, write: async () => {} });
    sync.key(keydown({ ctrlKey: true }));
    await flush();
    rfb.copy("B");
    local = "A";
    sync.key(keydown({ ctrlKey: true }));
    await flush();
    expect(rfb.pasted).toEqual(["A", "A"]);
  });

  it("a refused read says so for the panel and still presses V (the remote pastes its own clipboard)", async () => {
    const { rfb, sync, last } = setup({
      read: async () => {
        throw new DOMException("denied", "NotAllowedError");
      },
    });
    expect(sync.key(keydown({ metaKey: true }))).toBe(true);
    await flush();
    expect(last().readRefused).toBe(true);
    expect(rfb.pasted).toEqual([]);
    expect(rfb.keys).toEqual([[0x76, "KeyV", undefined]]);
  });

  it("leaves the key alone view only, for other keys, and where nothing can be read", () => {
    const viewOnly = setup({ read: async () => "x" }, { control: false });
    expect(viewOnly.sync.key(keydown({ ctrlKey: true }))).toBe(false);
    const other = setup({ read: async () => "x" });
    expect(other.sync.key(keydown({ ctrlKey: true, code: "KeyC", key: "c" }))).toBe(false);
    expect(other.sync.key(new KeyboardEvent("keyup", { code: "KeyV", key: "v", ctrlKey: true }))).toBe(false);
    const none = setup({});
    expect(none.sync.key(keydown({ ctrlKey: true }))).toBe(false);
  });

  it("the panel's box sends only in control", () => {
    const s = setup({});
    s.sync.send("typed");
    expect(s.rfb.pasted).toEqual(["typed"]);
    expect(s.last().sent).toBe("typed");
    s.setControl(false);
    s.sync.send("later");
    expect(s.rfb.pasted).toEqual(["typed"]);
  });
});

describe("pull on coming back", () => {
  it("sends changed text only where reading needs no prompt", async () => {
    const read = vi.fn(async () => "copied elsewhere");
    const granted = setup({ read, readAllowed: async () => true });
    await granted.sync.pull();
    expect(granted.rfb.pasted).toEqual(["copied elsewhere"]);
    await granted.sync.pull();
    expect(granted.rfb.pasted).toEqual(["copied elsewhere"]); // unchanged: not sent twice

    const read2 = vi.fn(async () => "x");
    const prompt = setup({ read: read2, readAllowed: async () => false });
    await prompt.sync.pull();
    expect(read2).not.toHaveBeenCalled(); // never a permission prompt or paste popup by itself
    expect(prompt.rfb.pasted).toEqual([]);
  });

  it("does nothing view only, and never echoes the remote's own text back", async () => {
    const viewOnly = setup({ read: async () => "x", readAllowed: async () => true }, { control: false });
    await viewOnly.sync.pull();
    expect(viewOnly.rfb.pasted).toEqual([]);

    const echo = setup({ read: async () => "remote text", readAllowed: async () => true, write: async () => {} });
    echo.rfb.copy("remote text");
    await flush();
    await echo.sync.pull();
    expect(echo.rfb.pasted).toEqual([]);
  });
});
