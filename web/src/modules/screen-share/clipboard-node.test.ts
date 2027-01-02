// A Mac's clipboard goes through its node, so Chinese and emoji survive, and the paste shortcut is pressed afresh on
// the remote, whichever of Mac, Windows and Linux each side is.
import { beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", () => ({ api }));
import { clipboardSync, PASTE_DELAY_MS, type ClipboardRFB, type ClipboardState, type LocalClipboard } from "./clipboard";
import { nodeClipboard, type NodeClipboard } from "./clipboard-node";

const TEXT = "中文剪贴板 🙂👨‍👩‍👧 café";
const MANGLED = TEXT.replace(/[^\x00-\xff]/gu, "?");
const CTRL = 0xffe3, CMD = 0xffeb, ALT = 0xffe9, SHIFT = 0xffe1, V = 0x76;

class FakeRFB extends EventTarget implements ClipboardRFB {
  pasted: string[] = [];
  keys: [number, boolean | undefined][] = [];
  clipboardPasteFrom(text: string) {
    this.pasted.push(text);
  }
  sendKey(keysym: number, _code: string | null, down?: boolean) {
    this.keys.push([keysym, down]);
  }
  copy(text: string) {
    this.dispatchEvent(new CustomEvent("clipboard", { detail: { text } }));
  }
}

const flush = async () => {
  for (let i = 0; i < 20; i++) await Promise.resolve();
};
const key = (code: string, init: Partial<KeyboardEvent> = {}) =>
  ({ type: "keydown", code, key: code === "KeyV" ? "v" : code, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, ...init }) as KeyboardEvent;

function setup(o: { mac: boolean; localMac?: boolean; node?: NodeClipboard; local?: string }) {
  const rfb = new FakeRFB();
  const local = { read: vi.fn(async () => o.local ?? TEXT), write: vi.fn(async (_: string) => {}), readAllowed: vi.fn(async () => true) } satisfies LocalClipboard;
  const node = o.node ?? (o.mac ? { read: vi.fn(async () => TEXT), write: vi.fn(async (_: string) => {}) } : undefined);
  const waits: number[] = [];
  const states: ClipboardState[] = [];
  const control = { on: true };
  const sync = clipboardSync({
    rfb, local, node, remoteMac: o.mac, localMac: o.localMac ?? false,
    inControl: () => control.on, onState: (s) => states.push(s), wait: async (ms) => void waits.push(ms),
  });
  return { rfb, local, node, waits, states, control, sync };
}

beforeEach(() => {
  api.mockReset();
});

describe("paste, both directions of Mac and Windows/Linux", () => {
  const cases = [
    // browser, the modifier held, what noVNC sent for it, the remote, the shortcut's modifier
    { from: "Mac left Cmd", localMac: true, code: "MetaLeft", sent: ALT, mac: false, mod: CTRL },
    { from: "Mac left Cmd", localMac: true, code: "MetaLeft", sent: ALT, mac: true, mod: CMD },
    { from: "Mac right Cmd", localMac: true, code: "MetaRight", sent: CMD, mac: true, mod: CMD },
    { from: "Mac right Cmd", localMac: true, code: "MetaRight", sent: CMD, mac: false, mod: CTRL },
    { from: "Windows/Linux Ctrl", localMac: false, code: "ControlLeft", sent: CTRL, mac: true, mod: CMD },
    { from: "Windows/Linux Ctrl", localMac: false, code: "ControlLeft", sent: CTRL, mac: false, mod: CTRL },
  ];
  it.each(cases)("$from to a Mac: $mac releases what is held and presses the remote's shortcut", async (c) => {
    const { rfb, sync, node, waits } = setup({ mac: c.mac, localMac: c.localMac });
    sync.key(key(c.code));
    expect(sync.key(key("KeyV", c.code.startsWith("Meta") ? { metaKey: true } : { ctrlKey: true }))).toBe("taken");
    await flush();
    if (c.mac) {
      expect(node!.write).toHaveBeenCalledWith(TEXT, expect.any(Function));
      expect(rfb.pasted).toEqual([]);
      expect(waits).toEqual([]);
    } else {
      expect(rfb.pasted).toEqual([TEXT]);
      expect(waits).toEqual([PASTE_DELAY_MS]);
    }
    // the held one is up before V, and only the shortcut's modifier is down as V goes
    const v = rfb.keys.findIndex(([k]) => k === V);
    const down = new Set([c.sent]);
    for (const [k, d] of rfb.keys.slice(0, v)) if (d) down.add(k); else down.delete(k);
    expect([...down]).toEqual([c.mod]);
    expect(rfb.keys.slice(v + 1)).toEqual([[c.mod, false]]);
  });

  it("presses the paste modifier before letting an Alt go, so no menu opens there", async () => {
    const { rfb, sync } = setup({ mac: false, localMac: true });
    sync.key(key("MetaLeft"));
    sync.key(key("KeyV", { metaKey: true }));
    await flush();
    expect(rfb.keys.slice(0, 2)).toEqual([[CTRL, true], [ALT, false]]);
  });

  it("keeps Shift for a terminal's paste", async () => {
    const { rfb, sync } = setup({ mac: false });
    sync.key(key("ControlLeft"));
    sync.key(key("ShiftLeft"));
    sync.key(key("KeyV", { ctrlKey: true, shiftKey: true }));
    await flush();
    const v = rfb.keys.findIndex(([k]) => k === 0x56);
    expect(rfb.keys.slice(v - 1, v + 1)).toEqual([[SHIFT, true], [0x56, undefined]]);
  });

  it("puts a still held modifier down again before the next key, but not one let go since", async () => {
    const { rfb, sync } = setup({ mac: true, localMac: true });
    sync.key(key("MetaRight"));
    sync.key(key("KeyV", { metaKey: true }));
    await flush();
    rfb.keys.length = 0;
    sync.key(key("KeyZ", { metaKey: true }));
    expect(rfb.keys).toEqual([[CMD, true]]);
    sync.key(key("KeyV", { metaKey: true }));
    await flush();
    sync.keyUp(key("MetaRight"));
    rfb.keys.length = 0;
    sync.key(key("KeyZ"));
    expect(rfb.keys).toEqual([]);
  });
});

describe("a Mac's clipboard through its node", () => {
  it("falls back to RFB's clipboard when the node write fails", async () => {
    const node = { read: vi.fn(async () => TEXT), write: vi.fn(async () => Promise.reject(new Error("old node"))) };
    const { rfb, sync, waits } = setup({ mac: true, node });
    sync.key(key("KeyV", { metaKey: true }));
    await flush();
    expect(rfb.pasted).toEqual([TEXT]);
    expect(waits).toEqual([PASTE_DELAY_MS]);
    expect(rfb.keys.some(([k]) => k === V)).toBe(true);
  });

  it("reads a copy back through the node, not the Latin-1 cut text", async () => {
    const { rfb, local } = setup({ mac: true });
    rfb.copy(MANGLED);
    await flush();
    expect(local.write.mock.calls).toEqual([[TEXT]]);
  });

  it("falls back to the cut text when the node read fails", async () => {
    const node = { read: vi.fn(async () => Promise.reject(new Error("off"))), write: vi.fn(async () => {}) };
    const { rfb, local } = setup({ mac: true, node });
    rfb.copy("plain");
    await flush();
    expect(local.write.mock.calls).toEqual([["plain"]]);
  });

  it("never writes the Mac's mangled echo of what was just sent over this clipboard", async () => {
    const node = { read: vi.fn(async () => Promise.reject(new Error("off"))), write: vi.fn(async () => {}) };
    const { rfb, local, sync } = setup({ mac: true, node });
    await sync.pull();
    rfb.copy(MANGLED);
    await flush();
    expect(local.write).not.toHaveBeenCalled();
  });

  it("neither reads nor writes view only, nor when control goes while the node answers", async () => {
    let answer!: (text: string) => void;
    const node = { read: vi.fn(() => new Promise<string>((r) => (answer = r))), write: vi.fn(async () => {}) };
    const { rfb, local, sync, control } = setup({ mac: true, node });
    control.on = false;
    rfb.copy("x");
    await sync.pull();
    expect(sync.key(key("KeyV", { metaKey: true }))).toBe(false);
    expect(node.read).not.toHaveBeenCalled();
    expect(node.write).not.toHaveBeenCalled();
    expect(local.read).not.toHaveBeenCalled();
    control.on = true;
    rfb.copy("x");
    control.on = false;
    answer(TEXT);
    await flush();
    expect(local.write).not.toHaveBeenCalled();
  });

  it("pastes the Mac's own newer copy, not this clipboard's older text, while that copy is still being read", async () => {
    const node = { read: vi.fn(() => new Promise<string>(() => {})), write: vi.fn(async () => {}) };
    const { rfb, sync } = setup({ mac: true, node });
    rfb.copy("newer");
    sync.key(key("KeyV", { metaKey: true }));
    await flush();
    expect(node.write).not.toHaveBeenCalled();
    expect(rfb.keys.some(([k]) => k === V)).toBe(true);
  });

  it("presses nothing when stopped while the node takes the text", async () => {
    let done!: () => void;
    const node = { read: vi.fn(async () => TEXT), write: vi.fn(() => new Promise<void>((r) => (done = r))) };
    const { rfb, sync } = setup({ mac: true, node });
    sync.key(key("KeyV", { metaKey: true }));
    await flush();
    sync.stop();
    done();
    await flush();
    expect(rfb.keys).toEqual([]);
    expect(rfb.pasted).toEqual([]);
  });
});

describe("after a fallback or an interruption", () => {
  const failing = () => ({ read: vi.fn(async () => Promise.reject(new Error("off"))), write: vi.fn(async () => Promise.reject(new Error("off"))) });

  it("tries the node again for text the Mac only got as Latin-1, and takes a later real '?' copy", async () => {
    const node = failing();
    const { rfb, sync, local } = setup({ mac: true, node });
    sync.key(key("KeyV", { metaKey: true }));
    await flush();
    sync.key(key("KeyV", { metaKey: true }));
    await flush();
    expect(node.write).toHaveBeenCalledTimes(2);
    rfb.copy(MANGLED);
    await flush();
    expect(local.write.mock.calls).toEqual([[MANGLED]]);
  });

  it("uses the cut text when the node has none", async () => {
    const node = { read: vi.fn(async () => ""), write: vi.fn(async () => {}) };
    const { rfb, local } = setup({ mac: true, node });
    rfb.copy("plain");
    await flush();
    expect(local.write.mock.calls).toEqual([["plain"]]);
  });

  it("keeps what the Mac copied while a focus sync was failing", async () => {
    let fail!: () => void;
    const node = { read: vi.fn(async () => "copied there"), write: vi.fn(() => new Promise<void>((_, r) => (fail = () => r(new Error("off"))))) };
    const { rfb, sync } = setup({ mac: true, node });
    const pulled = sync.pull();
    await flush();
    rfb.copy("copied there");
    await flush();
    fail();
    await pulled;
    expect(rfb.pasted).toEqual([]);
  });

  it.each(["click", "key"])("does not press the paste after a %s that came first", async (what) => {
    let done!: () => void;
    const node = { read: vi.fn(async () => TEXT), write: vi.fn(() => new Promise<void>((r) => (done = r))) };
    const { rfb, sync } = setup({ mac: true, node });
    sync.key(key("KeyV", { metaKey: true }));
    await flush();
    if (what === "click") sync.pointer();
    else sync.key(key("Enter"));
    done();
    await flush();
    expect(rfb.keys).toEqual([]);
  });

  it("still pastes when the person only types on", async () => {
    const { rfb, sync } = setup({ mac: true });
    sync.key(key("KeyV", { metaKey: true }));
    sync.key(key("KeyA"));
    await flush();
    expect(rfb.keys.some(([k]) => k === V)).toBe(true);
  });

  it("releases what is held when control is given up, and presses nothing once it is taken again", async () => {
    let done!: () => void;
    const node = { read: vi.fn(async () => TEXT), write: vi.fn(() => new Promise<void>((r) => (done = r))) };
    const { rfb, sync } = setup({ mac: true, node });
    sync.key(key("ShiftLeft"));
    sync.key(key("KeyV", { metaKey: true }));
    await flush();
    sync.release();
    done();
    await flush();
    expect(rfb.keys).toEqual([[SHIFT, false]]);
  });

  it("releases a modifier it put down again, which noVNC may not know of", async () => {
    const { rfb, sync } = setup({ mac: true, localMac: true });
    sync.key(key("MetaRight"));
    sync.key(key("ShiftLeft"));
    sync.key(key("KeyV", { metaKey: true }));
    await flush();
    sync.pointer();
    rfb.keys.length = 0;
    sync.keyUp(key("ShiftLeft"));
    sync.blur();
    expect(rfb.keys).toEqual([[SHIFT, false], [CMD, false]]);
  });
});

describe("nodeClipboard", () => {
  it("reads and writes the machine's clipboard route, one write at a time", async () => {
    const finish: (() => void)[] = [];
    api.mockImplementation((_: string, init: { method?: string }) =>
      init.method === "POST" ? new Promise<void>((r) => finish.push(r)) : Promise.resolve({ text: TEXT }));
    const node = nodeClipboard("studio/1", "tok");
    expect(await node.read()).toBe(TEXT);
    expect(api.mock.calls[0]).toEqual(["/machines/studio%2F1/computer/clipboard", expect.objectContaining({ token: "tok", dedupe: false })]);
    const first = node.write("a");
    const second = node.write(TEXT);
    await flush();
    expect(api).toHaveBeenCalledTimes(2);
    finish[0]();
    await first;
    await flush();
    expect(api.mock.calls[2][1]).toMatchObject({ method: "POST", json: { text: TEXT } });
    finish[1]();
    await second;
  });

  it("skips a queued write no longer wanted when its turn comes", async () => {
    let finish!: () => void;
    api.mockImplementation(() => new Promise<void>((r) => (finish = r)));
    const node = nodeClipboard("m", "tok");
    let wanted = true;
    const first = node.write("a");
    const second = node.write("b", () => wanted);
    await flush();
    wanted = false;
    finish();
    await first;
    await expect(second).rejects.toThrow();
    expect(api).toHaveBeenCalledTimes(1);
  });

  it("sends nothing once the connection is gone", async () => {
    const gone = new AbortController();
    gone.abort();
    await expect(nodeClipboard("m", "tok", gone.signal).write("a")).rejects.toThrow();
    expect(api).not.toHaveBeenCalled();
  });
});
