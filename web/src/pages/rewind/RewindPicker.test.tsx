// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { Item, Session } from "../../lib/types";
import RewindPicker, { type RewindRequest } from "./RewindPicker";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = (n: number) => new Date(Date.UTC(2026, 11, 24, 8, n)).toISOString();
const item = (id: string, seq: number, over: Partial<Item>): Item => ({ id, seq, role: "user", kind: "text", ts: at(seq), ...over }) as Item;
const newest: Item[] = [
  item("own#0", 11, { text: "my question" }),
  item("ownA#0", 12, { role: "assistant", text: "an answer" }),
  item("sup#0", 13, { text: "raw", source: { kind: "supervision", title: "Fix the build" } }),
  item("supA#0", 14, { role: "assistant", text: "checked" }),
];
const older: Item[] = [
  item("old#0", 1, { text: "an early question", before_compact: true }),
  item("oldA#0", 2, { role: "assistant", text: "early answer", before_compact: true }),
  item("rel#0", 3, { text: "from elsewhere", before_compact: true, source: { kind: "conversation", conversation_id: "c2", title: "Other" } }),
];
const session = (over: Partial<Session> = {}): Session => ({
  machine_id: "m1", session_id: "s1", assistant: true, agent: "claude", state: "idle", status: "idle", can_fork: true,
  capabilities: { read: true, send: true, rewind: true, edit_in_place: true, rewind_any_point: true }, ...over,
}) as unknown as Session;

let root: Root;
let host: HTMLDivElement;
let preview: Record<string, unknown> | { status: number; code: string };
let posts: Record<string, unknown>[];
let pages: string[];

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  preview = { target_item_id: "sup#0", turns: 1, supervision: 1 };
  posts = [];
  pages = [];
  vi.stubGlobal("matchMedia", (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const u = new URL(String(url), "http://localhost");
    let body: unknown = {};
    let status = 200;
    if (u.pathname.endsWith("/items")) {
      pages.push(u.search);
      body = u.searchParams.get("before_seq") ? { items: older, has_more: false } : { items: newest, has_more: true };
    } else if (init?.method === "POST") {
      posts.push(JSON.parse(String(init.body)) as Record<string, unknown>);
      if ("status" in preview) { status = preview.status as number; body = { code: preview.code, error: "no" }; } else body = preview;
    }
    return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  }));
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const settle = () => act(async () => { for (let i = 0; i < 8; i++) await new Promise((r) => setTimeout(r, 0)); });
async function show(node: ReactNode) {
  act(() => root.render(node));
  await settle();
}
const rows = () => [...document.querySelectorAll<HTMLElement>("[data-rewind-row]")];
const button = (words: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === words);
const click = async (el: HTMLElement | undefined | null) => { expect(el).toBeTruthy(); act(() => el!.click()); await settle(); };
const dialog = (over: Partial<Parameters<typeof RewindPicker>[0]> = {}) => (
  <RewindPicker mid="m1" sid="s1" session={session()} speaker="Persona" liveItems={newest} onRewind={async () => {}} onClose={() => {}} {...over} />
);

describe("RewindPicker", () => {
  it("lists the turns newest first with their source, and rewinds the chosen one once confirmed", async () => {
    const asked: RewindRequest[] = [];
    let closed = 0;
    await show(dialog({ onRewind: async (r) => { asked.push(r); }, onClose: () => { closed++; } }));
    expect(rows().map((r) => [r.dataset.rewindRow, r.dataset.source])).toEqual([["sup#0", "supervision"], ["own#0", "you"]]);
    expect(rows()[0].textContent).toContain(t("chat-rewind-list.source_supervision"));
    expect(rows()[0].textContent).toContain("Fix the build");
    await click(rows()[0].querySelector("button"));
    const text = document.querySelector("[data-rewind-confirm]")!.textContent!;
    expect(text).toContain(t("chat-rewind-list.removes", { count: 1 }));
    expect(text).toContain([t("chat-rewind-list.supervision", { count: 1 }), t("chat-rewind-list.not_sent_again")].join(" "));
    expect(text).toContain(t("chat-rewind-list.not_undone"));
    expect(asked).toEqual([]);
    await click(button(t("chat-rewind-list.rewind")));
    expect(asked).toEqual([{ itemId: "sup#0", text: "", stop: false, anyPoint: true }]);
    expect(closed).toBe(1);
  });

  it("hands the owner's words back only for the owner's message", async () => {
    const asked: RewindRequest[] = [];
    preview = { target_item_id: "own#0", turns: 2, supervision: 1 };
    await show(dialog({ start: "own#0", onRewind: async (r) => { asked.push(r); } }));
    await click(button(t("chat-rewind-list.rewind")));
    expect(asked[0]).toMatchObject({ itemId: "own#0", text: "my question" });
  });

  it("loads older turns and offers a branch where the context cannot be resumed", async () => {
    const forked: string[] = [];
    await show(dialog({ onFork: (id) => { forked.push(id); } }));
    await click(button(t("chat-rewind-list.load_older")));
    expect(pages[1]).toContain("before_seq=11");
    expect(rows().map((r) => r.dataset.rewindRow)).toEqual(["sup#0", "own#0", "rel#0", "old#0"]);
    const relayed = rows()[2];
    expect(relayed.getAttribute("aria-disabled")).toBe("true");
    expect(relayed.textContent).toContain(t("chat-rewind-list.blocked_before_compact"));
    expect(rows()[3].querySelector("button")).toBeNull(); // nothing before the first turn to branch from
    await click(relayed.querySelector("button"));
    expect(forked).toEqual(["oldA#0"]);
  });

  it("stops a running turn, and says what waits", async () => {
    const asked: RewindRequest[] = [];
    preview = { target_item_id: "sup#0", turns: 1, working: true, waiting: 2 };
    await show(dialog({ start: "sup#0", session: session({ state: "working" } as Partial<Session>), onRewind: async (r) => { asked.push(r); } }));
    const text = document.querySelector("[data-rewind-confirm]")!.textContent!;
    expect(text).toContain(t("chat-rewind-list.working", { name: "Persona" }));
    expect(text).toContain(t("chat-rewind-list.waiting", { count: 2 }));
    await click(button(t("chat-rewind-list.stop_and_rewind")));
    expect(asked[0].stop).toBe(true);
  });

  it("shows the earlier point a reply moves to and rewinds exactly there", async () => {
    const asked: RewindRequest[] = [];
    preview = { target_item_id: "own#0", moved: true, turns: 2 };
    await show(dialog({ start: "supA#0", onRewind: async (r) => { asked.push(r); } }));
    expect(document.querySelector("[data-rewind-confirm]")!.textContent).toContain(t("chat-rewind-list.point_moved"));
    expect(document.querySelector("[data-rewind-point]")!.textContent).toContain("my question");
    await click(button(t("chat-rewind-list.rewind")));
    expect(asked[0]).toMatchObject({ itemId: "own#0", text: "" });
  });

  it("does not offer the rewind when the point cannot be checked, and checks again on request", async () => {
    preview = { status: 409, code: "rewind_mismatch" };
    await show(dialog({ start: "sup#0" }));
    expect(button(t("chat-rewind-list.rewind"))).toBeUndefined();
    preview = { target_item_id: "sup#0", turns: 1 };
    await click(button(t("chat-rewind-list.check_again")));
    expect(button(t("chat-rewind-list.rewind"))).toBeTruthy();
  });

  it("offers only the owner's messages where any point is not supported, and asks for no preview", async () => {
    const asked: RewindRequest[] = [];
    const caps = { read: true, send: true, rewind: true, edit_in_place: true };
    await show(dialog({ session: session({ agent: "codex", capabilities: caps } as Partial<Session>), onRewind: async (r) => { asked.push(r); } }));
    expect(rows()[0].dataset.blocked).toBe("not_yours");
    expect(rows()[0].textContent).toContain(t("chat-rewind-list.blocked_not_yours"));
    await click(rows()[1].querySelector("button"));
    expect(posts).toEqual([]);
    expect(document.querySelector("[data-rewind-confirm]")!.textContent).toContain(t("chat-rewind-list.removes", { count: 2 }));
    await click(button(t("chat-rewind-list.rewind")));
    expect(asked[0]).toMatchObject({ itemId: "own#0", anyPoint: false, stop: false });
  });

  it("leads from a message's confirmation to the list of every turn", async () => {
    await show(dialog({ start: "supA#0" }));
    expect(pages).toEqual([]);
    await click(button(t("chat-rewind-list.back")));
    expect(rows().map((r) => r.dataset.rewindRow)).toEqual(["sup#0", "own#0"]);
    expect(pages).toHaveLength(1);
  });

  it("moves through the rows with the arrow keys", async () => {
    await show(dialog());
    const press = (key: string) => act(() => { document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true })); });
    expect(document.activeElement!.closest('[role="dialog"]')).toBeTruthy(); // the dialog takes the focus as it opens
    press("ArrowDown");
    expect(document.activeElement).toBe(rows()[0].querySelector("button"));
    press("ArrowDown");
    expect(document.activeElement).toBe(rows()[1].querySelector("button"));
  });
});
