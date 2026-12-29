// @vitest-environment jsdom
// A dropped screen on a tab of its own, or under the side panel's workspace tabs (#30419), is tried again by itself on
// the terminal's back-off, waits while hidden and comes back view only; a panel without those tabs waits for Reconnect.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";

const rfbs = vi.hoisted(() => [] as EventTarget[]);
vi.mock("@novnc/novnc", () => ({
  default: class extends EventTarget {
    viewOnly = true;
    constructor() {
      super();
      rfbs.push(this);
    }
    sendCredentials() {}
    disconnect() {}
  },
}));
vi.mock("../../views/theme", () => ({})); // follows the system theme through matchMedia, which jsdom has none of
vi.mock("./aes", () => ({ ensureSubtleAES: () => {} }));
vi.mock("../../lib/api", async (actual) => {
  const { mockUrlSignResponse } = await import("../../test/url-sign-fixture");
  return {
    ...(await actual<typeof import("../../lib/api")>()),
    api: async (path: string, init?: { json?: unknown }) =>
      path === "/auth/url-sign" ? mockUrlSignResponse(init)
      : path === "/machines" ? { machines: [{ id: "mac", name: "Mac", online: true }, { id: "other", name: "Other", online: true }] } : { enabled: true, screen_sharing: true },
  };
});
import { ScreenView } from "./ScreenView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const fire = (type: string, detail?: unknown) => act(() => void rfbs.at(-1)!.dispatchEvent(new CustomEvent(type, { detail })));

beforeEach(() => {
  rfbs.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const panel = { mid: "mac", token: "tok", embedded: false, name: "Mac", keep: "", unlock: false, panel: true } as const;
const retryText = () => host.querySelector("[data-screen-retry]")?.textContent ?? null;

describe("a dropped screen", () => {
  afterEach(() => vi.useRealTimers());

  it("is tried again after a second under the workspace's tabs, saying so", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    act(() => root.render(<ScreenView target={{ ...panel, retry: true }} />));
    await flush();
    expect(rfbs).toHaveLength(1);
    fire("disconnect", { clean: false });
    expect(host.querySelector("[data-screen-phase]")!.getAttribute("data-screen-phase")).toBe("closed");
    expect(retryText()).toBe(t("lib-connection.retry_in", { count: 1 }));
    act(() => vi.advanceTimersByTime(1000));
    await flush();
    expect(rfbs).toHaveLength(2);
    expect(retryText()).toBeNull();
  });

  it("waits for Reconnect in a panel without the workspace", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    act(() => root.render(<ScreenView key="plain" target={panel} />));
    await flush();
    fire("disconnect", { clean: false });
    expect(retryText()).toBeNull();
    const made = rfbs.length;
    act(() => vi.advanceTimersByTime(20_000));
    await flush();
    expect(rfbs).toHaveLength(made);
  });
});

describe("a dropped screen on a tab of its own", () => {
  const tab = { mid: "mac", token: "tok", embedded: false, name: "Mac", keep: "", unlock: false, retry: true } as const;
  let visibility: DocumentVisibilityState = "visible";
  const show = (state: DocumentVisibilityState) => act(() => {
    visibility = state;
    document.dispatchEvent(new Event("visibilitychange"));
  });
  const wait = async (ms: number) => {
    act(() => vi.advanceTimersByTime(ms));
    await flush();
  };
  const open = async (mid = "mac") => {
    act(() => root.render(<ScreenView target={{ ...tab, mid }} />));
    await flush();
  };
  const phase = () => host.querySelector("[data-screen-phase]")!.getAttribute("data-screen-phase");

  beforeEach(() => {
    visibility = "visible";
    vi.spyOn(document, "visibilityState", "get").mockImplementation(() => visibility);
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("backs off 1, 2, 4, 8, then 15 seconds, and starts over once live", async () => {
    await open();
    for (const seconds of [1, 2, 4, 8, 15, 15]) {
      const made = rfbs.length;
      fire("disconnect", { clean: false });
      expect(retryText()).toBe(t("lib-connection.retry_in", { count: seconds }));
      await wait((seconds - 1) * 1000);
      expect(rfbs).toHaveLength(made);
      await wait(1000);
      expect(rfbs).toHaveLength(made + 1);
    }
    fire("connect");
    fire("disconnect", { clean: false });
    expect(retryText()).toBe(t("lib-connection.retry_in", { count: 1 }));
  });

  it("waits while hidden and tries at once when shown again", async () => {
    await open();
    show("hidden");
    fire("disconnect", { clean: false });
    await wait(60_000);
    act(() => void window.dispatchEvent(new Event("online")));
    await flush();
    expect(rfbs).toHaveLength(1);
    expect(retryText()).toBeNull();
    show("visible");
    await flush();
    expect(rfbs).toHaveLength(2);
  });

  it("stops the count when hidden midway, and tries at once when the network returns", async () => {
    await open();
    fire("disconnect", { clean: false });
    await wait(1000);
    fire("disconnect", { clean: false });
    show("hidden");
    await wait(60_000);
    expect(rfbs).toHaveLength(2);
    show("visible");
    await flush();
    expect(rfbs).toHaveLength(3);
    fire("disconnect", { clean: false });
    act(() => void window.dispatchEvent(new Event("online")));
    await flush();
    expect(rfbs).toHaveLength(4);
    await wait(60_000);
    expect(rfbs).toHaveLength(4);
  });

  it("comes back view only", async () => {
    await open();
    fire("connect");
    await flush();
    const pressed = () => [...host.querySelectorAll("button[aria-pressed=true]")].map((b) => b.textContent);
    act(() => [...host.querySelectorAll("button")].find((b) => b.textContent === t("screen-share-screenview.take_control"))!.click());
    expect(pressed()).toEqual([t("screen-share-screenview.take_control")]);
    fire("disconnect", { clean: false });
    await wait(1000);
    fire("connect");
    await flush();
    expect(pressed()).toEqual([t("screen-share-screenview.view_only")]);
    expect((rfbs.at(-1) as unknown as { viewOnly: boolean }).viewOnly).toBe(true);
  });

  it("stops at the sign-in form, even when the server then hangs up", async () => {
    await open();
    fire("disconnect", { clean: false });
    await wait(1000);
    fire("credentialsrequired", { types: ["username", "password"] });
    expect(phase()).toBe("signin");
    fire("disconnect", { clean: false });
    await wait(60_000);
    expect(phase()).toBe("signin");
    expect(rfbs).toHaveLength(2);
    expect(host.querySelector<HTMLInputElement>("input[type=password]")!.value).toBe("");
  });

  it("counts a live connection noVNC calls clean as a drop: that is how it reports a server hanging up", async () => {
    await open();
    fire("connect");
    fire("disconnect", { clean: true });
    expect(retryText()).toBe(t("lib-connection.retry_in", { count: 1 }));
  });

  it("sends a typed password on its own attempt only", async () => {
    await open();
    fire("credentialsrequired", { types: ["password"] });
    fire("disconnect", { clean: false });
    const input = host.querySelector<HTMLInputElement>("input[type=password]")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "secret");
      input.dispatchEvent(new Event("input", { bubbles: true }));
      const account = host.querySelector<HTMLInputElement>("input[autocomplete=username]");
      if (account) {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(account, "me");
        account.dispatchEvent(new Event("input", { bubbles: true }));
      }
    });
    act(() => void host.querySelector("form")!.requestSubmit());
    await flush();
    // that attempt drops before the computer asks: the next one asks the person again
    fire("disconnect", { clean: false });
    await wait(1000);
    fire("credentialsrequired", { types: ["password"] });
    expect(phase()).toBe("signin");
    expect(host.querySelector<HTMLInputElement>("input[type=password]")!.value).toBe("");
  });

  it("drops the old computer's retry when the page moves to another", async () => {
    await open();
    fire("disconnect", { clean: false });
    await open("other");
    const made = rfbs.length;
    await wait(60_000);
    expect(rfbs).toHaveLength(made);
    expect(retryText()).toBeNull();
  });
});
