import { describe, expect, it } from "vitest";
import { LABS_CATALOG, TERMINAL_LOCAL_OUTPUT_LABS_ID, unseenLabs, visibleLabs } from "./labs-catalog";

const defaults = { webgl: true, localOutput: false };

describe("the Labs catalog", () => {
  it("offers supported experiments and ignores retired Integrations, todos_v2, and tasks_kernel flags even when false", () => {
    expect(visibleLabs({})).toEqual(["terminal", TERMINAL_LOCAL_OUTPUT_LABS_ID]);
    const profile = { todos_v2: false, tasks_kernel: false, integrations_v2: false, timeline_highlights: false, collaboration_roles: false, agents_highlights: false, settings_v2: false };
    expect(visibleLabs(profile)).toEqual(LABS_CATALOG);
    expect(visibleLabs(profile)).not.toContain("todos_v2");
    expect(visibleLabs(profile)).not.toContain("tasks_kernel");
    expect(unseenLabs(profile, { ...defaults, webgl: false }, [])).toEqual(LABS_CATALOG);
    const retiredOnly = { todos_v2: false, tasks_kernel: false, settings_v2: true };
    expect(unseenLabs(retiredOnly, defaults, [TERMINAL_LOCAL_OUTPUT_LABS_ID])).toEqual([]);
  });

  it("shows the Settings preview only when the assistant publishes a boolean", () => {
    expect(visibleLabs({ settings_v2: undefined })).not.toContain("settings_v2");
    expect(visibleLabs({ settings_v2: "true" as never })).not.toContain("settings_v2");
    expect(visibleLabs({ settings_v2: false })).toContain("settings_v2");
    expect(visibleLabs({ settings_v2: true })).toContain("settings_v2");
    expect(unseenLabs({ settings_v2: true }, defaults, [TERMINAL_LOCAL_OUTPUT_LABS_ID])).toEqual([]);
  });

  it("excludes enabled, seen and pending experiments", () => {
    const settings = { timeline_highlights: false, agents_highlights: true };
    expect(unseenLabs(settings, defaults, ["todos_v2", "tasks_kernel", "retired_trial"])).toEqual(["timeline_highlights", TERMINAL_LOCAL_OUTPUT_LABS_ID]);
    expect(unseenLabs(settings, { webgl: false, localOutput: true }, ["terminal"], ["todos_v2", "tasks_kernel", "integrations_v2", "timeline_highlights"])).toEqual([]);
  });
});
