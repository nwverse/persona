import { describe, expect, it } from "vitest";
import { LABS_CATALOG, unseenLabs, visibleLabs } from "./labs-catalog";

describe("the Labs catalog", () => {
  it("offers supported experiments and ignores the retired Integrations flag even when false", () => {
    expect(visibleLabs({})).toEqual(["terminal"]);
    const profile = {
      todos_v2: false, tasks_kernel: false, integrations_v2: false, timeline_highlights: false, agents_highlights: false, settings_v2: false,
      todo_detail_layout: null, verify_drawer: true, review_report: false, sidebar_keep_place: null, code_projects: false, sidebar_main_tasks: false,
    };
    expect(visibleLabs(profile)).toEqual(LABS_CATALOG);
    expect(unseenLabs(profile, false, [])).toEqual(LABS_CATALOG.filter((id) => id !== "verify_drawer"));
  });

  it("shows the Settings preview only when the assistant publishes a boolean", () => {
    expect(visibleLabs({ settings_v2: undefined })).not.toContain("settings_v2");
    expect(visibleLabs({ settings_v2: "true" as never })).not.toContain("settings_v2");
    expect(visibleLabs({ settings_v2: false })).toContain("settings_v2");
    expect(visibleLabs({ settings_v2: true })).toContain("settings_v2");
    expect(unseenLabs({ settings_v2: true }, true, [])).toEqual([]);
  });

  it("excludes enabled, seen and pending experiments", () => {
    const settings = { todos_v2: false, tasks_kernel: false, timeline_highlights: false, agents_highlights: true };
    expect(unseenLabs(settings, true, ["todos_v2", "tasks_kernel", "retired_trial"])).toEqual(["timeline_highlights"]);
    expect(unseenLabs(settings, false, ["terminal"], ["todos_v2", "tasks_kernel", "integrations_v2", "timeline_highlights"])).toEqual([]);
  });
});
