import { expect, test } from "./fixtures/mock-hub";

const ASSISTANT = {
  manager: "assistant",
  machine_id: "demo",
  main: "main-chat",
  notes: "",
  main_supervises_own_tasks: false,
  auto_supervision_mode: "all",
  auto_supervision_messages: true,
  supervision_triage: false,
  supervision_frequency: "immediate",
  supervision_interval_minutes: 0,
  supervision_intensity: "standard",
  supervision_digest_enabled: false,
  supervision_batch_minutes: 10,
  supervision_todo_interval_minutes: 10,
  supervision_dedup_window_minutes: 30,
  delivery_gate: "merged",
};

// The hub answers a choice with all that it changes, as the server does (#52130, #52143).
const MINUTES: Record<string, number> = { immediate: 0, every_10: 10, every_30: 30, every_60: 60 };
function answer(state: typeof ASSISTANT, body: Partial<typeof ASSISTANT>): typeof ASSISTANT {
  const next = { ...state, ...body };
  if (body.supervision_frequency) Object.assign(next, { supervision_interval_minutes: MINUTES[body.supervision_frequency], supervision_digest_enabled: false });
  else if (body.supervision_interval_minutes !== undefined) next.supervision_frequency = "custom";
  if (body.supervision_intensity) next.auto_supervision_mode = body.supervision_intensity === "light" ? "outcomes" : "all";
  return next;
}

for (const [name, theme, viewport] of [
  ["desktop-light", "light", { width: 1280, height: 900 }],
  ["desktop-dark", "dark", { width: 1280, height: 900 }],
  ["mobile-light", "light", { width: 390, height: 844 }],
  ["mobile-dark", "dark", { width: 390, height: 844 }],
] as const) {
  test(`how often and how closely to follow up, ${name}`, async ({ openApp, page }, testInfo) => {
    let state = ASSISTANT;
    await openApp({ path: "/settings?tab=appearance", theme, viewport });
    await page.route("**/api/v1/assistant", (route) => {
      if (route.request().method() === "PUT") state = answer(state, route.request().postDataJSON());
      return route.fulfill({ json: state });
    });
    await page.goto("/settings?tab=automation#supervision-frequency");
    const frequency = page.getByRole("combobox", { name: "How often to follow up" });
    const intensity = page.getByRole("combobox", { name: "How closely to follow up" });
    const mode = page.getByRole("combobox", { name: "Automatic supervision messages" });
    await expect(frequency).toHaveValue("immediate");
    await expect(intensity).toHaveValue("standard");

    await intensity.selectOption("light");
    await expect(intensity).toHaveValue("light");
    await expect(mode).toHaveValue("outcomes");
    await frequency.selectOption("custom");
    const minutes = page.getByRole("spinbutton", { name: "Minutes between follow-ups" });
    await expect(minutes).toHaveValue("20");
    await frequency.scrollIntoViewIfNeeded();
    await page.screenshot({ path: testInfo.outputPath(`follow-up-${name}.png`) });

    await frequency.selectOption("every_30");
    await expect(frequency).toHaveValue("every_30");
    await expect(minutes).toHaveCount(0);
  });
}
