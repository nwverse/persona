import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import type { TimelineEntryMeta } from "./assistant-timeline-wire";
import { mergeRoundLocks } from "./background-fold";
import { projectChatLines, type ChatLine } from "./turns";
import type { Item } from "./types";

// The hub checks its own verdicts against the same cases (server/internal/transcript/fold_background_fixtures_test.go).
// `lock` is the round's timeline_entries reason in a page; `marked` is the item a push or a page marks for the owner.
interface SharedCase { name: string; folds: boolean; lock?: TimelineEntryMeta["lock_reason"]; marked?: string; items: Item[] }
const { cases } = JSON.parse(
  readFileSync(new URL("../../../spec/fixtures/background-fold/cases.json", import.meta.url), "utf8"),
) as { cases: SharedCase[] };
const locked = cases.filter((c) => c.lock);
const failed = cases.filter((c) => c.lock === "failure_or_alert");

const DEFAULT = { main: true, background: true, pushGrading: true };
const MODES = {
  "the default main conversation": DEFAULT,
  "push grading off": { ...DEFAULT, pushGrading: false },
  "a direction conversation": { background: true },
  "background activity detached": { ...DEFAULT, detachBackground: true },
  "folding off": { main: true, background: false },
};
const entry = (items: readonly Item[], lock?: TimelineEntryMeta["lock_reason"]) => ({
  id: `transcript:round:${items[0].id}`, class_id: "patrol_followup",
  ...(lock ? { eligibility: "locked_outside", lock_reason: lock } : { eligibility: "movable" }),
  anchor: { source_kind: "transcript", seq: items[0].seq, through_seq: items[items.length - 1].seq },
}) as TimelineEntryMeta;
const locksOf = (items: readonly Item[], lock?: TimelineEntryMeta["lock_reason"]) => mergeRoundLocks(new Map(), [entry(items, lock)]);
const hidden = (lines: readonly ChatLine[]) => lines.filter((line) => line.kind === "supervision" || line.kind === "background_fold");

describe("shared background fold cases", () => {
  it.each(cases.filter((c) => c.folds))("folds $name in the default main conversation", ({ items }) => {
    const { lines } = projectChatLines(items, { ...DEFAULT, roundLocks: locksOf(items) });
    expect(lines).toHaveLength(1);
    expect(lines[0]).toMatchObject({ kind: "supervision", foldCategory: expect.any(String) });
  });

  describe.each(Object.entries(MODES))("%s", (_mode, opts) => {
    it.each(locked)("keeps $name on the timeline by the page's lock", ({ items, lock }) => {
      const { lines } = projectChatLines(items, { ...opts, roundLocks: locksOf(items, lock) });
      expect(lines.length).toBeGreaterThan(0);
      expect(hidden(lines)).toEqual([]);
    });

    // The newest page at startup, a catch-up and the end of an older page bring neither.
    it.each(failed)("keeps $name on the timeline without a verdict or a mark", ({ items }) => {
      const { lines } = projectChatLines(items, opts);
      expect(lines.length).toBeGreaterThan(0);
      expect(hidden(lines)).toEqual([]);
    });

    it.each(failed)("keeps $name on the timeline by the pushed mark", ({ items, marked }) => {
      const { lines } = projectChatLines(items.map((it) => it.id === marked ? { ...it, supervision_user: true } : it), opts);
      expect(lines.length).toBeGreaterThan(0);
      expect(hidden(lines)).toEqual([]);
    });
  });
});

describe("round locks", () => {
  const { items } = failed[0];
  const last = items[items.length - 1];

  it("apply only to the round as the hub judged it", () => {
    const roundLocks = locksOf(items, "failure_or_alert");
    const finish: Item = { id: "c9#0", seq: 9, role: "assistant", kind: "tool_use", tool_use_id: "call-9", tool_name: "Bash", tool_input: {} };
    const wentOn: Item[] = [items[0], { ...last, is_error: false, narration: true }, finish, { id: "r10#0", seq: 10, role: "user", kind: "tool_result", tool_use_id: "call-9", text: "ok" }];
    expect(hidden(projectChatLines(wentOn, { ...DEFAULT, roundLocks }).lines)).toHaveLength(1);
  });

  it("follow a later page's verdict, keep unchanged identity and leave waiting cards to live state", () => {
    const locked = locksOf(items, "failure_or_alert");
    expect(mergeRoundLocks(locked, [entry(items, "failure_or_alert")])).toBe(locked);
    expect(mergeRoundLocks(locked, undefined)).toBe(locked);
    expect(mergeRoundLocks(locked, [entry(items)]).size).toBe(0);
    expect(locksOf(items, "pending").size).toBe(0);
  });

  it("add the rounds the hub keeps out for another reason than a failure", () => {
    const cutOff = cases.find((c) => c.name === "cut_off_mid_command")!;
    expect(hidden(projectChatLines(cutOff.items, DEFAULT).lines)).toHaveLength(1);
    expect(hidden(projectChatLines(cutOff.items, { ...DEFAULT, roundLocks: locksOf(cutOff.items, cutOff.lock) }).lines)).toEqual([]);
  });
});

describe("adopted timeline foldClasses filtering (#45548)", () => {
  const quietPatrol = cases.find((c) => c.name === "quiet_patrol")!.items;
  const openQuestion = cases.find((c) => c.name === "open_question")!.items;
  const reviewNeedsOwner = cases.find((c) => c.name === "review_needs_owner")!.items;
  const roundByClass: readonly { classId: string; foldCategory: string; items: Item[] }[] = [
    { classId: "patrol_followup", foldCategory: "patrol", items: quietPatrol },
    {
      classId: "supervision",
      foldCategory: "supervision",
      items: [
        { id: "s1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Check tasks", source: { kind: "supervision" }, injected: { kind: "system", state: "supervise", line: "Supervision" } },
        { id: "s2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "s-call", tool_name: "mcp__persona__supervision_finish", tool_input: { visibility: "silent" } },
        { id: "s3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "s-call", text: '{"visibility":"silent"}' },
      ],
    },
    {
      classId: "conversation_relay",
      foldCategory: "conversation",
      items: [
        { id: "c1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Relay note", source: { kind: "conversation", title: "Release desk" } },
        { id: "c2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "c-call", tool_name: "Read", tool_input: { file_path: "README.md" } },
        { id: "c3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "c-call", text: "ok" },
      ],
    },
    {
      classId: "scheduled_task",
      foldCategory: "scheduled_task",
      items: [
        { id: "t1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Run daily check", source: { kind: "scheduled_task", title: "Daily check" } },
        { id: "t2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "t-call", tool_name: "Bash", tool_input: { command: "date" } },
        { id: "t3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "t-call", text: "ok" },
      ],
    },
    {
      classId: "settled_approval",
      foldCategory: "settled_approval",
      items: [
        { id: "p1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Patrol prompt", source: { kind: "patrol", title: "Nightly sync" }, injected: { kind: "followup", state: "daily", title: "Nightly sync", line: "Nightly sync" } },
        { id: "p2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "p-call", tool_name: "mcp__persona__ask_user", tool_input: { questions: [{ question: "Proceed?" }] } },
        { id: "p3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "p-call", text: "Yes" },
      ],
    },
    {
      classId: "extension_info",
      foldCategory: "extension",
      items: [
        { id: "e1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Calendar synced", injected: { kind: "extension_event", state: "info", line: "Calendar synced" } },
        { id: "e2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "text", text: "Noted.", narration: true },
      ],
    },
    {
      classId: "task_done_notice",
      foldCategory: "notice",
      items: [
        { id: "n1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Weekly backup finished", injected: { kind: "task_notice", state: "done", title: "Weekly backup", line: "Weekly backup finished" } },
        { id: "n2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "text", text: "Logged.", narration: true },
      ],
    },
    {
      classId: "task_done_notice",
      foldCategory: "notice",
      items: [
        { id: "r1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Thumbs up", source: { kind: "reaction", reaction_id: "rx-1" } },
        { id: "r2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "tool_use", tool_use_id: "rx-call", tool_name: "mcp__persona__message_react", tool_input: {} },
        { id: "r3#0", seq: 3, ts: "2026-12-21T08:03:00Z", role: "user", kind: "tool_result", tool_use_id: "rx-call", text: '{"disposition":"silent","reaction_id":"rx-1"}' },
      ],
    },
  ];
  const allTranscriptClasses = [...new Set(roundByClass.map((entry) => entry.classId))];

  it.each(roundByClass)("keeps $classId ($foldCategory) on the timeline when excluded from foldClasses and folds it when included", ({ classId, foldCategory, items }) => {
    const withoutClass = new Set(allTranscriptClasses.filter((id) => id !== classId));
    const outsideResult = projectChatLines(items, { ...DEFAULT, foldClasses: withoutClass });
    expect(hidden(outsideResult.lines)).toEqual([]);
    expect(outsideResult.lines.some((line) => line.kind === "segment")).toBe(true);

    const insideResult = projectChatLines(items, { ...DEFAULT, background: false, foldClasses: new Set([classId]) });
    expect(insideResult.lines).toHaveLength(1);
    expect(insideResult.lines[0]).toMatchObject({ kind: "supervision", foldCategory });
    expect(insideResult.inlineBackgroundFold).toBe(true);
  });

  it("keeps every round unfolded and disables inlineBackgroundFold when foldClasses is empty", () => {
    for (const { items } of roundByClass) {
      const projected = projectChatLines(items, { ...DEFAULT, foldClasses: new Set() });
      expect(hidden(projected.lines)).toEqual([]);
      expect(projected.inlineBackgroundFold).toBe(false);
    }
  });

  it("keeps failures, pending decisions, and owner rounds outside even when their class is in foldClasses", () => {
    const allInside = new Set(allTranscriptClasses);
    for (const { items } of failed) {
      expect(hidden(projectChatLines(items, { ...DEFAULT, foldClasses: allInside }).lines)).toEqual([]);
    }
    expect(hidden(projectChatLines(openQuestion, { ...DEFAULT, foldClasses: allInside }).lines)).toEqual([]);
    expect(hidden(projectChatLines(reviewNeedsOwner, { ...DEFAULT, foldClasses: allInside }).lines)).toEqual([]);
    const ownerRound: Item[] = [
      { id: "u1#0", seq: 1, ts: "2026-12-21T08:01:00Z", role: "user", kind: "text", text: "Summarize status", client_msg_id: "owner-1" },
      { id: "a2#0", seq: 2, ts: "2026-12-21T08:02:00Z", role: "assistant", kind: "text", text: "All green." },
    ];
    expect(hidden(projectChatLines(ownerRound, { ...DEFAULT, foldClasses: allInside }).lines)).toEqual([]);
  });
});
