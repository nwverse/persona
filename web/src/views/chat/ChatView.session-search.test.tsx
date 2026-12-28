// @vitest-environment jsdom
// Search in chat over the whole session (#41062): landing on a hit in a turn that is not loaded, and Cmd/Ctrl+F.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { commitShortcutPrefs, EMPTY_PREFS } from "../../lib/shortcuts";
import { applyCompleteSessions, reset } from "../../lib/store";
import type { Item, Session } from "../../lib/types";
import { forgetExpanded } from "./expanded";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} };
});
const toast = vi.hoisted(() => vi.fn());
vi.mock("./NavRail", () => ({ NavRail: () => null }));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast }));
const transcript = vi.hoisted(() => ({
  items: [] as Item[], loading: false, hasMore: true, streaming: "", error: "", firstRead: true, loadingEarlier: false,
  history: "h1", replaceEpoch: 0, earlierPage: undefined as symbol | undefined,
  loadEarlier: vi.fn<() => Promise<symbol | undefined>>(), reload: vi.fn(), expandFold: vi.fn<() => Promise<boolean>>(),
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
const { ChatView } = await import("../shell/chat/ChatView");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const text = (seq: number, words: string): Item => ({ id: `line${seq}#0`, seq, role: "user", kind: "text", text: words });
const early = text(2, "HarborNote early question");
const middle = text(6, "A middle question");
const recent = text(9, "The latest question");
const step: Item = { id: "line4#0", seq: 4, role: "assistant", kind: "thinking", text: "LanternKey in a step" };
const fold: Item = { id: "line3#0", seq: 3, role: "assistant", kind: "fold", fold: { items: 2, tools: 0, thoughts: 2, through_seq: 5 } };

let host: HTMLDivElement;
let root: Root;
let found: { item_id: string; seq: number; role: string; snippet: string }[] = [];
const render = (props: { embedded?: boolean } = {}) => act(async () => root.render(<ChatView mid="m" sid="one" inPage {...props} />));
const show = async (props?: { embedded?: boolean }) => { await render(props); await imports(); };
const advance = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const imports = () => act(async () => { await vi.dynamicImportSettled(); });
const panel = () => document.querySelector("[data-chat-search]");
const landed = () => host.querySelector("[data-search-hit]")?.textContent ?? "";
const press = async (init: KeyboardEventInit, target: EventTarget = document.body) => {
  const event = new KeyboardEvent("keydown", { key: "f", bubbles: true, cancelable: true, ...init });
  await act(async () => { target.dispatchEvent(event); });
  await imports();
  return event.defaultPrevented;
};
/** Each older page, oldest last: what one loadEarlier puts above the chat. */
const pages = (...older: Item[][]) => transcript.loadEarlier.mockImplementation(async () => {
  const page = older.shift();
  if (!page) return undefined;
  Object.assign(transcript, { items: [...page, ...transcript.items], hasMore: older.length > 0, earlierPage: Symbol() });
  await render();
  return transcript.earlierPage;
});
const asked = () => vi.mocked(fetch).mock.calls.filter(([url]) => String(url).includes("/sessions/content-search?"));
async function search(word: string) {
  await show();
  expect(await press({ ctrlKey: true })).toBe(true);
  const input = panel()!.querySelector("input")!;
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, word);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await advance(400);
  expect(panel()!.querySelector("[data-search-scope]")!.getAttribute("data-search-scope")).toBe("whole");
}
async function pick(hit: Item) {
  found = [{ item_id: hit.id, seq: hit.seq, role: "user", snippet: hit.text! }];
  await search(hit.text!.split(" ")[0]!);
  const row = panel()!.querySelector<HTMLButtonElement>("[data-search-result]")!;
  expect(row.textContent).toContain(hit.text!.split(" ")[0]);
  await act(async () => row.click());
  await imports();
  // a frame at a time: each act commits the page the last one brought, as a browser does between frames
  for (let i = 0; i < 30; i++) await advance(16);
  await imports();
  for (let i = 0; i < 10; i++) await advance(100); // less than the 3 s the ring on the hit stays
}

beforeEach(() => {
  vi.useFakeTimers();
  localStorage.clear();
  toast.mockReset();
  transcript.expandFold.mockReset();
  transcript.loadEarlier.mockReset().mockResolvedValue(undefined);
  Object.assign(transcript, { items: [recent], hasMore: true, error: "", history: "h1", earlierPage: undefined });
  vi.stubGlobal("CSS", { escape: (s: string) => s });
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => Response.json(String(input).includes("/sessions/content-search?")
    ? { scoped: true, computers: [{ machine_id: "m", status: "searched" }], results: [{ session_id: "one", machine_id: "m", hits: found }] }
    : {})));
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(500);
  vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(5000);
  vi.spyOn(HTMLElement.prototype, "offsetParent", "get").mockReturnValue(document.body); // jsdom lays nothing out
  Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, value: vi.fn() });
  applyCompleteSessions([{ machine_id: "m", session_id: "one", title: "one", state: "idle", status: "idle", manager: "second" } as Session]);
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  forgetExpanded();
  Reflect.deleteProperty(HTMLElement.prototype, "scrollIntoView");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("a hit in a turn that is not loaded", () => {
  it("pages back until the hit is loaded, no further, and lands on it", async () => {
    pages([middle], [early], [text(1, "Older still")]);
    await pick(early);
    expect(transcript.loadEarlier).toHaveBeenCalledTimes(2);
    expect(panel()).toBeNull();
    expect(landed()).toContain("HarborNote");
    expect(toast).not.toHaveBeenCalled();
  });

  it("opens the fold its page brought it in", async () => {
    pages([middle], [early, fold]);
    transcript.expandFold.mockImplementation(async () => {
      transcript.items = transcript.items.flatMap((i) => (i === fold ? [step] : [i]));
      await render();
      return true;
    });
    await pick(step);
    expect(transcript.expandFold).toHaveBeenCalledExactlyOnceWith(fold);
    expect(landed()).toContain("LanternKey");
    expect(toast).not.toHaveBeenCalled();
  });

  it("waits for a page whose rows come up after its read ends", async () => {
    const older = [[middle], [early]];
    transcript.loadEarlier.mockImplementation(async () => {
      const page = older.shift()!;
      const earlierPage = Symbol();
      setTimeout(() => {
        Object.assign(transcript, { items: [...page, ...transcript.items], hasMore: older.length > 0, earlierPage });
        void render();
      }, 150); // a large page's React transition
      return earlierPage;
    });
    await pick(early);
    expect(transcript.loadEarlier).toHaveBeenCalledTimes(2);
    expect(landed()).toContain("HarborNote");
  });

  it("asks again when the transcript is rewritten under the open panel", async () => {
    found = [{ item_id: early.id, seq: early.seq, role: "user", snippet: early.text! }];
    await search("HarborNote");
    expect(panel()!.querySelectorAll("[data-search-result]")).toHaveLength(1);
    found = [];
    transcript.history = "h2";
    await render();
    await advance(400);
    expect(asked()).toHaveLength(2);
    expect(panel()!.querySelectorAll("[data-search-result]")).toHaveLength(0);
  });

  it("asks the manager that carries the session's computer", async () => {
    pages([early]);
    await pick(early);
    expect(new Headers(asked()[0]![1]!.headers).get("X-Persona-Manager")).toBe("second");
  });

  it("says so when the earlier turns cannot be read", async () => {
    transcript.loadEarlier.mockImplementation(async () => {
      transcript.error = "offline";
      return undefined;
    });
    await pick(early);
    await advance(2000); // the seek gives a row this long to show
    expect(transcript.loadEarlier).toHaveBeenCalledTimes(1);
    expect(landed()).toBe("");
    expect(toast).toHaveBeenCalledExactlyOnceWith(t("chat-chatview.search_not_found"));
  });
});

describe("Cmd/Ctrl+F", () => {
  it("opens the panel, and a second press is the browser's own find", async () => {
    await show();
    expect(await press({ ctrlKey: true })).toBe(true);
    expect(panel()).not.toBeNull();
    expect(await press({ ctrlKey: true }, panel()!.querySelector("input")!)).toBe(false);
    expect(panel()).not.toBeNull();
  });

  it("takes Cmd on a Mac and Ctrl elsewhere, with no other modifier", async () => {
    await show();
    for (const init of [{ metaKey: true }, { ctrlKey: true, shiftKey: true }, { ctrlKey: true, altKey: true }, { ctrlKey: true, metaKey: true }, {}]) {
      expect(await press(init)).toBe(false);
    }
    vi.spyOn(navigator, "platform", "get").mockReturnValue("MacIntel");
    expect(await press({ ctrlKey: true })).toBe(false);
    expect(panel()).toBeNull();
    expect(await press({ metaKey: true })).toBe(true);
    expect(panel()).not.toBeNull();
  });

  it("is left to the browser in an embedded chat, a terminal, a side panel, under a dialog and with shortcuts off", async () => {
    await show();
    const terminal = document.body.appendChild(document.createElement("div"));
    terminal.className = "xterm";
    expect(await press({ ctrlKey: true }, terminal)).toBe(false);
    terminal.remove();
    const dialog = document.body.appendChild(document.createElement("div"));
    dialog.setAttribute("role", "dialog");
    dialog.setAttribute("aria-modal", "true");
    expect(await press({ ctrlKey: true })).toBe(false);
    dialog.remove();
    const files = document.body.appendChild(document.createElement("aside"));
    const row = files.appendChild(document.createElement("button"));
    row.focus();
    expect(await press({ ctrlKey: true }, row)).toBe(false);
    files.remove();
    host.style.visibility = "hidden"; // the terminal view over the chat
    expect(await press({ ctrlKey: true })).toBe(false);
    host.style.visibility = "";
    commitShortcutPrefs({ ...EMPTY_PREFS, off: true }, false);
    expect(await press({ ctrlKey: true })).toBe(false);
    commitShortcutPrefs(EMPTY_PREFS, false);
    await show({ embedded: true });
    expect(await press({ ctrlKey: true })).toBe(false);
    expect(panel()).toBeNull();
  });
});
