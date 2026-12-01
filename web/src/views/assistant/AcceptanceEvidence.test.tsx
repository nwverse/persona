// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { Todo } from "../../lib/todos";
import { AcceptanceEvidence, evidenceURL } from "./AcceptanceEvidence";
const todo: Todo = { id: "demo", title: "Preview export", created_at: "", updated_at: "" };
describe("criterion evidence", () => {
  it.each(["judge", " judge "])("attributes judge-authored checks instead of calling them unchecked (%s)", (by) => {
    const html = renderToStaticMarkup(<AcceptanceEvidence todo={todo} entry={{ criterion: "Delivery", mark: "met", evidence: "Acceptance verified", by }} />);
    expect(html).toContain("评审");
    expect(html).not.toContain("未核对");
  });
  it("shows a merged observation beside an old waiting claim", () => {
    const html = renderToStaticMarkup(<AcceptanceEvidence todo={{ ...todo, pr_status: {
      url: "https://github.com/example/demo/pull/12", title: "Export preview", state: "merged", draft: false,
      review: "approved", checks: "success", conflicts: false, checked_at: new Date().toISOString(),
    } }} entry={{ criterion: "PR delivered", mark: "met", evidence: "Waiting for https://github.com/example/demo/pull/12", by: "agent:demo/worker" }} />);
    expect(html).toContain('data-testid="acceptance-pr"');
    expect(html).toContain("已合入");
    expect(html).toContain("Agent 自报");
  });
  it("does not present old observations as current", () => {
    const html = renderToStaticMarkup(<AcceptanceEvidence todo={{ ...todo, pr_status: {
      url: "https://github.com/example/demo/pull/12", state: "open", draft: false,
      review: "approved", checks: "success", conflicts: false, checked_at: "2000-01-01T00:00:00Z",
    } }} entry={{ criterion: "PR delivered", mark: "met", evidence: "https://github.com/example/demo/pull/12" }} />);
    expect(html).toContain("状态未知");
    expect(html).not.toContain("已合入");
  });
  it("previews images only on a linked computer", () => {
    const entry = { criterion: "Preview", mark: "met" as const, artifacts: [{ kind: "image" as const, machine_id: "demo", path: "/tmp/example.png", label: "Preview" }] };
    expect(renderToStaticMarkup(<AcceptanceEvidence todo={todo} entry={entry} />)).not.toContain("<img");
    expect(renderToStaticMarkup(<AcceptanceEvidence todo={{ ...todo, agents: [{ machine_id: "demo", session_id: "worker", linked_at: "" }] }} entry={entry} />)).toContain("<img");
  });
  it("retains structured PR links with unknown observations and labels both builds", () => {
    const html = renderToStaticMarkup(<AcceptanceEvidence todo={todo} entry={{ criterion: "Delivery", mark: "stale", artifacts: [
      { kind: "pr", url: "https://github.com/example/demo/pull/12" },
      { kind: "deploy", build: "build-1", current_build: "build-2", stale: true },
    ] }} />);
    expect(html).toContain('href="https://github.com/example/demo/pull/12"');
    expect(html).toContain("状态未知");
    expect(html).toContain("核对时 build");
    expect(html).toContain("build-1");
    expect(html).toContain("build-2");
  });
  it("rejects unsafe evidence links", () => {
    expect(evidenceURL("javascript:alert(1)")).toBeUndefined();
    expect(evidenceURL("https://user:secret@example.com")).toBeUndefined();
    expect(evidenceURL("https://example.com/result")).toBe("https://example.com/result");
  });
});

it("renders drive and share evidence from linked Windows nodes", () => {
 for (const path of [String.raw`C:\reports\preview.png`, "d:/reports/preview.png", String.raw`\\server\share\preview.png`]) {
  const html=renderToStaticMarkup(<AcceptanceEvidence todo={{ ...todo, agents:[{machine_id:"demo",session_id:"worker",linked_at:""}] }} entry={{criterion:"Preview",mark:"met",artifacts:[{kind:"image",machine_id:"demo",path}]}} />);
  expect(html).toContain("<img");
  expect(html).toContain('alt="preview.png"');
 }
});

it("keeps an old confirmed merge visible", () => {
 const html=renderToStaticMarkup(<AcceptanceEvidence todo={{...todo,pr_status:{url:"https://github.com/example/demo/pull/12",state:"merged",draft:false,review:"approved",checks:"success",conflicts:false,checked_at:"2000-01-01T00:00:00Z"}}} entry={{criterion:"Delivery",mark:"met",evidence:"https://github.com/example/demo/pull/12"}} />);
 expect(html).toContain("已合入");
 expect(html).not.toContain("状态未知");
});
