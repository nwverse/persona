// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { Todo } from "../../lib/todos";
import { CriterionSummary } from "./CriterionSummary";
import TaskDeliverables, { registeredTaskArtifacts, closingLinks } from "./TaskDeliverables";
const base: Todo = { id: "demo", title: "Report", created_at: "", updated_at: "" };
describe("core task products", () => {
 it("shows supervisor and Agent products once, using the normal preview and fresh PR facts", () => {
  const file = { kind: "file" as const, machine_id: "box", path: "/tmp/report.html", label: "Report preview" };
  const todo: Todo = { ...base, agents: [{machine_id:"box",session_id:"agent",linked_at:""}], supervision: { supervisor:"main", done_when:["Report"], criteria:[{criterion:"Report",state:"met",artifacts:[file,{kind:"image",machine_id:"box",path:"/tmp/preview.png",label:"Screenshot"},{kind:"pr",url:"https://github.com/example/demo/pull/1"}]}], reviews:[{at:"",verdict:"accepted",checks:[{criterion:"Report",met:true,artifacts:[file]}]}]}, pr_status:{url:"https://github.com/example/demo/pull/1",state:"merged",draft:false,checks:"success",review:"approved",conflicts:false,checked_at:new Date().toISOString()} };
  expect(registeredTaskArtifacts(todo)).toHaveLength(3);
  const html=renderToStaticMarkup(<TaskDeliverables todo={todo}/>);
  expect(html.match(/Report preview/g)).toHaveLength(1);
  expect(html).toContain("<img");
  expect(html).toContain("已合入");
  const card=renderToStaticMarkup(<CriterionSummary todo={todo}/>);
  expect(card.match(/data-task-deliverables/g)).toHaveLength(1);
  expect(card).not.toContain("当前核对");
 });
 it("preserves distinct report query strings and case-sensitive paths", () => {
  expect(registeredTaskArtifacts({...base,supervision:{supervisor:"main",criteria:[{criterion:"Report",state:"met",artifacts:[{kind:"url",url:"https://example.com/Report?v=1"},{kind:"url",url:"https://example.com/Report?v=2"},{kind:"url",url:"https://example.com/report?v=1"}]}]}})).toHaveLength(3);
 });
 it("does not trust unsafe closing links or mistake prose for an observed merge", () => {
  expect(closingLinks("https://user:secret@example.com javascript:alert(1) https://github.com/example/demo/pull/1.")).toEqual([{kind:"pr",url:"https://github.com/example/demo/pull/1"}]);
  const html=renderToStaticMarkup(<TaskDeliverables todo={{...base,supervision:{supervisor:"main",criteria:[{criterion:"Report",state:"met",artifacts:[{kind:"file",machine_id:"unrelated",path:"/tmp/private.html"},{kind:"pr",url:"https://github.com/example/demo/pull/1"}]}]}}}/>);
  expect(html).not.toContain("private.html");
  expect(html).toContain("状态未知");
  expect(html).not.toContain("已合入");
 });
});
