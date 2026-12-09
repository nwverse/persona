import { describe, expect, it } from "vitest";
import { interactionAwaitsCall, resultIsApprovalDenied } from "./approval-wait";
import type { Interaction, Item } from "./types";

const card = (over: Partial<Interaction> = {}): Interaction => ({
  id: "ix1", machine_id: "m1", session_id: "s1", kind: "permission", tool_name: "Bash",
  tool_use_id: "toolu_1", ...over,
});

describe("interactionAwaitsCall", () => {
  it("matches the runtime tool_use id in the same session and machine", () => {
    expect(interactionAwaitsCall(card(), { machineId: "m1", sessionId: "s1", toolUseId: "toolu_1" })).toBe(true);
    expect(interactionAwaitsCall(card(), { machineId: "m1", sessionId: "s1", toolUseId: "toolu_other" })).toBe(false);
    expect(interactionAwaitsCall(card(), { machineId: "m2", sessionId: "s1", toolUseId: "toolu_1" })).toBe(false);
    expect(interactionAwaitsCall(card(), { machineId: "m1", sessionId: "s2", toolUseId: "toolu_1" })).toBe(false);
  });

  it("ignores non-permission cards", () => {
    expect(interactionAwaitsCall(card({ kind: "question" }), { sessionId: "s1", toolUseId: "toolu_1" })).toBe(false);
  });

  it("falls back to the command for older cards without a tool_use id", () => {
    const ix = card({ tool_use_id: undefined, tool_input: { command: "rm /tmp/x" } });
    expect(interactionAwaitsCall(ix, { sessionId: "s1", command: "rm /tmp/x" })).toBe(true);
    expect(interactionAwaitsCall(ix, { sessionId: "s1", command: "ls" })).toBe(false);
  });
});

describe("resultIsApprovalDenied", () => {
  const denied = (text: string): Item => ({ id: "r", seq: 1, role: "assistant", kind: "tool_result", is_error: true, text });

  it("recognizes Persona's localized deny receipts", () => {
    expect(resultIsApprovalDenied(denied("The user denied this"))).toBe(true);
    expect(resultIsApprovalDenied(denied("用户已拒绝"))).toBe(true);
    expect(resultIsApprovalDenied(denied("ユーザーが拒否しました"))).toBe(true);
  });

  it("recognizes common runtime refusal phrasings", () => {
    expect(resultIsApprovalDenied(denied("User denied permission for Bash tool"))).toBe(true);
    expect(resultIsApprovalDenied(denied("Permission to use rm was denied by the user"))).toBe(true);
  });

  it("does not mistake an operating-system permission error for an approval denial", () => {
    expect(resultIsApprovalDenied(denied("rm: cannot remove '/root/x': Permission denied"))).toBe(false);
    expect(resultIsApprovalDenied(denied("open /etc/shadow: permission denied"))).toBe(false);
  });

  it("requires an error result", () => {
    expect(resultIsApprovalDenied({ id: "r", seq: 1, role: "assistant", kind: "tool_result", is_error: false, text: "The user denied this" })).toBe(false);
    expect(resultIsApprovalDenied(undefined)).toBe(false);
  });
});
