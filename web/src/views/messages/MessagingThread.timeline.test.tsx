// @vitest-environment jsdom
// Regression tests for MessagingThread read-reporting gates, silent refresh pagination merge,
// out-of-order response sequence fencing, provider/conversation/account epoch fencing,
// unmount cleanup, and credentialOwner() fencing across loadLatest, loadOlder, and handleSend.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setToken } from "../../lib/api";
import type { MessagingMessage, MessagingMessagePage, MessagingSource } from "../../lib/extension-wire";
import { resolveMessagingCapabilities, type MessagingSourceProvider } from "../../lib/messaging-sources";

type HubListener = (ev: Record<string, unknown>) => void;
const { hubListeners, toasts } = vi.hoisted(() => ({
  hubListeners: new Map<string, Set<HubListener>>(),
  toasts: [] as { text: string; tone?: string }[],
}));

vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return {
    ...real,
    onHubEvent: (type: string, listener: HubListener) => {
      if (!hubListeners.has(type)) hubListeners.set(type, new Set());
      hubListeners.get(type)!.add(listener);
      return () => {
        hubListeners.get(type)?.delete(listener);
      };
    },
  };
});

vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => void toasts.push({ text, tone }),
}));

function emitHubEvent(type: string, payload: Record<string, unknown>) {
  for (const listener of [...(hubListeners.get(type) ?? [])]) {
    listener(payload);
  }
}

import { t } from "../../i18n";
import { resetMessagingSendersCacheForTests } from "../inbox/outbound-senders";
import { MessagingThread } from "./MessagingThread";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeSource(id: string, name: string): MessagingSource {
  return {
    extension: `ext-${id}`,
    id,
    name,
    icon: "chat",
    capabilities: ["send", "read"],
  };
}

function makeMsg(id: string, position: string, text: string, senderName = "peer-one"): MessagingMessage {
  return {
    id,
    position,
    sender: { name: senderName },
    mine: false,
    parts: [{ kind: "text", text }],
    text,
  };
}

function makeProvider(
  source: MessagingSource,
  impl: {
    messages: (
      conversationId: string,
      opts?: { before?: string; after?: string; around?: string; limit?: number; topic?: boolean; account?: string },
    ) => Promise<MessagingMessagePage>;
    send?: MessagingSourceProvider["send"];
    markRead?: MessagingSourceProvider["markRead"];
  },
) {
  const capabilities = resolveMessagingCapabilities(source);
  const messagesMock = vi.fn(impl.messages);
  const sendMock = vi.fn(impl.send ?? (async () => ({ message_id: "msg-sent" })));
  const markReadMock = vi.fn(impl.markRead ?? (async () => {}));
  const provider: MessagingSourceProvider = {
    source,
    capabilities,
    status: vi.fn(async () => ({ configured: true, connected: true, signed_in: true })),
    conversations: vi.fn(async () => ({ conversations: [] })),
    messages: messagesMock,
    send: sendMock,
    markRead: markReadMock,
    mediaUrl: (p) => p,
  };
  return { provider, messagesMock, sendMock, markReadMock };
}

interface ScrollBoxMetrics {
  scrollHeight: number;
  clientHeight: number;
  scrollTop: number;
}

function attachScrollMetrics(el: HTMLElement, initial: ScrollBoxMetrics): ScrollBoxMetrics {
  const state = { ...initial };
  Object.defineProperty(el, "scrollHeight", {
    configurable: true,
    get: () => state.scrollHeight,
  });
  Object.defineProperty(el, "clientHeight", {
    configurable: true,
    get: () => state.clientHeight,
  });
  Object.defineProperty(el, "scrollTop", {
    configurable: true,
    get: () => state.scrollTop,
    set: (next: number) => {
      const maxTop = Math.max(0, state.scrollHeight - state.clientHeight);
      state.scrollTop = Math.max(0, Math.min(next, maxTop));
    },
  });
  return state;
}

let host: HTMLDivElement;
let root: Root;
let visibility: DocumentVisibilityState = "visible";
let hidden = false;
let visibilitySpy: ReturnType<typeof vi.spyOn>;
let hiddenSpy: ReturnType<typeof vi.spyOn>;

const flush = async (n = 8) => {
  for (let i = 0; i < n; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const scrollContainer = () => host.querySelector<HTMLDivElement>("div.overflow-y-auto")!;
const renderedTexts = () =>
  [...host.querySelectorAll<HTMLElement>("div.rounded-\\[14px\\]")].map((el) => el.textContent?.trim() ?? "");
const loadEarlierBtn = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("messages.load_earlier"));
const composerBox = () => host.querySelector<HTMLTextAreaElement>("textarea")!;
const sendBtn = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("messages.send"))!;

const typeInto = async (el: HTMLTextAreaElement, value: string) => {
  const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
  await act(async () => {
    set.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
};

const setPageVisibility = async (nextVisible: boolean) => {
  visibility = nextVisible ? "visible" : "hidden";
  hidden = !nextVisible;
  await act(async () => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await flush();
};

beforeEach(() => {
  resetMessagingSendersCacheForTests();
  hubListeners.clear();
  toasts.length = 0;
  visibility = "visible";
  hidden = false;
  visibilitySpy = vi.spyOn(document, "visibilityState", "get").mockImplementation(() => visibility);
  hiddenSpy = vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
  Element.prototype.scrollIntoView = vi.fn();
  setToken("token-alpha", "tok-alpha");

  vi.stubGlobal("fetch", vi.fn(async () => ({
    ok: false,
    status: 404,
    text: async () => JSON.stringify({ code: "not_found", error: "not found" }),
    headers: new Headers(),
  })));

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  visibilitySpy.mockRestore();
  hiddenSpy.mockRestore();
  resetMessagingSendersCacheForTests();
  vi.unstubAllGlobals();
});

describe("MessagingThread read gates and timeline fencing", () => {
  it("suppresses markRead while tab is hidden and catches up on foreground visibilitychange", async () => {
    visibility = "hidden";
    hidden = true;
    const source = makeSource("space-a", "Space Alpha");
    let pageMessages = [
      makeMsg("msg-1", "1", "First note"),
      makeMsg("msg-2", "2", "Second note"),
    ];
    const { provider, markReadMock } = makeProvider(source, {
      messages: async () => ({ messages: pageMessages, has_older: false }),
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" account="acct-a" />);
    });
    await flush();

    expect(renderedTexts()).toEqual(["First note", "Second note"]);
    expect(markReadMock).not.toHaveBeenCalled();

    // Incoming messaging push while still hidden updates list without marking read.
    pageMessages = [
      ...pageMessages,
      makeMsg("msg-3", "3", "Third note while hidden"),
    ];
    await act(async () => {
      emitHubEvent("messaging", { source: "space-a", conversations: ["conv-1"] });
    });
    await flush();

    expect(renderedTexts()).toEqual(["First note", "Second note", "Third note while hidden"]);
    expect(markReadMock).not.toHaveBeenCalled();

    // Returning to foreground reports latest read position once.
    await setPageVisibility(true);
    expect(markReadMock).toHaveBeenCalledTimes(1);
    expect(markReadMock).toHaveBeenLastCalledWith("conv-1", { position: "3" }, "acct-a");

    // Repeated visibilitychange with unchanged position does not double-report.
    await setPageVisibility(true);
    expect(markReadMock).toHaveBeenCalledTimes(1);
  });

  it("blocks markRead when document.hidden is true even if visibilityState is visible", async () => {
    visibility = "visible";
    hidden = true;
    const source = makeSource("space-a", "Space Alpha");
    const { provider, markReadMock } = makeProvider(source, {
      messages: async () => ({
        messages: [makeMsg("msg-1", "1", "Hidden flag note")],
        has_older: false,
      }),
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" />);
    });
    await flush();
    expect(markReadMock).not.toHaveBeenCalled();

    hidden = false;
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await flush();
    expect(markReadMock).toHaveBeenCalledTimes(1);
    expect(markReadMock).toHaveBeenLastCalledWith("conv-1", { position: "1" }, undefined);
  });

  it("suppresses markRead when scrolled up reading history and catches up when scrolled back to bottom", async () => {
    const source = makeSource("space-a", "Space Alpha");
    let pageMessages = [
      makeMsg("msg-1", "1", "History line one"),
      makeMsg("msg-2", "2", "History line two"),
    ];
    const { provider, markReadMock } = makeProvider(source, {
      messages: async () => ({ messages: pageMessages, has_older: false }),
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" account="acct-a" />);
    });
    await flush();

    expect(markReadMock).toHaveBeenCalledTimes(1);
    expect(markReadMock).toHaveBeenLastCalledWith("conv-1", { position: "2" }, "acct-a");

    const scroller = scrollContainer();
    const metrics = attachScrollMetrics(scroller, {
      scrollHeight: 1800,
      clientHeight: 500,
      scrollTop: 120,
    });
    await act(async () => {
      scroller.dispatchEvent(new Event("scroll"));
    });
    await flush();

    // Push arrives while user is scrolled up reading older history.
    pageMessages = [
      ...pageMessages,
      makeMsg("msg-3", "3", "Fresh unread arrival"),
    ];
    metrics.scrollHeight = 1920;
    await act(async () => {
      emitHubEvent("messaging", { source: "space-a", conversations: ["conv-1"] });
    });
    await flush();

    expect(renderedTexts()).toEqual(["History line one", "History line two", "Fresh unread arrival"]);
    expect(metrics.scrollTop).toBe(120);
    expect(markReadMock).toHaveBeenCalledTimes(1);

    // Visibility ping while still scrolled up must not report read either.
    await setPageVisibility(true);
    expect(markReadMock).toHaveBeenCalledTimes(1);

    // Scrolling back to bottom triggers catch-up markRead for position "3".
    metrics.scrollTop = 1400;
    await act(async () => {
      scroller.dispatchEvent(new Event("scroll"));
    });
    await flush();

    expect(markReadMock).toHaveBeenCalledTimes(2);
    expect(markReadMock).toHaveBeenLastCalledWith("conv-1", { position: "3" }, "acct-a");
  });

  it("preserves already-loaded older pages and pagination state on silent refresh merge", async () => {
    const source = makeSource("space-a", "Space Alpha");
    let silentPushCount = 0;
    const { provider } = makeProvider(source, {
      messages: async (_cid, opts) => {
        if (opts?.before === "pos-3") {
          return {
            messages: [
              makeMsg("msg-1", "pos-1", "Older message one"),
              makeMsg("msg-2", "pos-2", "Older message two"),
            ],
            has_older: false,
            older_cursor: "pos-1",
          };
        }
        silentPushCount += 1;
        if (silentPushCount === 1) {
          return {
            messages: [
              makeMsg("msg-3", "pos-3", "Middle message three"),
              makeMsg("msg-4", "pos-4", "Latest message four"),
            ],
            has_older: true,
            older_cursor: "pos-3",
          };
        }
        return {
          messages: [
            makeMsg("msg-4", "pos-4", "Latest message four edited"),
            makeMsg("msg-5", "pos-5", "Newest message five"),
          ],
          has_older: true,
          older_cursor: "pos-4",
        };
      },
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" />);
    });
    await flush();

    expect(renderedTexts()).toEqual(["Middle message three", "Latest message four"]);
    expect(loadEarlierBtn()).toBeDefined();

    // Load older page -> timeline now holds msg-1..msg-4 and hasOlder becomes false.
    await act(async () => {
      loadEarlierBtn()!.click();
    });
    await flush();

    expect(renderedTexts()).toEqual([
      "Older message one",
      "Older message two",
      "Middle message three",
      "Latest message four",
    ]);
    expect(loadEarlierBtn()).toBeUndefined();

    // Silent refresh returns only the newest window [msg-4(edited), msg-5].
    await act(async () => {
      emitHubEvent("messaging", { source: "space-a", conversations: ["conv-1"] });
    });
    await flush();

    expect(renderedTexts()).toEqual([
      "Older message one",
      "Older message two",
      "Middle message three",
      "Latest message four edited",
      "Newest message five",
    ]);
    // Pagination must not revert to hasOlder=true when older prefix is preserved.
    expect(loadEarlierBtn()).toBeUndefined();
  });

  it("discards stale out-of-order loadLatest responses without overwriting state or reporting read", async () => {
    const source = makeSource("space-a", "Space Alpha");
    const req1 = deferred<MessagingMessagePage>();
    const req2 = deferred<MessagingMessagePage>();
    let callCount = 0;
    const { provider, markReadMock } = makeProvider(source, {
      messages: async () => {
        callCount += 1;
        return callCount === 1 ? req1.promise : req2.promise;
      },
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" />);
    });
    await flush();

    // Trigger a newer silent refresh before the first request finishes.
    await act(async () => {
      emitHubEvent("messaging", { source: "space-a", conversations: ["conv-1"] });
    });
    await flush();
    expect(callCount).toBe(2);

    // Newer request resolves first.
    req2.resolve({
      messages: [
        makeMsg("msg-10", "10", "Newer snapshot ten"),
        makeMsg("msg-11", "11", "Newer snapshot eleven"),
      ],
      has_older: false,
    });
    await flush();

    expect(renderedTexts()).toEqual(["Newer snapshot ten", "Newer snapshot eleven"]);
    expect(markReadMock).toHaveBeenCalledTimes(1);
    expect(markReadMock).toHaveBeenLastCalledWith("conv-1", { position: "11" }, undefined);

    // Older request resolves late and must be completely ignored.
    req1.resolve({
      messages: [
        makeMsg("msg-1", "1", "Stale snapshot one"),
        makeMsg("msg-2", "2", "Stale snapshot two"),
      ],
      has_older: true,
      older_cursor: "1",
    });
    await flush();

    expect(renderedTexts()).toEqual(["Newer snapshot ten", "Newer snapshot eleven"]);
    expect(loadEarlierBtn()).toBeUndefined();
    expect(markReadMock).toHaveBeenCalledTimes(1);
  });

  it("fences in-flight loadOlder and loadLatest across provider/conversation switch and unmount cleanup", async () => {
    const sourceA = makeSource("space-a", "Space Alpha");
    const sourceB = makeSource("space-b", "Space Beta");
    const olderA = deferred<MessagingMessagePage>();
    const lateLatestA = deferred<MessagingMessagePage>();
    let aLatestCalls = 0;

    const provA = makeProvider(sourceA, {
      messages: async (_cid, opts) => {
        if (opts?.before) return olderA.promise;
        aLatestCalls += 1;
        if (aLatestCalls === 1) {
          return {
            messages: [makeMsg("msg-a2", "a2", "Alpha latest")],
            has_older: true,
            older_cursor: "a2",
          };
        }
        return lateLatestA.promise;
      },
    });
    const provB = makeProvider(sourceB, {
      messages: async () => ({
        messages: [makeMsg("msg-b1", "b1", "Beta current")],
        has_older: false,
      }),
    });

    await act(async () => {
      root.render(<MessagingThread provider={provA.provider} conversationId="conv-1" account="acct-a" />);
    });
    await flush();

    // Start in-flight loadOlder and a second loadLatest on provider A.
    await act(async () => {
      loadEarlierBtn()!.click();
    });
    await act(async () => {
      emitHubEvent("messaging", { source: "space-a", conversations: ["conv-1"] });
    });
    await flush();

    // Switch to provider B / conv-2 / acct-b before A's requests settle.
    await act(async () => {
      root.render(<MessagingThread provider={provB.provider} conversationId="conv-2" account="acct-b" />);
    });
    await flush();

    expect(renderedTexts()).toEqual(["Beta current"]);
    expect(provB.markReadMock).toHaveBeenCalledTimes(1);
    expect(provA.markReadMock).toHaveBeenCalledTimes(1);

    // Late provider A responses must be dropped without contaminating provider B or reporting read.
    olderA.resolve({
      messages: [makeMsg("msg-a1", "a1", "Leaked alpha older")],
      has_older: false,
    });
    lateLatestA.resolve({
      messages: [makeMsg("msg-a3", "a3", "Leaked alpha latest")],
      has_older: false,
    });
    await flush();

    expect(renderedTexts()).toEqual(["Beta current"]);
    expect(provA.markReadMock).toHaveBeenCalledTimes(1);
    expect(provB.markReadMock).toHaveBeenCalledTimes(1);

    // Unmount cleanup fences any in-flight request from calling markRead after unmount.
    const unmountPending = deferred<MessagingMessagePage>();
    const provC = makeProvider(makeSource("space-c", "Space Gamma"), {
      messages: async () => unmountPending.promise,
    });
    await act(async () => {
      root.render(<MessagingThread provider={provC.provider} conversationId="conv-3" />);
    });
    await flush();
    act(() => root.unmount());
    unmountPending.resolve({
      messages: [makeMsg("msg-c1", "c1", "After unmount")],
      has_older: false,
    });
    await flush();
    expect(provC.markReadMock).not.toHaveBeenCalled();

    // Re-create root so afterEach unmount stays clean.
    root = createRoot(host);
  });

  it("fences in-flight loadLatest, loadOlder, and handleSend when credentialOwner rotates", async () => {
    const source = makeSource("space-a", "Space Alpha");
    const olderAlpha = deferred<MessagingMessagePage>();
    const sendAlpha = deferred<{ message_id: string }>();
    let latestCall = 0;

    const { provider, messagesMock, markReadMock } = makeProvider(source, {
      messages: async (_cid, opts) => {
        if (opts?.before) return olderAlpha.promise;
        latestCall += 1;
        if (latestCall === 1) {
          return {
            messages: [makeMsg("msg-alpha-2", "2", "Alpha account message")],
            has_older: true,
            older_cursor: "2",
          };
        }
        return {
          messages: [makeMsg("msg-beta-1", "101", "Beta account message")],
          has_older: false,
        };
      },
      send: async () => sendAlpha.promise,
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" account="acct-a" />);
    });
    await flush();
    expect(renderedTexts()).toEqual(["Alpha account message"]);
    expect(markReadMock).toHaveBeenCalledTimes(1);

    // Kick off in-flight loadOlder and handleSend under token-alpha.
    await act(async () => {
      loadEarlierBtn()!.click();
    });
    await typeInto(composerBox(), "Alpha outgoing text");
    await act(async () => {
      sendBtn().click();
    });
    await flush();

    // Rotate credential to token-beta while both olderAlpha and sendAlpha are in flight.
    await act(async () => {
      setToken("token-beta", "tok-beta");
    });
    await flush();

    expect(renderedTexts()).toEqual(["Beta account message"]);
    expect(composerBox().value).toBe("");
    await typeInto(composerBox(), "Beta draft kept");
    const callsBeforeStaleSettle = messagesMock.mock.calls.length;
    const readsBeforeStaleSettle = markReadMock.mock.calls.length;

    // Resolve stale alpha loadOlder and sendAlpha -> must be discarded completely.
    olderAlpha.resolve({
      messages: [makeMsg("msg-alpha-1", "1", "Leaked alpha older page")],
      has_older: false,
    });
    sendAlpha.resolve({ message_id: "msg-alpha-sent" });
    await flush();

    expect(renderedTexts()).toEqual(["Beta account message"]);
    expect(composerBox().value).toBe("Beta draft kept");
    expect(messagesMock.mock.calls.length).toBe(callsBeforeStaleSettle);
    expect(markReadMock.mock.calls.length).toBe(readsBeforeStaleSettle);
  });

  it("preserves older pages on post-send refresh and respects visibility gate after send", async () => {
    const source = makeSource("space-a", "Space Alpha");
    const sendDeferred = deferred<{ message_id: string }>();
    let latestCalls = 0;
    const { provider, markReadMock } = makeProvider(source, {
      messages: async (_cid, opts) => {
        if (opts?.before === "pos-2") {
          return {
            messages: [makeMsg("msg-1", "pos-1", "Earlier context")],
            has_older: false,
            older_cursor: "pos-1",
          };
        }
        latestCalls += 1;
        if (latestCalls === 1) {
          return {
            messages: [makeMsg("msg-2", "pos-2", "Current prompt")],
            has_older: true,
            older_cursor: "pos-2",
          };
        }
        return {
          messages: [
            makeMsg("msg-2", "pos-2", "Current prompt"),
            makeMsg("msg-3", "pos-3", "Sent reply"),
          ],
          has_older: true,
          older_cursor: "pos-2",
        };
      },
      send: async () => sendDeferred.promise,
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" />);
    });
    await flush();

    // Load older page first.
    await act(async () => {
      loadEarlierBtn()!.click();
    });
    await flush();
    expect(renderedTexts()).toEqual(["Earlier context", "Current prompt"]);
    expect(markReadMock).toHaveBeenCalledTimes(1);

    // Send reply and switch tab hidden while send is in flight.
    await typeInto(composerBox(), "Sent reply");
    await act(async () => {
      sendBtn().click();
    });
    await setPageVisibility(false);
    sendDeferred.resolve({ message_id: "msg-3" });
    await flush();

    // Post-send silent refresh kept older page and did not markRead while hidden.
    expect(renderedTexts()).toEqual(["Earlier context", "Current prompt", "Sent reply"]);
    expect(loadEarlierBtn()).toBeUndefined();
    expect(markReadMock).toHaveBeenCalledTimes(1);

    // Returning to foreground catches up read position to pos-3.
    await setPageVisibility(true);
    expect(markReadMock).toHaveBeenCalledTimes(2);
    expect(markReadMock).toHaveBeenLastCalledWith("conv-1", { position: "pos-3" }, undefined);
  });

  it("blocks stale response and error toast via credentialOwner() when token rotates in storage before React re-renders", async () => {
    const source = makeSource("space-a", "Space Alpha");
    const olderInflight = deferred<MessagingMessagePage>();
    const betaReload = deferred<MessagingMessagePage>();
    let latestCalls = 0;
    const { provider, markReadMock } = makeProvider(source, {
      messages: async (_cid, opts) => {
        if (opts?.before) return olderInflight.promise;
        latestCalls += 1;
        if (latestCalls === 1) {
          return {
            messages: [makeMsg("msg-1", "1", "Initial alpha")],
            has_older: true,
            older_cursor: "1",
          };
        }
        return betaReload.promise;
      },
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" />);
    });
    await flush();
    expect(markReadMock).toHaveBeenCalledTimes(1);

    // Start in-flight loadOlder under token-alpha.
    await act(async () => {
      loadEarlierBtn()!.click();
    });

    // Rotate token in storage (e.g. another tab) without firing storage event yet, then reject in-flight loadOlder.
    await act(async () => {
      localStorage.setItem("persona.token", "token-beta");
      olderInflight.reject(new Error("stale alpha older failure"));
    });
    await flush();

    // credentialOwner() fence must discard the stale error without toasting into the new session.
    expect(toasts).toEqual([]);
    expect(markReadMock).toHaveBeenCalledTimes(1);

    // Settle the new credential owner's load cleanly.
    betaReload.resolve({
      messages: [makeMsg("msg-3", "3", "Fresh beta")],
      has_older: false,
    });
    await flush();
    expect(renderedTexts()).toEqual(["Fresh beta"]);
    expect(markReadMock).toHaveBeenCalledTimes(2);
    expect(markReadMock).toHaveBeenLastCalledWith("conv-1", { position: "3" }, undefined);
  });

  it("retries markRead after a transient rejection when user returns to foreground", async () => {
    const source = makeSource("space-a", "Space Alpha");
    let attempts = 0;
    const { provider, markReadMock } = makeProvider(source, {
      messages: async () => ({
        messages: [makeMsg("msg-1", "1", "Retryable read note")],
        has_older: false,
      }),
      markRead: async () => {
        attempts += 1;
        if (attempts === 1) throw new Error("temporary network failure");
      },
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" />);
    });
    await flush();
    expect(markReadMock).toHaveBeenCalledTimes(1);

    await setPageVisibility(true);
    expect(markReadMock).toHaveBeenCalledTimes(2);
    expect(markReadMock).toHaveBeenLastCalledWith("conv-1", { position: "1" }, undefined);
  });

  it("keeps initial non-silent load active and preserves error retry when a concurrent silent refresh fails", async () => {
    const source = makeSource("space-a", "Space Alpha");
    const initialSuccessReq = deferred<MessagingMessagePage>();
    const silentFailReq = deferred<MessagingMessagePage>();
    let callCount = 0;

    const { provider, markReadMock } = makeProvider(source, {
      messages: async () => {
        callCount += 1;
        if (callCount === 1) return initialSuccessReq.promise;
        return silentFailReq.promise;
      },
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" account="acct-a" />);
    });
    await flush();
    expect(host.textContent).toContain(t("messages.loading_source", { name: source.name }));

    // A push triggers a silent refresh that fails before the initial load finishes.
    await act(async () => {
      emitHubEvent("messaging", { source: "space-a", conversations: ["conv-1"] });
    });
    silentFailReq.reject(new Error("transient push refresh failure"));
    await flush();

    // Must remain in loading state (never drop into blank empty-conversation screen).
    expect(host.textContent).toContain(t("messages.loading_source", { name: source.name }));
    expect(host.textContent).not.toContain(t("messages.empty_conversation"));

    // In-flight initial load resolves and must NOT be invalidated by the failed silent refresh.
    initialSuccessReq.resolve({
      messages: [
        makeMsg("msg-1", "pos-1", "Initial message one"),
        makeMsg("msg-2", "pos-2", "Initial message two"),
      ],
      has_older: false,
    });
    await flush();

    expect(renderedTexts()).toEqual(["Initial message one", "Initial message two"]);
    expect(markReadMock).toHaveBeenCalledTimes(1);
    expect(markReadMock).toHaveBeenLastCalledWith("conv-1", { position: "pos-2" }, "acct-a");

    // Second conversation: initial load also fails after silent refresh failed -> shows error + Retry.
    const initialFailReq = deferred<MessagingMessagePage>();
    const silentFailReq2 = deferred<MessagingMessagePage>();
    const retrySuccessReq = deferred<MessagingMessagePage>();
    let callCount2 = 0;
    const prov2 = makeProvider(makeSource("space-b", "Space Beta"), {
      messages: async () => {
        callCount2 += 1;
        if (callCount2 === 1) return initialFailReq.promise;
        if (callCount2 === 2) return silentFailReq2.promise;
        return retrySuccessReq.promise;
      },
    });

    await act(async () => {
      root.render(<MessagingThread provider={prov2.provider} conversationId="conv-2" />);
    });
    await flush();

    await act(async () => {
      emitHubEvent("messaging", { source: "space-b", conversations: ["conv-2"] });
    });
    silentFailReq2.reject(new Error("silent push timeout"));
    await flush();
    expect(host.textContent).toContain(t("messages.loading_source", { name: "Space Beta" }));

    initialFailReq.reject(new Error("initial fetch failed"));
    await flush();

    expect(host.textContent).toContain("initial fetch failed");
    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("messages.retry"),
    );
    expect(retryBtn).toBeDefined();

    await act(async () => {
      retryBtn!.click();
    });
    retrySuccessReq.resolve({
      messages: [makeMsg("msg-b1", "b1", "Recovered after retry")],
      has_older: false,
    });
    await flush();

    expect(renderedTexts()).toEqual(["Recovered after retry"]);
  });

  it("keeps non-silent load authoritative so an earlier in-flight silent refresh cannot override or roll it back", async () => {
    const source = makeSource("space-a", "Space Alpha");
    const silentStaleReq = deferred<MessagingMessagePage>();
    const retryPrimaryReq = deferred<MessagingMessagePage>();
    let callCount = 0;

    const { provider, markReadMock } = makeProvider(source, {
      messages: async () => {
        callCount += 1;
        if (callCount === 1) throw new Error("boot failure");
        if (callCount === 2) return silentStaleReq.promise;
        return retryPrimaryReq.promise;
      },
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" />);
    });
    await flush();

    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("messages.retry"),
    );
    expect(retryBtn).toBeDefined();

    // Start an earlier silent refresh from WS push, then user clicks Retry (non-silent).
    await act(async () => {
      emitHubEvent("messaging", { source: "space-a", conversations: ["conv-1"] });
    });
    await flush();
    await act(async () => {
      retryBtn!.click();
    });
    await flush();
    expect(callCount).toBe(3);

    // Earlier silent refresh settles first while non-silent Retry is in flight -> must be dropped.
    silentStaleReq.resolve({
      messages: [makeMsg("msg-old", "old", "Earlier silent snapshot")],
      has_older: false,
    });
    await flush();
    expect(renderedTexts()).toEqual([]);
    expect(host.textContent).toContain(t("messages.loading_source", { name: source.name }));
    expect(markReadMock).not.toHaveBeenCalled();

    // Authoritative non-silent Retry resolves cleanly.
    retryPrimaryReq.resolve({
      messages: [makeMsg("msg-fresh", "fresh", "Authoritative retry snapshot")],
      has_older: false,
    });
    await flush();
    expect(renderedTexts()).toEqual(["Authoritative retry snapshot"]);
    expect(markReadMock).toHaveBeenCalledTimes(1);
    expect(markReadMock).toHaveBeenLastCalledWith("conv-1", { position: "fresh" }, undefined);
  });

  it("resets timeline baseline and pagination cursor when silent refresh has no overlap with existing messages", async () => {
    const source = makeSource("space-a", "Space Alpha");
    let latestCalls = 0;
    const { provider, messagesMock } = makeProvider(source, {
      messages: async (_cid, opts) => {
        if (opts?.before === "pos-3") {
          return {
            messages: [
              makeMsg("msg-1", "pos-1", "Old page one"),
              makeMsg("msg-2", "pos-2", "Old page two"),
            ],
            has_older: false,
            older_cursor: "pos-1",
          };
        }
        if (opts?.before === "pos-50") {
          return {
            messages: [
              makeMsg("msg-48", "pos-48", "Middle message forty-eight"),
              makeMsg("msg-49", "pos-49", "Middle message forty-nine"),
            ],
            has_older: true,
            older_cursor: "pos-48",
          };
        }
        latestCalls += 1;
        if (latestCalls === 1) {
          return {
            messages: [
              makeMsg("msg-3", "pos-3", "Initial message three"),
              makeMsg("msg-4", "pos-4", "Initial message four"),
            ],
            has_older: true,
            older_cursor: "pos-3",
          };
        }
        // More than a full page arrived -> zero overlap with [msg-1..msg-4].
        return {
          messages: [
            makeMsg("msg-50", "pos-50", "Disjoint latest fifty"),
            makeMsg("msg-51", "pos-51", "Disjoint latest fifty-one"),
          ],
          has_older: true,
          older_cursor: "pos-50",
        };
      },
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" />);
    });
    await flush();

    // Load older page so timeline has msg-1..msg-4 and hasOlder becomes false.
    await act(async () => {
      loadEarlierBtn()!.click();
    });
    await flush();
    expect(renderedTexts()).toEqual([
      "Old page one",
      "Old page two",
      "Initial message three",
      "Initial message four",
    ]);
    expect(loadEarlierBtn()).toBeUndefined();

    // Disjoint silent refresh must NOT concatenate msg-1..msg-4 with msg-50..msg-51;
    // it must rebase onto fresh and restore Load earlier using pos-50.
    await act(async () => {
      emitHubEvent("messaging", { source: "space-a", conversations: ["conv-1"] });
    });
    await flush();

    expect(renderedTexts()).toEqual(["Disjoint latest fifty", "Disjoint latest fifty-one"]);
    expect(loadEarlierBtn()).toBeDefined();

    // Clicking Load earlier must fetch the middle segment before pos-50.
    await act(async () => {
      loadEarlierBtn()!.click();
    });
    await flush();

    expect(messagesMock).toHaveBeenLastCalledWith("conv-1", {
      before: "pos-50",
      limit: 40,
      account: undefined,
    });
    expect(renderedTexts()).toEqual([
      "Middle message forty-eight",
      "Middle message forty-nine",
      "Disjoint latest fifty",
      "Disjoint latest fifty-one",
    ]);
  });

  it("retries failed markRead on window focus without duplicate storms and cleans up listener on unmount", async () => {
    const source = makeSource("space-a", "Space Alpha");
    let attempts = 0;
    const { provider, markReadMock } = makeProvider(source, {
      messages: async () => ({
        messages: [makeMsg("msg-1", "pos-1", "Focus catch-up note")],
        has_older: false,
      }),
      markRead: async () => {
        attempts += 1;
        if (attempts === 1) throw new Error("transient markRead failure");
      },
    });

    await act(async () => {
      root.render(<MessagingThread provider={provider} conversationId="conv-1" account="acct-a" />);
    });
    await flush();
    expect(markReadMock).toHaveBeenCalledTimes(1);

    // Page stays visible; focusing the window retries the failed read report once.
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await flush();
    expect(markReadMock).toHaveBeenCalledTimes(2);
    expect(markReadMock).toHaveBeenLastCalledWith("conv-1", { position: "pos-1" }, "acct-a");

    // Repeated focus events must not trigger duplicate markRead storms.
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
      window.dispatchEvent(new Event("focus"));
    });
    await flush();
    expect(markReadMock).toHaveBeenCalledTimes(2);

    // Unmount cleanup removes the window focus listener.
    const prov2 = makeProvider(makeSource("space-b", "Space Beta"), {
      messages: async () => ({
        messages: [makeMsg("msg-2", "pos-2", "Unmount focus cleanup note")],
        has_older: false,
      }),
      markRead: async () => {
        throw new Error("always fail before unmount");
      },
    });
    await act(async () => {
      root.render(<MessagingThread provider={prov2.provider} conversationId="conv-2" />);
    });
    await flush();
    expect(prov2.markReadMock).toHaveBeenCalledTimes(1);

    act(() => root.unmount());
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await flush();
    expect(prov2.markReadMock).toHaveBeenCalledTimes(1);

    root = createRoot(host);
  });
});
