import { describe, expect, it } from "vitest";
import { assignAwaitingSteps, interactionAwaitsCall, resolveAwaitingCall, resultIsApprovalDenied } from "./approval-wait";
import type { Interaction, Item } from "./types";

const card = (over: Partial<Interaction> = {}): Interaction => ({
  id: "ix1", machine_id: "m1", session_id: "s1", kind: "permission", tool_name: "Bash",
  tool_use_id: "toolu_1", ...over,
});

describe("interactionAwaitsCall", () => {
  it("matches the runtime tool_use id in the same session and machine", () => {
    const ref = { machineId: "m1", sessionId: "s1", toolUseId: "toolu_1", hasResult: false };
    expect(interactionAwaitsCall(card(), ref)).toBe(true);
    expect(interactionAwaitsCall(card(), { ...ref, toolUseId: "toolu_other" })).toBe(false);
    expect(interactionAwaitsCall(card(), { ...ref, machineId: "m2" })).toBe(false);
    expect(interactionAwaitsCall(card(), { ...ref, sessionId: "s2" })).toBe(false);
  });

  it("ignores non-permission cards", () => {
    expect(interactionAwaitsCall(card({ kind: "question" }), { sessionId: "s1", toolUseId: "toolu_1", hasResult: false })).toBe(false);
  });

  it("compares ids only when both sides have one; an old card without id falls back to command even when the step has an id", () => {
    const ix = card({ tool_use_id: undefined, tool_input: { command: "rm /tmp/x" } });
    const ref = { sessionId: "s1", toolUseId: "toolu_step", command: "rm /tmp/x", hasResult: false };
    expect(interactionAwaitsCall(ix, ref)).toBe(true);
  });

  it("does not command-match a completed call (a finished duplicate is not this card)", () => {
    const ix = card({ tool_use_id: undefined, tool_input: { command: "rm /tmp/x" } });
    const ref = { sessionId: "s1", command: "rm /tmp/x", hasResult: true };
    expect(interactionAwaitsCall(ix, ref)).toBe(false);
  });

  it("treats a result as finished even when the id matches (result wins over card liveness)", () => {
    const ref = { sessionId: "s1", toolUseId: "toolu_1", hasResult: true };
    expect(interactionAwaitsCall(card(), ref)).toBe(false);
  });

  it("falls back to the command for older cards without a tool_use id", () => {
    const ix = card({ tool_use_id: undefined, tool_input: { command: "rm /tmp/x" } });
    expect(interactionAwaitsCall(ix, { sessionId: "s1", command: "rm /tmp/x", hasResult: false })).toBe(true);
    expect(interactionAwaitsCall(ix, { sessionId: "s1", command: "ls", hasResult: false })).toBe(false);
  });
});

describe("resolveAwaitingCall uniqueness", () => {
  const ix = card({ tool_use_id: undefined, created_at: "2026-12-09T10:00:05Z", tool_input: { command: "rm /tmp/x" } });

  it("resolves the single unfinished identical call", () => {
    const calls = [{ command: "rm /tmp/x", hasResult: false, order: 0, useTs: "2026-12-09T10:00:01Z" }];
    expect(resolveAwaitingCall(ix, calls)?.order).toBe(0);
  });

  it("ignores completed duplicates", () => {
    const calls = [
      { command: "rm /tmp/x", hasResult: true, order: 0 },
      { command: "rm /tmp/x", hasResult: false, order: 1 },
    ];
    expect(resolveAwaitingCall(ix, calls)?.order).toBe(1);
  });

  it("disambiguates two identical in-flight calls by timestamp/order", () => {
    const calls = [
      { command: "rm /tmp/x", hasResult: false, order: 0, useTs: "2026-12-09T09:59:00Z" },
      { command: "rm /tmp/x", hasResult: false, order: 1, useTs: "2026-12-09T10:00:02Z" },
    ];
    // The call closest before the card's created_at wins (order 1).
    expect(resolveAwaitingCall(ix, calls)?.order).toBe(1);
  });

  it("resolves an id card uniquely", () => {
    const idCard = card({ tool_use_id: "toolu_9" });
    const calls = [
      { toolUseId: "toolu_1", command: "x", hasResult: false },
      { toolUseId: "toolu_9", command: "y", hasResult: false },
    ];
    expect(resolveAwaitingCall(idCard, calls)?.toolUseId).toBe("toolu_9");
  });
});

describe("resultIsApprovalDenied", () => {
  const denied = (text: string, outcome?: Item["outcome"]): Item =>
    ({ id: "r", seq: 1, role: "assistant", kind: "tool_result", is_error: true, text, outcome });

  it("prefers the structured outcome status", () => {
    expect(resultIsApprovalDenied(denied("anything", { status: "denied" }))).toBe(true);
  });

  it.each([
    // Real shipped agent-receipts perm_prefix strings.
    ["en owner", "The owner rejected this tool call from the Persona app."],
    ["en dispatcher", "The conversation that dispatched you — your supervising conversation — rejected this tool call."],
    ["en chain", "A supervising conversation above your dispatching conversation on the custody chain rejected this tool call."],
    ["zh owner", "用户本人在 Persona 客户端上拒绝了这次工具调用。"],
    ["zh dispatcher", "派出你的对话（你的督办方）拒绝了这次工具调用。"],
    ["zh chain", "在归属链上，派出你的对话的上一级督办对话拒绝了这次工具调用。"],
    ["ja owner", "オーナーが Persona アプリからこのツール呼び出しを拒否しました。"],
    ["ja dispatcher", "あなたを派遣した会話（監督元の会話）がこのツール呼び出しを拒否しました。"],
    ["ja chain", "所有権チェーン上で、あなたを派遣した会話の一段上の監督会話がこのツール呼び出しを拒否しました。"],
  ])("matches the exact %s receipt prefix", (_label, prefix) => {
    expect(resultIsApprovalDenied(denied(prefix + "\nFeedback note"))).toBe(true);
  });

  it.each([
    ["en OS", "rm: cannot remove '/root/x': Permission denied"],
    ["zh OS", "用户权限不足，拒绝访问该文件。"],
    ["ja OS", "権限がありません: ファイルへのアクセスが拒否されました。"],
  ])("does not mislabel a localized OS permission error as Denied: %s", (_label, text) => {
    expect(resultIsApprovalDenied(denied(text))).toBe(false);
  });

  it("requires an error result and handles missing input", () => {
    expect(resultIsApprovalDenied(undefined)).toBe(false);
    expect(resultIsApprovalDenied({ id: "r", seq: 1, role: "assistant", kind: "tool_result", is_error: false, text: "The owner rejected this tool call from the Persona app." })).toBe(false);
  });
});

describe("resolveAwaitingCall tie handling", () => {
  const calls = [
    { key: "a", command: "rm x", hasResult: false, order: 0, useTs: "2026-12-09T09:59:00Z" },
    { key: "b", command: "rm x", hasResult: false, order: 1, useTs: "2026-12-09T10:00:02Z" },
  ];
  it("picks the latest call when the card has no timestamp", () => {
    const ix = card({ tool_use_id: undefined, created_at: undefined, tool_input: { command: "rm x" } });
    expect(resolveAwaitingCall(ix, calls)?.key).toBe("b");
  });
  it("picks by order when timestamps are equal", () => {
    const equal = [
      { key: "a", command: "rm x", hasResult: false, order: 0, useTs: "2026-12-09T10:00:00Z" },
      { key: "b", command: "rm x", hasResult: false, order: 1, useTs: "2026-12-09T10:00:00Z" },
    ];
    const ix = card({ tool_use_id: undefined, created_at: "2026-12-09T10:00:05Z", tool_input: { command: "rm x" } });
    expect(resolveAwaitingCall(ix, equal)?.key).toBe("b");
  });
  it("falls back to the command when the card has an id but the candidate has none", () => {
    const ix = card({ tool_use_id: "u_missing", created_at: "2026-12-09T10:00:05Z", tool_input: { command: "rm x" } });
    const c = [{ key: "k1", command: "rm x", hasResult: false }];
    expect(resolveAwaitingCall(ix, c)?.key).toBe("k1");
  });
});

describe("assignAwaitingSteps one-to-one", () => {
  const steps = [
    { key: "old", toolUseId: "u_old", command: "rm x", hasResult: false, order: 0, useTs: "2026-12-09T09:59:00Z" },
    { key: "new", toolUseId: "u_new", command: "rm x", hasResult: false, order: 1, useTs: "2026-12-09T10:00:02Z" },
  ];
  it("assigns one command-only card to exactly one step", () => {
    const ix = card({ id: "c1", tool_use_id: undefined, created_at: "2026-12-09T10:00:05Z", tool_input: { command: "rm x" } });
    const set = assignAwaitingSteps([ix], steps);
    expect([...set]).toEqual(["new"]);
  });
  it("assigns two cards to both steps one-to-one", () => {
    const cards = [
      card({ id: "c1", tool_use_id: undefined, created_at: "2026-12-09T10:00:05Z", tool_input: { command: "rm x" } }),
      card({ id: "c2", tool_use_id: undefined, created_at: "2026-12-09T10:00:06Z", tool_input: { command: "rm x" } }),
    ];
    const set = assignAwaitingSteps(cards, steps);
    expect(set.size).toBe(2);
    expect(set.has("old")).toBe(true);
    expect(set.has("new")).toBe(true);
  });
  it("gives ID cards exact ownership first", () => {
    const idCard = card({ id: "c1", tool_use_id: "u_old" });
    const commandCard = card({ id: "c2", tool_use_id: undefined, created_at: "2026-12-09T10:00:05Z", tool_input: { command: "rm x" } });
    const set = assignAwaitingSteps([commandCard, idCard], steps);
    // idCard claims old; commandCard then gets the remaining new.
    expect(set.has("old")).toBe(true);
    expect(set.has("new")).toBe(true);
  });
  it("filters by session and machine via scope", () => {
    const otherSession = card({ id: "c1", tool_use_id: undefined, session_id: "other", tool_input: { command: "rm x" } });
    expect(assignAwaitingSteps([otherSession], steps, { sid: "s1", mid: "m1" }).size).toBe(0);
    const wrongMachine = card({ id: "c2", machine_id: "m2", tool_use_id: undefined, tool_input: { command: "rm x" } });
    expect(assignAwaitingSteps([wrongMachine], steps, { sid: "s1", mid: "m1" }).size).toBe(0);
    const match = card({ id: "c3", tool_use_id: undefined, tool_input: { command: "rm x" } });
    expect(assignAwaitingSteps([match], steps, { sid: "s1", mid: "m1" }).size).toBe(1);
  });
});
