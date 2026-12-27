// The row over an Agent's composer in the side panel (#45203): the plan's pill and the run's card. The pill was centred
// by the window's width, so a narrow panel in a wide window split its row in two halves: the card ran into the pill,
// and with the time on it past the panel's edge. From the narrowest panel to a wide one the card stays inside the row.
import type { Page } from "@playwright/test";
import { AGENT_ID, AGENT_SESSION, AT, expect, MACHINE, openSplitPanelAgent, test } from "./fixtures/mock-hub";

const STEPS = ["Read the code", "Write the fix", "Run the unit tests", "Deploy to staging", "Check production", "Open the PR"];

const NOTE = "Retries back off for 0.5, 1 and 2 seconds; a request times out after 10 seconds; offline, the last forecast shows with its time.";

const ITEMS = {
  items: [
    // earlier exchanges, many screens tall: scrolled up to them, the plan is out of view and its pill shows
    ...Array.from({ length: 40 }, (_, i) => ({
      id: `earlier-${i}#0`, seq: i + 1, role: i % 2 ? "assistant" : "user", kind: "text", ts: AT,
      text: i % 2 ? Array.from({ length: 6 }, () => `- ${NOTE}`).join("\n") : "Keep going.",
    })),
    { id: "ask#0", seq: 41, role: "user", kind: "text", text: "Fix the retry and ship it.", ts: AT },
    {
      id: "plan-use#0", seq: 42, role: "assistant", kind: "tool_use", tool_use_id: "plan", tool_name: "TodoWrite", ts: AT,
      tool_input: { todos: STEPS.map((content, i) => ({ content, activeForm: content, status: i < 2 ? "completed" : i === 2 ? "in_progress" : "pending" })) },
    },
    { id: "plan-result#0", seq: 43, role: "user", kind: "tool_result", tool_use_id: "plan", text: "ok", ts: AT },
  ],
  has_more: false,
};

/** The row's pieces: where the card ends against the dock, and whether the dock scrolls sideways. */
async function measure(page: Page) {
  return page.evaluate(() => {
    const panel = document.querySelector("aside[data-side-panel]");
    const card = panel?.querySelector("[data-status-card]");
    const pill = panel?.querySelector("[data-plan-pill]");
    const dock = card?.closest<HTMLElement>("[data-chat-dock-above]");
    if (!card || !pill || !dock) return null;
    return {
      past: Math.round(card.getBoundingClientRect().right - dock.getBoundingClientRect().right),
      sideways: dock.scrollWidth - dock.clientWidth,
      overlap: Math.round(pill.getBoundingClientRect().right - card.getBoundingClientRect().left),
    };
  });
}

test.describe("the run's row over an Agent's composer in the side panel", () => {
  for (const width of [360, 480, 760]) {
    test(`stays inside a ${width}px panel`, async ({ openApp }) => {
      let push: ((message: Record<string, unknown>) => void) | undefined;
      const page = await openApp({
        viewport: { width: 1600, height: 900 },
        features: ["session_live"],
        storage: { "persona.panelWidth": String(width) },
        api: ({ path }) => (path === `/sessions/${MACHINE.id}/${AGENT_ID}/items` ? { body: ITEMS } : undefined),
        onSocketMessage(_, send) {
          push = send;
        },
      });
      await openSplitPanelAgent(page);
      await expect.poll(() => Boolean(push)).toBe(true);
      // six minutes in, thousands of tokens down
      const at = new Date(Date.parse(AT) + 402_000).toISOString();
      push!({ type: "live", machine_id: MACHINE.id, session_id: AGENT_SESSION.session_id, live: { verb: "Generating", elapsed_s: 402, tokens_down: 4200, at, paused: true } });
      const scroll = page.locator("aside[data-side-panel] [data-chat-scroll]");
      await expect.poll(() => scroll.evaluate((el) => el.scrollHeight > el.clientHeight * 2), { timeout: 10_000 }).toBe(true);
      // up to the earlier exchanges, again on each try: the chat may still be following its end as it settles
      await expect.poll(async () => {
        await scroll.evaluate((el) => el.scrollTo({ top: 0 }));
        return (await measure(page)) ?? "not ready";
      }, { timeout: 10_000 }).not.toBe("not ready");
      const m = (await measure(page))!;
      expect(m.past, `the card ends ${m.past}px past the dock`).toBeLessThanOrEqual(0);
      expect(m.sideways, "the dock does not scroll sideways").toBe(0);
      expect(m.overlap, "the pill and the card do not overlap").toBeLessThanOrEqual(0);
    });
  }
});
