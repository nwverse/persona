import { describe, expect, it } from "vitest";
import { closeSpaceTarget } from "./space-close";
import type { Session } from "./types";

const row = (id: string, patch: Partial<Session> = {}): Session => ({
  machine_id: "mac", session_id: id, title: id, cwd: "/src/app", status: "idle", state: "idle", space_id: "w1", workspace_id: "w1", space_kind: "herdr", ...patch,
}) as Session;

describe("closeSpaceTarget (#19207, the iPhone's CloseSpaceTarget.of)", () => {
  it("names the space's Agents and every other live Agent of its workspace on that computer", () => {
    const sp = { key: "mac/w1", machineId: "mac", name: "app", sessions: [row("a"), row("b")] };
    const all = [
      row("a"), row("b"),
      row("pinned-elsewhere"), // listed apart (a pinned row) but in the same workspace: the hub needs it named
      row("offline", { state: "offline" }),
      row("other-space", { space_id: "w2", workspace_id: "w2" }),
      row("other-computer", { machine_id: "pc" }),
      row("assistant", { assistant: true }),
    ];
    expect(closeSpaceTarget(sp, all)).toEqual({ machineId: "mac", name: "app", sessions: ["a", "b", "pinned-elsewhere"], workspaceId: "w1", kind: "herdr" });
  });

  it("names no workspace for a runtime's space and leaves its assistant rows out", () => {
    const sp = { key: "mac/notes", machineId: "mac", name: "notes", sessions: [row("x", { source_kind: "paseo" } as Partial<Session>), row("chat", { assistant: true })] };
    expect(closeSpaceTarget(sp, sp.sessions)).toEqual({ machineId: "mac", name: "notes", sessions: ["x"] });
  });
});
