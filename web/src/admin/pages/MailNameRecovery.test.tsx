// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { toast } from "../../ui/atoms";
import { resetExtensionRoot, setCsrf, setTransport } from "../api";
import type { AdminExtension } from "../types";
import { MailNameRecovery } from "./MailNameRecovery";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const generationOne = "2026-12-31T04:00:00.123456789Z";
const generationTwo = "2026-12-31T05:00:00Z";
const view = {
  accounts: [{
    account_id: "current-account", email: "me@example.com", provider: "imap",
    candidates: [
      { generation: generationOne, display_name: "Old Name One" },
      { generation: generationTwo, display_name: "Old Name Two" },
    ],
  }],
  // An old mailbox without a verified current login keeps the pending notice
  // even while another account has selectable display-name candidates.
  pending: true,
};
const extension = { id: "mail", name: "Mail", source: "installed" } as AdminExtension;
let host: HTMLDivElement, root: Root;
let requests: { path: string; body: unknown }[];
let loads: number;
let restoreStatus: number;
let currentView = view;
const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const render = async () => {
  await act(async () => root.render(<MailNameRecovery extension={extension} />));
  await flush();
};
const select = async (value: string) => {
  const element = host.querySelector("select")!;
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
    setter.call(element, value);
    element.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await flush();
};
const confirm = async () => {
  const checkbox = host.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
  await act(async () => checkbox.click());
  await flush();
};
const restoreButton = () => [...host.querySelectorAll("button")].find((button) => button.textContent?.includes("恢复显示名"))!;

beforeEach(() => {
  resetExtensionRoot();
  setCsrf("test-csrf");
  requests = [];
  loads = 0;
  currentView = view;
  restoreStatus = 200;
  setTransport(async (path, init) => {
    if (path.endsWith("/storage/mail-names") && (init?.method ?? "GET") === "GET") {
      loads++;
      return reply(currentView);
    }
    if (path.endsWith("/storage/mail-names/restore")) {
      const body = JSON.parse(String(init?.body)) as { generation: string };
      requests.push({ path, body });
      if (restoreStatus === 200) {
        currentView = {
          pending: true,
          accounts: currentView.accounts.flatMap((account) => {
            const candidates = account.candidates.filter((candidate) => candidate.generation !== body.generation);
            return candidates.length ? [{ ...account, candidates }] : [];
          }),
        };
      }
      return reply(restoreStatus === 200 ? { restored: true } : { error: "try again", code: "restore_changed" }, restoreStatus);
    }
    return reply({});
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  setTransport((path, init) => fetch(path, init));
  resetExtensionRoot();
  setCsrf("");
});

describe("mail display-name recovery", () => {
  it("hides the card when no candidate exists or the hub is too old", async () => {
    setTransport(async (path) => {
      if (path.endsWith("/storage/mail-names")) return reply({ accounts: [], pending: false });
      return reply({});
    });
    await render();
    expect(host.textContent).toBe("");

    setTransport(async (path) => path.endsWith("/storage/mail-names") ? reply({ error: "missing" }, 404) : reply({}));
    await act(async () => root.unmount());
    root = createRoot(host);
    await render();
    expect(host.textContent).toBe("");
  });

  it("requires a selected generation and explicit same-account confirmation", async () => {
    await render();
    expect(restoreButton().disabled).toBe(true);
    expect(host.textContent).toContain("尚待同一邮箱");
    await select(generationOne);
    expect(restoreButton().disabled).toBe(true);
    await confirm();
    expect(restoreButton().disabled).toBe(false);
    await act(async () => restoreButton().click());
    await flush();
    expect(loads).toBe(2);
    expect(requests).toEqual([{
      path: "/api/v1/admin/extensions/mail/storage/mail-names/restore",
      body: { account_id: "current-account", generation: generationOne, confirm_same_account: true },
    }]);
    expect(toast).toHaveBeenCalledTimes(1);
    expect(host.querySelector("select")?.querySelectorAll("option")).toHaveLength(2);
    expect(host.textContent).toContain("Old Name Two");
    expect(host.textContent).not.toContain("Old Name One");
    expect(host.textContent).toContain("尚待同一邮箱");
  });

  it("keeps the selection available for retry after a failed restore", async () => {
    restoreStatus = 409;
    await render();
    await select(generationTwo);
    await confirm();
    await act(async () => restoreButton().click());
    await flush();
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("try again");
    expect(restoreButton().disabled).toBe(false);
    restoreStatus = 200;
    await act(async () => restoreButton().click());
    await flush();
    expect(loads).toBe(2);
    expect(requests).toHaveLength(2);
    expect(requests[1].body).toEqual(requests[0].body);
    expect(host.textContent).not.toContain("Old Name Two");
    expect(host.textContent).toContain("Old Name One");
  });
});
