// @vitest-environment jsdom
// The same interjection arrives twice: a transcript bubble marked queued and a row still in
// Session.queued. The queue hides the row its bubble already owns, while keeping the hub index so
// edit/delete/send-now still address the real remaining entries. Two identical sends must hide
// only the one already absorbed by the transcript.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";
import type { UserMessage } from "../../lib/turns";
import { api } from "../../lib/api";
import { QueuePanel } from "../shell/chat/QueuePanel";

vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api: vi.fn() }));

const session = {
  machine_id: "m", session_id: "s", agent: "claude", state: "working", cwd: "/tmp/x",
  queued: ["插话：结束时回复 done2", "插话：结束时回复 done2", "第三条"],
} as unknown as Session;

const bubble = (text: string): UserMessage => ({
  id: `u-${text}`, text, images: [], queued: true, contexts: [],
} as UserMessage);

let host: HTMLDivElement;
let root: Root;

const rows = () => [...host.querySelectorAll<HTMLElement>("[data-queue-row]")];
const texts = () => rows().map((r) => r.querySelector("[data-queue-row-body]")!.textContent);
const click = (el: Element) => act(() => el.dispatchEvent(new MouseEvent("click", { bubbles: true })));

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  vi.mocked(api).mockReset();
});

afterEach(async () => {
  await act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

const render = (props: Partial<Parameters<typeof QueuePanel>[0]> = {}) =>
  act(() => root.render(
    <QueuePanel session={session} draftKey="qp-dedupe" canEdit deliveredMessages={[bubble("插话：结束时回复 done2")]} {...props} />,
  ));

describe("QueuePanel cross-source dedupe", () => {
  it("hides only the row whose transcript bubble already says delivered", () => {
    render();
    expect(texts()).toEqual(["插话：结束时回复 done2", "第三条"]);
  });

  it("keeps both rows when the matching bubble is not in the current turn", () => {
    render({ deliveredMessages: [] });
    expect(texts()).toHaveLength(3);
  });

  it("keeps the newer identical row while only the older one is delivered", () => {
    render({ deliveredMessages: [bubble("插话：结束时回复 done2")] });
    expect(texts()[0]).toContain("插话：结束时回复 done2");
    expect(texts()[1]).toContain("第三条");
    // The hidden occurrence is the oldest queue position; the visible identical row is the second.
    const editButtons = host.querySelectorAll("[data-queue-edit]");
    expect(editButtons).toHaveLength(2);
  });

  it("hides both identical rows once both bubbles exist", () => {
    render({ deliveredMessages: [bubble("插话：结束时回复 done2"), bubble("插话：结束时回复 done2")] });
    expect(texts()).toEqual(["第三条"]);
  });

  it("delete keeps the real hub index of the remaining rows", async () => {
    vi.mocked(api).mockResolvedValue({ queue: session.queued!.slice(0, 2) });
    render();
    // Visible order: the second identical row (hub index 1), then 第三条 (index 2). Delete the first visible.
    click(rows()[0].querySelector("[data-queue-delete]")!);
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    const [path, init] = vi.mocked(api).mock.calls.find(([p]) => String(p).includes("/queue"))!;
    expect(path).toContain("/queue");
    expect((init as { json: { keep: number[] } }).json.keep).toEqual([0, 2]);
  });

  it("edit reorder keeps the real hub index of the remaining rows", async () => {
    vi.mocked(api).mockResolvedValue({ queue: ["第三条", "插话：结束时回复 done2"] });
    render();
    // The second visible row is hub index 2 (第三条); move it to the front: keep [2, 1].
    const handle = rows()[1].querySelector("[data-queue-handle]")!;
    handle.dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true }));
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    const [, init] = vi.mocked(api).mock.calls.find(([p]) => String(p).includes("/queue"))!;
    // keep addresses the full hub queue, including the row hidden behind its transcript bubble.
    expect((init as { json: { keep: number[] } }).json.keep).toEqual([2, 0, 1]);
  });

  it("send now still targets the queue even while one row is hidden", async () => {
    vi.mocked(api).mockResolvedValue({});
    render();
    const sendNow = host.querySelector("[data-send-now]") as HTMLElement;
    expect(sendNow).not.toBeNull();
    click(sendNow);
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    const path = vi.mocked(api).mock.calls.map(([p]) => String(p)).find((p) => p.includes("send-now"));
    expect(path).toContain("send-now");
  });
});
