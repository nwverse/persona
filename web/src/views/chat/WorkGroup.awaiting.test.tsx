// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it } from "vitest";
import { WorkNodes } from "./WorkGroup";
import { getState, reset } from "../../lib/store";
import { t } from "../../i18n";
import type { Interaction, Item } from "../../lib/types";
import type { ToolStep } from "../../lib/work-groups";
import type { WorkProps } from "./WorkGroup";

const T0 = Date.parse("2026-12-09T10:00:00Z");
const at = (sec: number) => new Date(T0 + sec * 1000).toISOString();

const props = { mid: "m", sid: "s", scope: "t:", expandFold: async () => {}, agentStatus: () => "completed" } as unknown as WorkProps;

const step = (id: string, toolUseId: string, ts: number): ToolStep => ({
  kind: "tool",
  id,
  use: {
    id: `${id}#0`, seq: 1, role: "assistant", kind: "tool_use", tool_name: "Bash",
    tool_use_id: toolUseId, tool_input: { command: "rm /tmp/scratch.txt" }, ts: at(ts),
  } as Item,
  result: undefined,
  images: [],
});

const commandOnlyCard = (over: Partial<Interaction> = {}): Interaction => ({
  id: "ix_1", machine_id: "m", session_id: "s", kind: "permission", tool_name: "Bash",
  tool_input: { command: "rm /tmp/scratch.txt" }, created_at: at(5), ...over,
});

afterEach(() => reset());

/** Render WorkNodes and return the parsed row root for a tool_use id. */
function rowFor(html: string, toolUseId: string): Element | null {
  const doc = new DOMParser().parseFromString(html, "text/html");
  return doc.querySelector(`[data-tool-use="${toolUseId}"]`);
}

describe("WorkNodes command-only approval assignment (review r2)", () => {
  it("marks only the timestamp/order-selected identical row waiting for one card", () => {
    Object.assign(getState(), { interactions: [commandOnlyCard()] });
    const nodes = [
      { kind: "step" as const, step: step("old", "toolu_old", -5) },
      { kind: "step" as const, step: step("new", "toolu_new", 2) },
    ];
    const html = renderToStaticMarkup(<WorkNodes nodes={nodes} p={props} />);
    const waiting = t("chat-actionrow.status_awaiting_approval");
    expect(rowFor(html, "toolu_new")?.textContent).toContain(waiting);
    expect(rowFor(html, "toolu_old")?.textContent).not.toContain(waiting);
    // Exactly one visible waiting state in the whole subtree.
    expect(html.split(`>${waiting}</span>`).length - 1).toBe(1);
  });

  it("assigns two cards one-to-one so both identical rows can wait", () => {
    const cards = [
      commandOnlyCard({ id: "ix_a", created_at: at(5) }),
      commandOnlyCard({ id: "ix_b", created_at: at(6) }),
    ];
    Object.assign(getState(), { interactions: cards });
    const nodes = [
      { kind: "step" as const, step: step("old", "toolu_old", -5) },
      { kind: "step" as const, step: step("new", "toolu_new", 2) },
    ];
    const html = renderToStaticMarkup(<WorkNodes nodes={nodes} p={props} />);
    const waiting = t("chat-actionrow.status_awaiting_approval");
    expect(html.split(`>${waiting}</span>`).length - 1).toBe(2);
    expect(rowFor(html, "toolu_old")?.textContent).toContain(waiting);
    expect(rowFor(html, "toolu_new")?.textContent).toContain(waiting);
  });

  it("does not mark a finished identical duplicate as waiting", () => {
    Object.assign(getState(), { interactions: [commandOnlyCard()] });
    const finished: ToolStep = {
      ...step("done", "toolu_done", 2),
      result: { id: "r", seq: 2, role: "user", kind: "tool_result", tool_use_id: "toolu_done", text: "removed" } as Item,
    };
    const html = renderToStaticMarkup(<WorkNodes nodes={[{ kind: "step", step: finished }]} p={props} />);
    expect(html).not.toContain(t("chat-actionrow.status_awaiting_approval"));
  });
});
