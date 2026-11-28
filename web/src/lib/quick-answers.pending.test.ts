// A "Needs you" row's one-tap answers wait for the approval rules (lib/approval-impact-load.ts, #18057): until they are
// in, a permission or a command prompt offers nothing in one tap, never an Allow the rules would take away. This file
// does not load them ahead, unlike quick-answers.test.ts.
import { describe, expect, it } from "vitest";
import { approvalRules } from "./approval-impact-load";
import { quickAnswers } from "./quick-answers";
import type { Interaction } from "./types";

const ix = (o: Partial<Interaction>): Interaction => ({ id: "i", machine_id: "m", session_id: "s", kind: "permission", ...o }) as Interaction;
const push = ix({ tool_name: "Bash", tool_input: { command: "git push" } });
const status = ix({ tool_name: "Bash", tool_input: { command: "git status" } });
const question = ix({ kind: "question", questions: [{ question: "Which?", options: [{ label: "A" }, { label: "B" }] }] });

describe("quick answers before the approval rules are in", () => {
  it("offers nothing for a permission until the rules say which it is, then what they say", async () => {
    expect(approvalRules.now()).toBeUndefined();
    expect(quickAnswers(push)).toEqual([]);
    expect(quickAnswers(status)).toEqual([]);
    // a card the rules say nothing about does not wait for them
    expect(quickAnswers(question)?.map((c) => c.label)).toEqual(["A", "B"]);
    await approvalRules.load();
    expect(quickAnswers(push)?.map((c) => c.key)).toEqual(["deny"]);
    expect(quickAnswers(status)?.map((c) => c.key)).toEqual(["allow", "deny"]);
  });
});
