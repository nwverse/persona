// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { beforeEach, expect, it, vi } from "vitest";
import { machineID } from "../../lib/ids-wire";
import type { Todo } from "../../lib/todos";
import { AcceptanceEvidence } from "./AcceptanceEvidence";
const mocks = vi.hoisted(() => ({ send: vi.fn(), put: vi.fn(), supported: true }));
vi.mock("../../lib/ops", () => ({ apiOp: mocks.send }));
vi.mock("../../lib/store", async () => {
 const actual = await vi.importActual<typeof import("../../lib/store")>("../../lib/store");
 return { ...actual, putTodo: mocks.put,
 useStore: <T,>(selector: (state: ReturnType<typeof actual.getState>) => T) => selector({ ...actual.getState(), features: mocks.supported ? ["todo_criterion_review"] : [] }) };
});
beforeEach(() => { mocks.send.mockReset(); mocks.put.mockReset(); mocks.supported = true; });
it("explains an old observation and retries a failed task-bound read", async () => {
 const todo: Todo = { id:"demo",title:"Review export",created_at:"",updated_at:"", manager:"manager-a",pr_status:{url:"https://github.com/example/demo/pull/12",state:"open",draft:false,review:"required",checks:"pending",conflicts:false,checked_at:"2000-01-01T00:00:00Z"} };
 mocks.send.mockRejectedValueOnce(new Error("Provider unavailable")).mockResolvedValueOnce({todo:{...todo,pr_status:{...todo.pr_status,state:"merged"}}});
 const host=document.createElement("div");document.body.append(host);const root=createRoot(host);
 try {
  await act(async()=> root.render(<AcceptanceEvidence todo={todo} entry={{criterion:"Delivery",mark:"met",evidence:todo.pr_status!.url}} />));
  expect(host.textContent).toContain("尚无近期成功");
  const retry=()=> [...host.querySelectorAll("button")].find(button=>button.textContent==="重试状态")!;
  await act(async()=>retry().click());
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("Provider unavailable");
  await act(async()=>retry().click());
  expect(mocks.send).toHaveBeenCalledTimes(2);
  expect(mocks.send.mock.calls[1][0]).toBe("/todos/demo/evidence/refresh");
  expect(JSON.parse(mocks.send.mock.calls[1][1].body)).toEqual({url:todo.pr_status!.url});
  expect(mocks.put).toHaveBeenCalledWith(expect.objectContaining({manager:"manager-a",pr_status:expect.objectContaining({state:"merged"})}));
 } finally {await act(async()=>root.unmount());host.remove();}
});

it("refreshes a still-fresh observation from its visible read-only control", async () => {
 const before = new Date(Date.now()-60_000).toISOString(), after = new Date().toISOString();
 const todo: Todo = {id:"demo",title:"Review export",created_at:"",updated_at:"",manager:"manager-a",pr_status:{url:"https://github.com/example/demo/pull/12",state:"open",draft:false,review:"required",checks:"pending",conflicts:false,checked_at:before}};
 const updated = {...todo,pr_status:{...todo.pr_status!,checked_at:after}};
 mocks.send.mockResolvedValue({todo:updated});
 const host=document.createElement("div");document.body.append(host);const root=createRoot(host);
 try {
  await act(async()=>root.render(<AcceptanceEvidence todo={todo} entry={{criterion:"Delivery",mark:"met",evidence:todo.pr_status!.url}} />));
  expect(host.textContent).not.toContain("尚无近期成功");
  const refresh=[...host.querySelectorAll("button")].find(b=>b.textContent==="刷新证据");
  expect(refresh).toBeTruthy();await act(async()=>refresh!.click());
  expect(mocks.send).toHaveBeenCalledTimes(1);
  expect(mocks.send.mock.calls[0][0]).toBe("/todos/demo/evidence/refresh");
  expect(mocks.send.mock.calls[0][1].method).toBe("POST");
  expect(JSON.parse(mocks.send.mock.calls[0][1].body)).toEqual({url:todo.pr_status!.url});
  expect(mocks.put).toHaveBeenCalledWith(expect.objectContaining({manager:"manager-a",pr_status:expect.objectContaining({checked_at:after})}));
  await act(async()=>root.render(<AcceptanceEvidence todo={updated} entry={{criterion:"Delivery",mark:"met",evidence:todo.pr_status!.url}} />));
  expect(host.querySelector("time")?.getAttribute("datetime")).toBe(after);
 } finally {await act(async()=>root.unmount());host.remove();}
});
it("does not add a fresh-observation write control on an older hub", async () => {
 mocks.supported=false;
 const todo: Todo = {id:"legacy",title:"Review",created_at:"",updated_at:"",pr_status:{url:"https://github.com/example/demo/pull/12",state:"open",draft:false,review:"required",checks:"pending",conflicts:false,checked_at:new Date().toISOString()}};
 const host=document.createElement("div");document.body.append(host);const root=createRoot(host);
 try {
  await act(async()=>root.render(<AcceptanceEvidence todo={todo} entry={{criterion:"Delivery",mark:"met",evidence:todo.pr_status!.url}} />));
  expect(host.querySelectorAll("button")).toHaveLength(0);expect(mocks.send).not.toHaveBeenCalled();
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
