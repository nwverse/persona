import { AGENT_ID, AGENT_SESSION, expect, MACHINE, MAIN_ID, MAIN_SESSION, test } from "./fixtures/mock-hub";

// A composer button with only its icon left is a circle, whatever words it carried in a wider composer. Real layout
// only: the words go by container queries, which jsdom does not have.

const OWNER = { kind: "hub_public", hub_scope: "mock", manager_id: "mock" };
const PERMISSION = "core/composer.permission-mode", METER = "core/composer.context-meter", WORKSPACE = "core/composer.status-workspace", FOLLOW_UP = "core/composer.follow-up-mode";
const PLACED = ["core/composer.open-attachments", PERMISSION, "core/composer.attach-plan", "core/composer.reference-skill", METER, WORKSPACE, FOLLOW_UP, "core/composer.model"];

/** Every one of the buttons in the toolbar's own row, on a wide page and on a phone. */
function placements() {
  const bucket = (scope: string, entries: string[]) => ({
    scope, region_id: "core/composer.actions", limit: 12,
    entries: entries.map((id) => ({ id, visibility: "pinned", binding: { hosts: ["web"] }, ...(id === METER || id === WORKSPACE ? { slot: "in-composer-right" } : {}) })),
  });
  const chosen = [bucket("web:regular", PLACED), bucket("web:compact", PLACED)];
  return { layout: { owner: OWNER, revision: "m1", baseline: [], overrides: chosen }, recommendation: { digest: "mock", baseline: [bucket("global", PLACED)] }, effective: chosen };
}

const session = {
  ...AGENT_SESSION, state: "working", status: "working", model: "claude-opus-5-6", effort: "high", permission_mode: "bypassPermissions", bypass_available: true,
  capabilities: { steer: true, interject: true, send: true, interrupt: true, approve: true, read: true, permission_modes: ["default", "acceptEdits", "plan", "auto", "bypassPermissions"] },
  context_tokens: 60_000, context_window: 200_000, cwd: "/demo/project", repo_root: "/demo/project",
};

// 560: the permission's words are gone. 400: so are the workspace's, the meter's number and the follow-up's word.
for (const { width, bare } of [{ width: 560, bare: [PERMISSION] }, { width: 400, bare: [PERMISSION, METER, WORKSPACE, FOLLOW_UP] }]) {
  test(`the composer's icon-only buttons are round when it is ${width} px wide`, async ({ openApp }) => {
    const page = await openApp({
      path: "/settings?tab=appearance", viewport: { width: 1280, height: 720 },
      features: ["ui_placements_v1", "ui_placements_entry_presentation_v1"], hello: { ui_placements_owner: OWNER },
      api: ({ path }) => path === "/navigation/placements" ? { body: placements() }
        // the account's own choice of queue or steer, which the follow-up button shows
        : path === "/assistant" ? { body: { machine_id: MACHINE.id, main: MAIN_ID, conversations: [MAIN_SESSION], tasks: [], memory: [], interject_background: false } }
        : path === "/sessions" ? { body: { sessions: [MAIN_SESSION, session] } }
        : path === `/sessions/${MACHINE.id}/${AGENT_ID}` ? { body: { session } } : undefined,
    });
    await page.goto(`/s/${MACHINE.id}/${AGENT_ID}`);
    await page.addStyleTag({ content: `[class*="@container/composer"] { width: ${width}px !important; }` });
    const input = page.locator("[data-composer-input]");
    await input.click();
    await input.fill("Next");
    const toolbar = page.locator("[data-composer-toolbar]");
    for (const id of bare) await expect(toolbar.locator(`[data-ui-placement="${id}"]`), id).toBeVisible();

    const buttons = await toolbar.locator("button").evaluateAll((all) => (all as HTMLElement[]).filter((b) => b.getClientRects().length > 0 && !b.innerText.trim()).map((b) => {
      const box = b.getBoundingClientRect(), icon = [...b.querySelectorAll("svg")].map((s) => s.getBoundingClientRect()).find((r) => r.width > 0);
      return {
        name: b.dataset.uiPlacement ?? b.getAttribute("aria-label") ?? "", wider: Math.round(box.width - box.height),
        offCentre: icon ? Math.round(Math.abs(icon.x + icon.width / 2 - box.x - box.width / 2)) : 0,
      };
    // the model's button keeps two symbols, the engine's and the arrow
    }).filter((b) => b.name !== "core/composer.model"));
    expect(buttons.map((b) => b.name)).toEqual(expect.arrayContaining(bare));
    expect(buttons.filter((b) => b.wider !== 0 || b.offCentre !== 0)).toEqual([]);
  });
}
