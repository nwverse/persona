// @vitest-environment jsdom
// The same interjection arrives twice: a transcript bubble marked queued and a row still in
// Session.queued. The queue hides only the row the bubble can be tied to by identity and arrival
// order, while keeping the hub index so edit/delete/reorder/send-now address the real queue.
// A snapshot that already contains both (page opened mid-turn) shows both, never hides.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";
import type { UserMessage } from "../../lib/turns";
import { api } from "../../lib/api";
import { QueuePanel } from "../shell/chat/QueuePanel";

vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api: vi.fn() }));

const TEXT = "插话：结束时回复 done2";

const makeSession = (queued: string[]) => ({
  machine_id: "m", session_id: "s", agent: "claude", state: "working", cwd: "/tmp/x",
  queued,
} as unknown as Session);

const bubble = (text: string, id = `b-${text}`): UserMessage => ({
  id, text, images: [], queued: true, contexts: [],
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

interface Props {
  queued?: string[];
  bubbles?: UserMessage[];
}

function mount(initial: Props = {}) {
  const props: Props = { queued: [TEXT, TEXT, "第三条"], bubbles: [], ...initial };
  const render = () =>
    act(() => root.render(
      <QueuePanel
        session={makeSession(props.queued!)}
        draftKey="qp-dedupe"
        canEdit
        deliveredMessages={props.bubbles}
      />,
    ));
  render();
  return {
    update(next: Props) {
      Object.assign(props, next);
      render();
    },
    rows,
    texts,
  };
}

describe("QueuePanel cross-source dedupe", () => {
  it("shows both when the page opens with bubble and row already in the same snapshot", () => {
    const ui = mount({ bubbles: [bubble(TEXT)] });
    expect(ui.texts()).toHaveLength(3);
  });

  it("hides the row when the queue existed before the delivered bubble arrived", () => {
    const ui = mount({ queued: [TEXT, TEXT, "第三条"], bubbles: [] });
    expect(ui.texts()).toHaveLength(3);
    ui.update({ bubbles: [bubble(TEXT)] });
    expect(ui.texts()).toEqual([TEXT, "第三条"]);
  });

  it("keeps the newer identical row while only the older one is delivered", () => {
    const ui = mount({ queued: [TEXT, TEXT, "第三条"] });
    ui.update({ bubbles: [bubble(TEXT)] });
    expect(ui.texts()[0]).toContain(TEXT);
    expect(ui.texts()[1]).toContain("第三条");
    expect(host.querySelectorAll("[data-queue-edit]")).toHaveLength(2);
  });

  it("does not re-bind the bubble after its own row is taken; the second identical row stays", () => {
    const ui = mount({ queued: [TEXT, TEXT] });
    ui.update({ bubbles: [bubble(TEXT)] });
    expect(ui.texts()).toEqual([TEXT]);
    // Hub clears the first row; the second identical send is now the only queued entry.
    ui.update({ queued: [TEXT] });
    expect(ui.texts()).toEqual([TEXT]);
    // Re-renders (pushes) keep it visible.
    ui.update({ queued: [TEXT], bubbles: [bubble(TEXT)] });
    expect(ui.texts()).toEqual([TEXT]);
  });

  it("hides both identical rows once both bubbles have distinct arrival evidence", () => {
    const ui = mount({ queued: [TEXT, TEXT, "第三条"] });
    // First bubble arrives after both rows; it claims the oldest.
    ui.update({ bubbles: [bubble(TEXT, "b1")] });
    expect(ui.texts()).toEqual([TEXT, "第三条"]);
    // Second bubble arrives in a later snapshot; it claims the next row.
    ui.update({ bubbles: [bubble(TEXT, "b1"), bubble(TEXT, "b2")] });
    expect(ui.texts()).toEqual(["第三条"]);
  });

  it("keeps a longer queued message visible when only a shorter delivered prefix exists", () => {
    const long = "帮我看看这个日志有没有报错，有的话修掉";
    const ui = mount({ queued: [long, "第三条"] });
    ui.update({ bubbles: [bubble("帮我看看这个日志有没有报错")] });
    expect(ui.texts()[0]).toContain(long);
  });

  it("delete keeps the real hub index of the remaining rows", async () => {
    vi.mocked(api).mockResolvedValue({ queue: [TEXT, "第三条"] });
    const ui = mount({ queued: [TEXT, TEXT, "第三条"] });
    ui.update({ bubbles: [bubble(TEXT)] });
    // Visible: hub index 1 (second identical), index 2 (第三条). Delete the first visible (index 1).
    click(ui.rows()[0].querySelector("[data-queue-delete]")!);
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    const [path, init] = vi.mocked(api).mock.calls.find(([p]) => String(p).includes("/queue"))!;
    expect(path).toContain("/queue");
    expect((init as { json: { keep: number[] } }).json.keep).toEqual([0, 2]);
  });

  it("keyboard move maps display positions back to hub indices with a hidden first row", async () => {
    vi.mocked(api).mockResolvedValue({ queue: ["第三条", TEXT] });
    const ui = mount({ queued: [TEXT, TEXT, "第三条"] });
    ui.update({ bubbles: [bubble(TEXT)] });
    // Visible display: [hub1 TEXT, hub2 第三条]. Move the second (第三条) to the top.
    const handle = ui.rows()[1].querySelector("[data-queue-handle]")!;
    handle.dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true }));
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    const [, init] = vi.mocked(api).mock.calls.find(([p]) => String(p).includes("/queue"))!;
    // Full hub order keeps hidden index 0 fixed; visible indices 1,2 reorder to [2,1].
    expect((init as { json: { keep: number[] } }).json.keep).toEqual([0, 2, 1]);
  });

  it("send now still targets the queue even while one row is hidden", async () => {
    vi.mocked(api).mockResolvedValue({});
    const ui = mount({ queued: [TEXT, "第三条"] });
    ui.update({ bubbles: [bubble(TEXT)] });
    const sendNow = host.querySelector("[data-send-now]") as HTMLElement;
    expect(sendNow).not.toBeNull();
    click(sendNow);
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    const path = vi.mocked(api).mock.calls.map(([p]) => String(p)).find((p) => p.includes("send-now"));
    expect(path).toContain("send-now");
  });

  it("renders an empty queue region when every own row is hidden", () => {
    const ui = mount({ queued: [TEXT] });
    ui.update({ bubbles: [bubble(TEXT)] });
    expect(ui.rows()).toHaveLength(0);
    expect(host.querySelector("[data-queue-header]")).toBeNull();
  });

  it("counts only visible rows for folding after one is hidden", () => {
    const queued = [TEXT, "第二条", "第三条", "第四条", "第五条", "第六条"];
    const ui = mount({ queued });
    ui.update({ bubbles: [bubble(TEXT)] });
    // Five visible rows: the fold shows 3 and "2 more", never counting the hidden row.
    expect(ui.rows()).toHaveLength(3);
    const more = host.querySelector("[data-queue-fold]")?.textContent ?? "";
    expect(more).toContain("2");
    click(host.querySelector("[data-queue-fold]")!);
    expect(ui.rows()).toHaveLength(5);
    // Expanding exposes the real hub indices; the hidden row stays absent.
    expect(texts().join("|")).not.toContain(TEXT);
  });
});
