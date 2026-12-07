// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it } from "vitest";
import type { Todo } from "../../lib/todos";
import { machineID } from "../../lib/ids-wire";
import { AcceptanceEvidence } from "./AcceptanceEvidence";
it("explains an old observation and renders the subsequent background observation", async () => {
 const todo: Todo = { id:"demo",title:"Review export",created_at:"",updated_at:"", manager:"manager-a",pr_status:{url:"https://github.com/example/demo/pull/12",state:"open",draft:false,review:"required",checks:"pending",conflicts:false,checked_at:"2000-01-01T00:00:00Z"} };
 const entry = { criterion: "Delivery", mark: "met" as const, evidence: todo.pr_status!.url };
 const host=document.createElement("div");document.body.append(host);const root=createRoot(host);
 try {
  await act(async () => root.render(<AcceptanceEvidence todo={todo} entry={entry} />));
  expect(host.textContent).toContain("尚无近期成功");
  expect(host.querySelector("button")).toBeNull();
  const checkedAt = new Date().toISOString();
  await act(async () => root.render(<AcceptanceEvidence todo={{ ...todo, pr_status: { ...todo.pr_status!, checked_at: checkedAt, state: "merged" } }} entry={entry} />));
  expect(host.textContent).not.toContain("尚无近期成功");
  expect(host.querySelector("time")?.dateTime).toBe(checkedAt);
 } finally {await act(async()=>root.unmount());host.remove();}
});

it("falls back from a failed screenshot to one caption and keeps the file action", async () => {
 const todo:Todo={id:"demo",title:"Preview",created_at:"",updated_at:"",agents:[{machine_id:"box",session_id: "worker",linked_at:""}]};
 const host=document.createElement("div");document.body.append(host);const root=createRoot(host);
 try {
  await act(async()=>root.render(<AcceptanceEvidence todo={todo} entry={{criterion:"Preview",mark:"open",artifacts:[{kind:"image",machine_id: machineID("box"),path:"/tmp/example.png",label:"Screenshot"}]}}/>));
  await act(async()=>host.querySelector("img")!.dispatchEvent(new Event("error")));
  expect(host.querySelector("img")).toBeNull();
  expect(host.textContent).toBe("Screenshot");
  expect(host.querySelector("button")).not.toBeNull();
 } finally {await act(async()=>root.unmount());host.remove();}
});
