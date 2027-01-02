// @vitest-environment jsdom
// An Inbox or Personal to-do owned by a non-default manager reads every launcher and model catalog from that item's
// manager rather than falling back to the default assistant's catalog (#40534).
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { HandOffStart } from "../../lib/inbox-handoff";

vi.mock("react-dom", async (original) => ({
  ...(await original<typeof import("react-dom")>()),
  createPortal: (children: React.ReactNode) => children,
}));

import { initI18n } from "../../i18n";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { readModels, resetModelListsForTests } from "../../lib/session-models";
import { getState } from "../../lib/store";
import { NewAgentModel } from "../NewAgentModel";
import { useHandoffModel } from "./handoff-model";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function Harness({ manager }: { manager: string | undefined }) {
  const [start, setStart] = useState<HandOffStart | undefined>();
  const { model } = useHandoffModel({ manager, value: start, onChange: setStart });
  return model ? <NewAgentModel {...model} /> : null;
}

const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;
let modelRequests: { path: string; manager: string | null }[];
let launcherRequests: { path: string; manager: string | null }[];

beforeEach(async () => {
  await initI18n("en");
  resetManagerChoice();
  setRosterDefault("assistant");
  resetModelListsForTests();
  modelRequests = [];
  launcherRequests = [];
  Object.assign(getState(), {
    features: [],
    assistant: { machine_id: "desk", conversations: [] },
    machines: [
      { id: "desk", name: "Desk", online: true },
      { id: "other", name: "Other", online: true, manager: "team-two" },
      { id: "third", name: "Third", online: true, manager: "team-three" },
    ],
    sessions: {},
  });
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(String(input), "http://hub");
    const headers = new Headers(init?.headers);
    const manager = headers.get(MANAGER_HEADER);
    if (url.pathname.endsWith("/launchers")) {
      launcherRequests.push({ path: url.pathname + url.search, manager });
      return json({
        launchers: [{ name: "cx", agent: "codex" }],
        default: { provider: "cx", model: manager === "team-two" ? "two-model" : manager === "team-three" ? "three-model" : "default-model" },
        tiers: [],
      });
    }
    if (url.pathname.endsWith("/models")) {
      modelRequests.push({ path: url.pathname + url.search, manager });
      if (manager === "team-two") {
        return json({ agent: "codex", models: [{ id: "two-model", name: "Team Two Model", default: true }] });
      }
      if (manager === "team-three") {
        return json({ agent: "codex", models: [{ id: "three-model", name: "Team Three Model", default: true }] });
      }
      return json({ agent: "codex", models: [{ id: "default-model", name: "Default Assistant Model", default: true }] });
    }
    if (url.pathname.startsWith("/api/v1/model-config/purposes/")) return json({}, 404);
    if (url.pathname.includes("/execution/catalog")) return json({ channels: [], routes: [] });
    return json({}, 404);
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetModelListsForTests();
  Object.assign(getState(), { features: [], assistant: null, machines: [], sessions: {} });
  vi.unstubAllGlobals();
  resetManagerChoice();
});

const settle = async () => {
  for (let i = 0; i < 10; i++) await act(async () => { await new Promise((done) => setTimeout(done, 0)); });
};

it("scopes every model catalog read to the item's non-default manager and refreshes when manager changes", async () => {
  // Pre-seed the default manager's cache under the same machine+launcher to ensure the picker never leaks it.
  await readModels("other", "cx");
  modelRequests = [];

  await act(async () => root.render(<Harness manager="team-two" />));
  await settle();

  expect(launcherRequests).toContainEqual({
    path: "/api/v1/machines/other/launchers?purpose=assistant&presets=1",
    manager: "team-two",
  });
  expect(modelRequests.length).toBeGreaterThan(0);
  expect(modelRequests.every((req) => req.manager === "team-two")).toBe(true);

  const pill = host.querySelector<HTMLButtonElement>("[data-model-pill]")!;
  expect(pill.textContent).toContain("Team Two Model");
  expect(pill.textContent).not.toContain("Default Assistant Model");

  // Opening the panel reads models from team-two as well and lists team-two's models.
  modelRequests = [];
  act(() => pill.click());
  await settle();
  expect(modelRequests.length).toBeGreaterThan(0);
  expect(modelRequests.every((req) => req.manager === "team-two")).toBe(true);
  expect(document.body.textContent).toContain("Team Two Model");
  expect(document.body.textContent).not.toContain("Default Assistant Model");

  // Switching to another non-default manager refreshes the launcher and model catalog under that manager.
  modelRequests = [];
  launcherRequests = [];
  await act(async () => root.render(<Harness manager="team-three" />));
  await settle();
  expect(launcherRequests).toContainEqual({
    path: "/api/v1/machines/third/launchers?purpose=assistant&presets=1",
    manager: "team-three",
  });
  expect(modelRequests.length).toBeGreaterThan(0);
  expect(modelRequests.every((req) => req.manager === "team-three")).toBe(true);
  expect(host.querySelector<HTMLButtonElement>("[data-model-pill]")!.textContent).toContain("Team Three Model");
});
