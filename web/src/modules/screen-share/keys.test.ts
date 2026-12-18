// Browser shortcuts for the live screen (#34991): sent from the menu with the remote's modifier, and full screen with
// the Keyboard Lock where the browser has it.
import { describe, expect, it, vi } from "vitest";
import { CHORDS, canLockKeyboard, chordKeys, chordLabel, keyboardFullscreen, sendChord } from "./keys";

const chord = (id: string) => CHORDS.find((c) => c.id === id)!;

describe("chords", () => {
  it("press Ctrl on a Linux desktop and Cmd (Super) on a Mac, modifiers released in reverse", () => {
    expect(chordKeys(chord("new-tab"), false)).toEqual([{ keysym: 0xffe3, down: true }, { keysym: 0x74 }, { keysym: 0xffe3, down: false }]);
    expect(chordKeys(chord("reopen-tab"), true)).toEqual([
      { keysym: 0xffeb, down: true },
      { keysym: 0xffe1, down: true },
      { keysym: 0x54 },
      { keysym: 0xffe1, down: false },
      { keysym: 0xffeb, down: false },
    ]);
  });

  it("read as the platform writes them", () => {
    expect(chordLabel(chord("close-tab"), false)).toBe("Ctrl+W");
    expect(chordLabel(chord("previous-tab"), false)).toBe("Ctrl+Shift+Tab");
    expect(chordLabel(chord("reopen-tab"), true)).toBe("⇧⌘T");
    expect(chordLabel(chord("next-tab"), true)).toBe("⌘⇥");
  });

  it("go out through sendKey", () => {
    const sent: unknown[] = [];
    sendChord({ sendKey: (...a) => void sent.push(a) }, chord("address-bar"), false);
    expect(sent).toEqual([[0xffe3, null, true], [0x6c, null, undefined], [0xffe3, null, false]]);
  });

  it("cover the shortcuts a browser keeps for itself", () => {
    expect(CHORDS.map((c) => c.id)).toEqual(["new-tab", "close-tab", "reopen-tab", "next-tab", "previous-tab", "new-window", "address-bar"]);
  });
});

describe("keyboardFullscreen", () => {
  it("locks the keyboard after going full screen where the browser can", async () => {
    const order: string[] = [];
    const el = { requestFullscreen: vi.fn(async () => void order.push("fullscreen")) } as unknown as Element;
    const nav = { keyboard: { lock: vi.fn(async () => void order.push("lock")) } } as unknown as Navigator;
    expect(canLockKeyboard(nav)).toBe(true);
    expect(await keyboardFullscreen(el, nav)).toBe("locked");
    expect(order).toEqual(["fullscreen", "lock"]);
  });

  it("is full screen only without the Keyboard Lock, or when it fails", async () => {
    const el = { requestFullscreen: async () => {} } as unknown as Element;
    expect(canLockKeyboard({} as Navigator)).toBe(false);
    expect(await keyboardFullscreen(el, {} as Navigator)).toBe("fullscreen");
    const failing = { keyboard: { lock: async () => Promise.reject(new Error("no")) } } as unknown as Navigator;
    expect(await keyboardFullscreen(el, failing)).toBe("fullscreen");
  });

  it("says when full screen is refused", async () => {
    const el = { requestFullscreen: async () => Promise.reject(new Error("denied")) } as unknown as Element;
    expect(await keyboardFullscreen(el, {} as Navigator)).toBe("failed");
  });
});
