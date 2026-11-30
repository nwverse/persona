import { describe, expect, it } from "vitest";
import type { FeedItem } from "./feed";
import { findTaskSource, shortSourceName, SOURCE_NAME_MAX, taskSourceAnchor, taskSourceId } from "./task-source";

const at = "2026-11-10T08:00:00Z";

describe("taskSourceId (#18618)", () => {
  it("is the conversation that opened the task", () => {
    expect(taskSourceId({ origin: "side-chat", supervision: { supervisor: "lead" } }, "main")).toBe("side-chat");
  });

  it("falls back to the supervising conversation when the task names no origin", () => {
    expect(taskSourceId({ supervision: { supervisor: "lead" } }, "main")).toBe("lead");
    expect(taskSourceId({ origin: " ", supervision: { supervisor: "lead" } }, "main")).toBe("lead");
  });

  it("is undefined when the task names neither", () => {
    expect(taskSourceId({}, "main")).toBeUndefined();
    expect(taskSourceId(undefined, "main")).toBeUndefined();
  });

  it("is undefined for a task this conversation opened, whoever supervises it", () => {
    expect(taskSourceId({ origin: "main", supervision: { supervisor: "lead" } }, "main")).toBeUndefined();
    expect(taskSourceId({ supervision: { supervisor: "main" } }, "main")).toBeUndefined();
  });
});

describe("findTaskSource (#18618)", () => {
  const conversations = [{ session_id: "side-chat", machine_id: "demo", title: "Release notes" }];
  const sessions = [{ session_id: "old-chat", machine_id: "demo", title: "Last week", archived: true }];

  it("names the main conversation as the main chat, row or not", () => {
    expect(findTaskSource("main", { main: "main", rows: [] })).toEqual({ id: "main", kind: "main", row: undefined, archived: false });
  });

  it("prefers a direction's name for a leader conversation", () => {
    const found = findTaskSource("side-chat", { rows: [conversations], directions: new Map([["side-chat", "Release"]]) });
    expect(found).toMatchObject({ kind: "direction", direction: "Release", row: conversations[0] });
  });

  it("finds a conversation's row, the assistant's list first, then archived session rows", () => {
    expect(findTaskSource("side-chat", { rows: [conversations, sessions] })).toMatchObject({ kind: "conversation", row: conversations[0], archived: false });
    expect(findTaskSource("old-chat", { rows: [conversations, sessions] })).toMatchObject({ kind: "conversation", row: sessions[0], archived: true });
  });

  it("marks the background supervisor", () => {
    expect(findTaskSource("bg", { backgroundSupervisor: "bg", rows: [[{ session_id: "bg", machine_id: "demo", title: "" }]] }).kind).toBe("background");
  });

  it("knows nothing of a conversation it has no row or name for", () => {
    expect(findTaskSource("gone", { rows: [conversations, undefined] })).toEqual({ id: "gone", archived: false });
  });
});

describe("shortSourceName (#18618)", () => {
  it("keeps a name of up to 12 characters whole", () => {
    expect(shortSourceName("Release")).toBe("Release");
    expect(shortSourceName("IT单国精排Libra实")).toBe("IT单国精排Libra实");
    expect(Array.from("IT单国精排Libra实")).toHaveLength(SOURCE_NAME_MAX);
  });

  it("cuts a longer one to 12 characters, the last an ellipsis", () => {
    expect(shortSourceName("IT单国精排Libra实验调研")).toBe("IT单国精排Libra…");
    expect(Array.from(shortSourceName("A conversation with a long title"))).toHaveLength(SOURCE_NAME_MAX);
  });

  it("never splits a character outside the BMP", () => {
    expect(shortSourceName("😀".repeat(13))).toBe(`${"😀".repeat(11)}…`);
  });
});

describe("taskSourceAnchor (#18618)", () => {
  const feed: FeedItem[] = [
    { id: "msg-task", conversation: "side-chat", at, kind: "task", ref: "todo-1" },
    { id: "msg-plan", conversation: "side-chat", at, kind: "plan", ref: "plan-1" },
  ];

  it("is the plan card the task came from, else its task card", () => {
    expect(taskSourceAnchor({ id: "todo-1", plan_id: "plan-1" }, feed)).toBe("msg-plan");
    expect(taskSourceAnchor({ id: "todo-1" }, feed)).toBe("msg-task");
    expect(taskSourceAnchor({ id: "todo-1", plan_id: "other-plan" }, feed)).toBe("msg-task");
  });

  it("is undefined when the page does not hold that message", () => {
    expect(taskSourceAnchor({ id: "todo-2" }, feed)).toBeUndefined();
    expect(taskSourceAnchor({ id: "todo-1", plan_id: "plan-1" }, undefined)).toBeUndefined();
  });
});
