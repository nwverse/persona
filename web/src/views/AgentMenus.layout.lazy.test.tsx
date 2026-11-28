// @vitest-environment jsdom
// A single Agent's menu is laid out by views/agent-menu-layout.ts, which comes with the first such menu (#18057): the
// menu opens once it is in, in the grouped order, never in the order before it. This file does not load it ahead.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../lib/types";

vi.mock("./chat/SessionDialogs", async (importOriginal) => ({
  ...await importOriginal<typeof import("./chat/SessionDialogs")>(),
  preloadSessionDialogs: vi.fn(),
}));

const { AgentRowMenu, agentMenuLayout } = await import("./AgentMenus");
const { initI18n, t } = await import("../i18n");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const session: Session = {
  machine_id: "example-machine",
  session_id: "example-session",
  title: "Example agent",
  cwd: "/repo/example",
  status: "idle",
  state: "unread",
  agent: "claude",
  pane_id: "w1:p1",
  capabilities: { read: true, send: true, rename: true, terminal: true },
} as Session;

let host: HTMLDivElement;
let anchor: HTMLButtonElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} }));
  Element.prototype.scrollIntoView = vi.fn();
  host = document.createElement("div");
  anchor = document.createElement("button");
  document.body.append(host, anchor);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  anchor.remove();
  vi.unstubAllGlobals();
});

describe("a single Agent's menu before its layout is in", () => {
  it("opens once the layout is in, grouped", async () => {
    act(() => root.render(
      <AgentRowMenu s={session} anchor={anchor} pinned={false} muted={false} features={[]} online nodeItems={[]}
        onClose={vi.fn()} onRename={vi.fn()} onDelete={vi.fn()} onMarkSeen={vi.fn()} onCopy={vi.fn()} />,
    ));
    expect(document.querySelector("[role=menu]")).toBeNull();
    await act(() => agentMenuLayout.load());
    const labels = [...document.querySelectorAll("[role=menu] [role=menuitem]")].map((b) => b.querySelector("span")!.textContent);
    expect(labels).toContain(t("sidebar.more"));
    expect(labels.slice(0, 3)).toEqual([t("agentmenus.mark_seen"), t("agentmenus.rename"), t("agentmenus.pin")]);
  });
});
