// What shows a live call outside its tab (#20700): the tab title's lead while it is live, the media controls (who, Hang up,
// the microphone) set once per call and taken away after, and the picture-in-picture window only where the browser has
// one, closed when the call ends.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const lead = vi.hoisted(() => ({ text: "" }));
vi.mock("../../lib/attention-signals", () => ({ setTitleLead: (s: string) => void (lead.text = s) }));
// the voice strings are not loaded here: a key with its arguments
vi.mock("../../i18n", async (orig) => ({ ...(await orig<typeof import("../../i18n")>()), t: (k: string, a?: Record<string, string>) => (a ? `${k} ${Object.values(a).join(" ")}` : k) }));
const pip = vi.hoisted(() => ({ mounted: 0, unmounted: 0 }));
vi.mock("./chat/PipCall", () => ({
  mountPipCall: () => {
    pip.mounted++;
    return () => void pip.unmounted++;
  },
}));

type Handler = (() => void) | null;
function fakeSession() {
  const handlers = new Map<string, Handler>();
  return {
    handlers,
    metadata: null as unknown,
    mic: [] as boolean[],
    setActionHandler(action: string, h: Handler) {
      if (action === "enterpictureinpicture" && !("documentPictureInPicture" in globalThis)) throw new TypeError("unknown action");
      handlers.set(action, h);
    },
    setMicrophoneActive(on: boolean) {
      this.mic.push(on);
    },
  };
}

function fakeCall() {
  let muted = false;
  return { getSnapshot: () => ({ muted }), setMuted: vi.fn((m: boolean) => void (muted = m)) };
}

let ms: ReturnType<typeof fakeSession>;
beforeEach(() => {
  vi.resetModules();
  vi.useFakeTimers();
  lead.text = "";
  ms = fakeSession();
  vi.stubGlobal("navigator", { mediaSession: ms });
  vi.stubGlobal("MediaMetadata", class {
    constructor(readonly init: { title: string; artist: string }) {}
  });
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("a live call outside its tab", () => {
  it("leads the tab title while it is live, the clock ticking, and nothing after", async () => {
    const { showOutside } = await import("./outside");
    const call = fakeCall();
    showOutside({ call: call as never, label: "Persona", since: Date.now(), end: () => {} });
    expect(lead.text).toMatch(/^● .*00:00/);
    vi.advanceTimersByTime(3000);
    expect(lead.text).toMatch(/00:03/);
    showOutside(null);
    expect(lead.text).toBe("");
    vi.advanceTimersByTime(3000);
    expect(lead.text).toBe("");
  });

  it("gives the media controls who it is, Hang up and the microphone, and takes them back after", async () => {
    const { showOutside } = await import("./outside");
    const call = fakeCall();
    const end = vi.fn();
    showOutside({ call: call as never, label: "Persona", since: Date.now(), end });
    expect((ms.metadata as { init: { title: string } }).init.title).toBe("Persona");
    ms.handlers.get("hangup")!();
    expect(end).toHaveBeenCalledTimes(1);
    ms.handlers.get("togglemicrophone")!();
    expect(call.setMuted).toHaveBeenCalledWith(true);
    showOutside({ call: call as never, label: "Persona", since: Date.now(), end });
    expect(ms.mic).toEqual([true, false]);
    // a browser without picture-in-picture: the action is not offered (and its refusal does not stop the rest)
    expect(ms.handlers.has("enterpictureinpicture")).toBe(false);
    showOutside(null);
    expect(ms.metadata).toBeNull();
    expect([...ms.handlers.values()].every((h) => h === null)).toBe(true);
  });

  it("opens one small window where the browser has one, and closes it when the call ends", async () => {
    const win = { closed: false, close: vi.fn(() => void (win.closed = true)), document: { head: { append: () => {} }, documentElement: { setAttribute: () => {} }, title: "" }, addEventListener: () => {} };
    const requestWindow = vi.fn(async () => win);
    vi.stubGlobal("documentPictureInPicture", { requestWindow });
    vi.stubGlobal("window", globalThis);
    vi.stubGlobal("document", { head: { querySelectorAll: () => [] }, documentElement: { attributes: [] } });
    const { openCallPip, pipSupported, showOutside } = await import("./outside");
    expect(pipSupported()).toBe(true);
    openCallPip();
    expect(requestWindow).not.toHaveBeenCalled(); // no call, no window
    showOutside({ call: fakeCall() as never, label: "Persona", since: Date.now(), end: () => {} });
    expect(ms.handlers.get("enterpictureinpicture")).toBe(openCallPip);
    openCallPip();
    expect(requestWindow).toHaveBeenCalledWith({ width: 340, height: 96 });
    await vi.waitFor(() => expect(pip.mounted).toBe(1));
    expect(win.document.title).toBe("Persona");
    openCallPip(); // one window is enough
    expect(requestWindow).toHaveBeenCalledTimes(1);
    showOutside(null);
    expect(win.close).toHaveBeenCalledTimes(1);
    expect(ms.handlers.get("enterpictureinpicture")).toBeNull();
  });
});
