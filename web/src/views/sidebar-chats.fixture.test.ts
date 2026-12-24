// The sidebar's order and groups of Persona chats, from the cases the iPhone replays too
// (spec/fixtures/sidebar-chats/README.md, apple/PersonaTests/SidebarChatsFixtureTests.swift).
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { sidebarConversations } from "../lib/direction-conversations";
import type { AssistantInfo, Session } from "../lib/types";
import { personaChatOrder } from "./sidebar-persona-order";

interface Case {
  name: string;
  input: { assistant: AssistantInfo; conversations: Session[]; running?: string[]; needs_you?: string[]; recent_limit?: number };
  expected: { directions: string[]; pinned: string[]; groups: { tag: string; color: string; chats: string[] }[]; waiting: string[]; recent: string[] };
}
const { schema_version, cases } = JSON.parse(
  readFileSync(resolve(__dirname, "../../../spec/fixtures/sidebar-chats/cases.json"), "utf8"),
) as { schema_version: number; cases: Case[] };
const NO_MUTES = { spaces: [], sessions: [] };
const ids = (rows: readonly Session[]) => rows.map((s) => s.session_id);

describe("the sidebar's chats (spec/fixtures/sidebar-chats)", () => {
  it("has the cases", () => {
    expect(schema_version).toBe(1);
    expect(cases.length).toBeGreaterThanOrEqual(25);
  });
  it.each(cases.map((c) => [c.name, c] as const))("%s", (_name, { input, expected }) => {
    const limit = input.recent_limit ?? 5;
    const order = personaChatOrder({
      assistant: input.assistant,
      conversations: sidebarConversations(input.conversations, []),
      preview: { tags: new Map() },
      recentCount: limit === 0 ? Number.MAX_SAFE_INTEGER : limit,
      mutes: NO_MUTES,
      treeRunningIds: new Set(input.running),
      treeNeedsYouIds: new Set(input.needs_you),
    });
    expect({
      directions: order.directions.map((d) => d.id),
      pinned: ids(order.displayedPins),
      groups: order.tagGroups.map((g) => ({ tag: g.tag, color: g.color, chats: ids(g.items) })),
      waiting: ids(order.plan.waiting),
      recent: ids(order.plan.recent),
    }).toEqual(expected);
  });
});
