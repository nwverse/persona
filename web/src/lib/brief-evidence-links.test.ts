// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { askRow, briefRow } from "./brief-rows";

describe("brief evidence links (#22595)", () => {
  it("preserves each labelled ask link in a locally projected verification row", () => {
    const links = [{ label: "Preview", url: "https://example.com/preview" }, { label: "Report", url: "https://example.com/report" }];
    const row = askRow({ id: "demo", title: "Review the plan" }, { verdict: "Ready", asked_at: "2026-11-28T08:00:00Z", link: "https://example.com/legacy", links });
    expect(row.evidence_links).toEqual(links);
    expect(row.evidence_link).toBe("https://example.com/legacy");
    expect(briefRow(row)?.evidence_links).toEqual(links);
  });
  it("drops malformed structured evidence entries while preserving valid siblings", () => {
    const valid = { label: "Preview", url: "https://example.com/preview" };
    expect(briefRow({ id: "demo", evidence_links: [null, "bad", { label: 12, url: "bad" }, valid] })?.evidence_links).toEqual([valid]);
  });
});
