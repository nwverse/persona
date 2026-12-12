import { describe, expect, it } from "vitest";
import { collaborationReceipt, resolveCollaborationRole } from "./collaboration-roles";
import type { ModelRoles } from "./model-profiles";

const catalog: ModelRoles = {
  revision: 1,
  roles: { dev: { display_name: "Developer", launcher: "codex", runtime: "codex", aliases: ["build"] } },
  effective_default_role: "dev",
};

describe("collaboration role names", () => {
  it("prefers the display name and engine recorded when a plan dispatched the task", () => {
    const receipt = collaborationReceipt(JSON.stringify({
      tasks: [{ resolved: { preset: "dev", preset_display_name: "Build Engineer", agent: "claude" } }],
    }));
    expect(receipt).toBeDefined();
    expect(resolveCollaborationRole(receipt!.role, catalog)).toEqual({ handle: "dev", name: "Build Engineer", engine: "claude" });
  });

  it.each(["A worker started successfully.", "No worker was available."])("uses the same catalog for a plain-text result: %s", (result) => {
    expect(collaborationReceipt(result)).toBeUndefined();
    expect(resolveCollaborationRole({ handle: " @DEV " }, catalog)).toMatchObject({ name: "Developer", engine: "codex" });
  });

  it("resolves existing aliases and leaves an unbound handoff unnamed", () => {
    expect(resolveCollaborationRole({ handle: "@build" }, catalog).name).toBe("Developer");
    expect(resolveCollaborationRole({}, catalog).name).toBeUndefined();
  });

  it("uses the handle for a removed role after reading the role catalog", () => {
    expect(resolveCollaborationRole({ handle: "@retired" }).name).toBeUndefined();
    expect(resolveCollaborationRole({ handle: "@retired" }, catalog).name).toBe("@retired");
    expect(resolveCollaborationRole({ handle: "@retired" }, null).name).toBe("@retired");
  });
});
