// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const hub = vi.hoisted(() => ({
  listeners: new Map<string, Set<(msg: Record<string, unknown>) => void>>(),
  state: { features: ["messaging"], loaded: true },
}));

vi.mock("./store", () => ({
  onHubEvent: (type: string, listener: (msg: Record<string, unknown>) => void) => {
    let set = hub.listeners.get(type);
    if (!set) {
      set = new Set();
      hub.listeners.set(type, set);
    }
    set.add(listener);
    return () => {
      set?.delete(listener);
    };
  },
  useStore: <T,>(selector: (s: { features: string[]; loaded: boolean }) => T): T => selector(hub.state),
}));

import {
  ApiError,
  clearTemporaryViewToken,
  setPairedToken,
  setTemporaryViewToken,
  setToken,
} from "./api";
import {
  messagingSourcesStore,
  resetSourceConversationsForTest,
  resolveMessagingCapabilities,
  SourceConversationsStore,
  sourceConversationsFor,
  useMessagingSources,
  type MessagingAccount,
  type MessagingConversation,
  type MessagingConversationPage,
  type MessagingSource,
  type MessagingSourceProvider,
  type MessagingStatus,
} from "./messaging-sources";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function emitHubEvent(type: string, msg: Record<string, unknown> = {}): void {
  for (const listener of [...(hub.listeners.get(type) ?? [])]) listener(msg);
}

const flush = async (rounds = 8) => {
  for (let i = 0; i < rounds; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const sampleSource = (id = "team_chat", name = "Team Chat"): MessagingSource => ({
  extension: "chat-ext",
  id,
  name,
  icon: "chat",
  capabilities: ["send", "read", "pinned", "accounts"],
});

const sampleConv = (id: string, name: string): MessagingConversation => ({
  id,
  name,
  kind: "direct",
  unread: 1,
  preview: `preview for ${name}`,
  updated_at: "2026-12-30T10:00:00Z",
});

interface RecordedFetch {
  url: string;
  auth: string | null;
}

let requests: RecordedFetch[] = [];
let host: HTMLDivElement;
let root: Root;

function stubFetch(handler: (req: RecordedFetch, index: number) => Promise<Response> | Response) {
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const headers = new Headers(init?.headers);
      const req: RecordedFetch = {
        url: String(input),
        auth: headers.get("Authorization"),
      };
      requests.push(req);
      return Promise.resolve(handler(req, requests.length - 1));
    }),
  );
}

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  requests = [];
  hub.listeners.clear();
  hub.state = { features: ["messaging"], loaded: true };
  clearTemporaryViewToken();
  setToken("");
  resetSourceConversationsForTest();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  localStorage.clear();
  sessionStorage.clear();
  hub.listeners.clear();
  clearTemporaryViewToken();
  setToken("");
  resetSourceConversationsForTest();
});

describe("messaging-sources credential isolation", () => {
  it("clears sourceStores and resets messagingSourcesStore on same-page account switch and reloads via useMessagingSources", async () => {
    const srcA = sampleSource("team_chat", "Workspace Alpha");
    const srcB = sampleSource("team_chat", "Workspace Beta");

    setToken("tok-alpha");
    stubFetch((req) => {
      if (req.url.endsWith("/api/v1/messaging")) {
        if (req.auth === "Bearer tok-alpha") return jsonResponse({ sources: [srcA] });
        if (req.auth === "Bearer tok-beta") return jsonResponse({ sources: [srcB] });
      }
      if (req.url.includes("/api/v1/messaging/team_chat/accounts")) {
        return jsonResponse({
          accounts: [{ id: req.auth === "Bearer tok-alpha" ? "acc-a" : "acc-b", name: "Primary", signed_in: true }],
          default: req.auth === "Bearer tok-alpha" ? "acc-a" : "acc-b",
        });
      }
      if (req.url.includes("/api/v1/messaging/team_chat/conversations")) {
        const rows = req.auth === "Bearer tok-alpha"
          ? [sampleConv("conv-a1", "Alpha Thread")]
          : [sampleConv("conv-b1", "Beta Thread")];
        return jsonResponse({ conversations: rows });
      }
      if (req.url.includes("/api/v1/messaging/team_chat/pinned")) {
        return jsonResponse({ conversations: [] });
      }
      if (req.url.includes("/api/v1/messaging/team_chat/status")) {
        return jsonResponse({ configured: true, connected: true, signed_in: true });
      }
      return jsonResponse({});
    });

    let renders = 0;
    function Probe() {
      renders += 1;
      const discovered = useMessagingSources(true);
      return createElement("div", { "data-testid": "sources" }, discovered.sources.map((s) => s.name).join(","));
    }

    await act(async () => {
      root.render(createElement(Probe));
    });
    await flush();

    expect(host.textContent).toBe("Workspace Alpha");
    expect(renders).toBeLessThan(15);

    const storeA = sourceConversationsFor(srcA);
    await storeA.refresh();
    expect(storeA.state.rows.map((r) => r.id)).toEqual(["conv-a1"]);

    // Switch credential in the same tab: old sourceStores and messagingSourcesStore must reset immediately,
    // and useMessagingSources must automatically re-fetch for the new owner.
    requests = [];
    const rendersBeforeSwitch = renders;
    await act(async () => {
      setToken("tok-beta");
    });

    // Old store instance was evicted and reset; sourceConversationsFor creates a fresh instance.
    expect(storeA.state.rows).toEqual([]);
    const storeB = sourceConversationsFor(srcB);
    expect(storeB).not.toBe(storeA);

    await flush();

    expect(requests.some((r) => r.url.endsWith("/api/v1/messaging") && r.auth === "Bearer tok-beta")).toBe(true);
    expect(host.textContent).toBe("Workspace Beta");
    expect(renders - rendersBeforeSwitch).toBeLessThan(15);

    await storeB.refresh();
    expect(storeB.state.rows.map((r) => r.id)).toEqual(["conv-b1"]);
  });

  it("clears stores on sign-out without issuing unauthenticated discovery fetches, then resumes on next sign-in", async () => {
    const srcA = sampleSource("team_chat", "Workspace Alpha");
    const srcB = sampleSource("alerts_feed", "Alerts Beta");

    setToken("tok-alpha");
    stubFetch((req) => {
      if (req.url.endsWith("/api/v1/messaging")) {
        if (req.auth === "Bearer tok-alpha") return jsonResponse({ sources: [srcA] });
        if (req.auth === "Bearer tok-beta") return jsonResponse({ sources: [srcB] });
      }
      return jsonResponse({ conversations: [], accounts: [], configured: true, connected: true, signed_in: true });
    });

    function Probe() {
      const discovered = useMessagingSources(true);
      return createElement("div", null, discovered.sources.map((s) => s.id).join(","));
    }

    await act(async () => {
      root.render(createElement(Probe));
    });
    await flush();

    expect(host.textContent).toBe("team_chat");
    const storeA = sourceConversationsFor(srcA);
    await storeA.refresh();

    // Sign out: must clear immediately and NOT issue an unauthenticated /api/v1/messaging call.
    requests = [];
    await act(async () => {
      setToken("");
    });
    await flush();

    expect(messagingSourcesStore.state.sources).toEqual([]);
    expect(messagingSourcesStore.state.loaded).toBe(false);
    expect(host.textContent).toBe("");
    expect(requests).toEqual([]);

    // Hub hello while signed out must also not trigger an unauthenticated request.
    await act(async () => {
      emitHubEvent("hello", {});
    });
    await flush();
    expect(requests).toEqual([]);

    // Sign back in with another account: must automatically fetch for the new credential.
    await act(async () => {
      setToken("tok-beta");
    });
    await flush();

    expect(requests.some((r) => r.url.endsWith("/api/v1/messaging") && r.auth === "Bearer tok-beta")).toBe(true);
    expect(host.textContent).toBe("alerts_feed");
    expect(sourceConversationsFor(srcA)).not.toBe(storeA);
  });

  it("clears and reloads on cross-tab storage account switch and stays silent on cross-tab sign-out", async () => {
    const srcA = sampleSource("team_chat", "Tab Alpha");
    const srcB = sampleSource("team_chat", "Tab Beta");

    setToken("tok-alpha");
    stubFetch((req) => {
      if (req.url.endsWith("/api/v1/messaging")) {
        if (req.auth === "Bearer tok-alpha") return jsonResponse({ sources: [srcA] });
        if (req.auth === "Bearer tok-beta") return jsonResponse({ sources: [srcB] });
      }
      return jsonResponse({ conversations: [sampleConv("c1", "Row")], accounts: [], configured: true, connected: true, signed_in: true });
    });

    function Probe() {
      const discovered = useMessagingSources(true);
      return createElement("div", null, discovered.sources.map((s) => s.name).join(","));
    }

    await act(async () => {
      root.render(createElement(Probe));
    });
    await flush();
    expect(host.textContent).toBe("Tab Alpha");
    const storeA = sourceConversationsFor(srcA);
    await storeA.refresh();

    // Simulate another tab replacing persona.token in localStorage and firing a StorageEvent.
    requests = [];
    localStorage.setItem("persona.token", "tok-beta");
    await act(async () => {
      window.dispatchEvent(new StorageEvent("storage", {
        key: "persona.token",
        oldValue: "tok-alpha",
        newValue: "tok-beta",
      }));
    });
    await flush();

    expect(host.textContent).toBe("Tab Beta");
    expect(requests.some((r) => r.url.endsWith("/api/v1/messaging") && r.auth === "Bearer tok-beta")).toBe(true);
    expect(sourceConversationsFor(srcB)).not.toBe(storeA);

    // Simulate another tab signing out by clearing persisted auth storage and firing a StorageEvent.
    requests = [];
    localStorage.clear();
    await act(async () => {
      window.dispatchEvent(new StorageEvent("storage", {
        key: "persona.token",
        oldValue: "tok-beta",
        newValue: null,
      }));
    });
    await flush();

    expect(host.textContent).toBe("");
    expect(messagingSourcesStore.state.sources).toEqual([]);
    expect(requests).toEqual([]);
  });

  it("isolates temporary read-only preview entry/exit and same-token forced re-pairing", async () => {
    const srcPreview = sampleSource("preview_chat", "Preview Feed");
    const srcFirst = sampleSource("team_chat", "Pairing One");
    const srcSecond = sampleSource("team_chat", "Pairing Two");
    let pairingCalls = 0;

    stubFetch((req) => {
      if (req.url.endsWith("/api/v1/messaging")) {
        if (req.auth === "Bearer jv_preview_alpha") return jsonResponse({ sources: [srcPreview] });
        if (req.auth === "Bearer tok-same") {
          pairingCalls += 1;
          return jsonResponse({ sources: [pairingCalls === 1 ? srcFirst : srcSecond] });
        }
      }
      return jsonResponse({ conversations: [], accounts: [], configured: true, connected: true, signed_in: true });
    });

    setTemporaryViewToken("jv_preview_alpha");

    function Probe() {
      const discovered = useMessagingSources(true);
      return createElement("div", null, discovered.sources.map((s) => s.name).join(","));
    }

    await act(async () => {
      root.render(createElement(Probe));
    });
    await flush();

    expect(host.textContent).toBe("Preview Feed");
    const previewStore = sourceConversationsFor(srcPreview);

    // Exit temporary preview: clears stores and does not issue unauthenticated requests.
    requests = [];
    await act(async () => {
      clearTemporaryViewToken();
    });
    await flush();

    expect(host.textContent).toBe("");
    expect(messagingSourcesStore.state.sources).toEqual([]);
    expect(requests).toEqual([]);
    expect(sourceConversationsFor(srcPreview)).not.toBe(previewStore);

    // Pair with a regular token.
    await act(async () => {
      setPairedToken("tok-same", "id-1");
    });
    await flush();
    expect(host.textContent).toBe("Pairing One");
    const firstStore = sourceConversationsFor(srcFirst);

    // No-op setToken with identical token must not wipe loaded state.
    requests = [];
    await act(async () => {
      setToken("tok-same", "id-1");
    });
    await flush();
    expect(host.textContent).toBe("Pairing One");
    expect(requests).toEqual([]);
    expect(sourceConversationsFor(srcFirst)).toBe(firstStore);

    // Forced re-pairing with the exact same token MUST reset stores and re-fetch.
    requests = [];
    await act(async () => {
      setPairedToken("tok-same", "id-2");
    });
    await flush();

    expect(requests.some((r) => r.url.endsWith("/api/v1/messaging") && r.auth === "Bearer tok-same")).toBe(true);
    expect(host.textContent).toBe("Pairing Two");
    expect(sourceConversationsFor(srcSecond)).not.toBe(firstStore);
  });

  it("drops late MessagingSourcesStore.refresh success/error from old owner and protects new inflight handle in finally", async () => {
    const srcA = sampleSource("old_chat", "Old Source");
    const srcB = sampleSource("new_chat", "New Source");
    const reqA = deferred<Response>();
    const reqB = deferred<Response>();
    let callsForB = 0;

    setToken("tok-alpha");
    stubFetch((req) => {
      if (req.auth === "Bearer tok-alpha") return reqA.promise;
      if (req.auth === "Bearer tok-beta") {
        callsForB += 1;
        return reqB.promise;
      }
      return jsonResponse({ sources: [] });
    });

    const pA = messagingSourcesStore.refresh();
    expect(messagingSourcesStore.state.loading).toBe(true);

    // Switch to Account B and immediately kick off Account B's refresh while A is still in flight.
    setToken("tok-beta");
    expect(messagingSourcesStore.state.loading).toBe(false);
    const pB = messagingSourcesStore.refresh();
    expect(pB).not.toBe(pA);
    expect(callsForB).toBe(1);
    expect(messagingSourcesStore.state.loading).toBe(true);

    // Late Account A response arrives while Account B is still pending:
    // 1. Must NOT write Account A's sources into state.
    // 2. Its finally block must NOT clear Account B's inflight handle.
    reqA.resolve(jsonResponse({ sources: [srcA] }));
    await pA;

    expect(messagingSourcesStore.state.sources).toEqual([]);
    expect(messagingSourcesStore.state.loaded).toBe(false);
    expect(messagingSourcesStore.state.loading).toBe(true);

    // Because Account A's finally preserved Account B's inflight promise, a second refresh() joins pB without a duplicate fetch.
    const pB2 = messagingSourcesStore.refresh();
    expect(pB2).toBe(pB);
    expect(callsForB).toBe(1);

    // Account B completes cleanly.
    reqB.resolve(jsonResponse({ sources: [srcB] }));
    await pB;
    expect(messagingSourcesStore.state.sources).toEqual([srcB]);
    expect(messagingSourcesStore.state.loaded).toBe(true);
    expect(messagingSourcesStore.state.loading).toBe(false);

    // Now test late error rejection from Account B after switching to Account C: must not stamp error or loaded=true.
    const reqBErr = deferred<Response>();
    stubFetch(() => reqBErr.promise);
    const pBErr = messagingSourcesStore.refresh();
    setToken("tok-gamma");
    reqBErr.reject(new ApiError(500, "old backend failure", {}));
    await pBErr;

    expect(messagingSourcesStore.state.error).toBeUndefined();
    expect(messagingSourcesStore.state.loaded).toBe(false);
    expect(messagingSourcesStore.state.sources).toEqual([]);
  });

  it("drops late SourceConversationsStore.refresh responses/errors across credential switches and preserves new inflight lock", async () => {
    const src = sampleSource("team_chat", "Team Chat");
    const caps = resolveMessagingCapabilities(src);

    let activePhase: "alpha" | "beta" = "alpha";
    const alphaAccounts = deferred<{ accounts: MessagingAccount[]; default?: string }>();
    const betaAccounts = deferred<{ accounts: MessagingAccount[]; default?: string }>();
    const betaConvs = deferred<MessagingConversationPage>();
    const calls = { alphaConvs: 0, betaAccounts: 0, betaConvs: 0 };

    const provider: MessagingSourceProvider = {
      source: src,
      capabilities: caps,
      accounts: () => {
        if (activePhase === "alpha") return alphaAccounts.promise;
        calls.betaAccounts += 1;
        return betaAccounts.promise;
      },
      conversations: () => {
        if (activePhase === "alpha") {
          calls.alphaConvs += 1;
          return Promise.resolve({ conversations: [sampleConv("leaked-a", "Leaked Alpha")] });
        }
        calls.betaConvs += 1;
        return betaConvs.promise;
      },
      pinned: () => Promise.resolve({ conversations: [sampleConv("pin-b", "Pinned Beta")] }),
      messages: () => Promise.resolve({ messages: [], has_older: false }),
      status: (): Promise<MessagingStatus> => Promise.resolve({ configured: true, connected: true, signed_in: true }),
      mediaUrl: (p) => p,
    };

    setToken("tok-alpha");
    const store = new SourceConversationsStore(provider);
    const pA = store.refresh();
    expect(store.state.loading).toBe(true);

    // Switch to Account B and start refresh on the same store instance while Account A's accounts() is still pending.
    setToken("tok-beta");
    activePhase = "beta";
    const pB = store.refresh();
    expect(calls.betaAccounts).toBe(1);
    expect(store.state.loading).toBe(true);

    // Resolve Account A's accounts() late:
    // 1. Must stop immediately without even calling conversations() for Account A.
    // 2. Must NOT clear Account B's inflight lock in finally.
    alphaAccounts.resolve({ accounts: [{ id: "acc-alpha", name: "Alpha", signed_in: true }], default: "acc-alpha" });
    await pA;

    expect(calls.alphaConvs).toBe(0);
    expect(store.state.accounts).toEqual([]);
    expect(store.state.rows).toEqual([]);
    expect(store.state.loading).toBe(true);

    // Calling refresh() again while Account B is still in flight must NOT start a duplicate concurrent beta fetch.
    await store.refresh();
    expect(calls.betaAccounts).toBe(1);

    // Complete Account B's refresh (note: the queued refresh from above will also settle once resolved).
    betaAccounts.resolve({ accounts: [{ id: "acc-beta", name: "Beta", signed_in: true }], default: "acc-beta" });
    betaConvs.resolve({ conversations: [sampleConv("conv-b1", "Beta Room")] });
    await pB;

    expect(store.state.rows.map((r) => r.id)).toEqual(["conv-b1"]);
    expect(store.state.pinned.map((r) => r.id)).toEqual(["pin-b"]);
    expect(store.state.accounts.map((a) => a.id)).toEqual(["acc-beta"]);
    expect(store.state.loading).toBe(false);

    // Verify late rejection from Account B after switching to Account C does not stamp problem or loaded=true.
    const lateErr = deferred<MessagingConversationPage>();
    const errProvider: MessagingSourceProvider = {
      source: { ...src, capabilities: ["send", "read"] },
      capabilities: resolveMessagingCapabilities({ capabilities: ["send", "read"] }),
      conversations: () => lateErr.promise,
      messages: () => Promise.resolve({ messages: [], has_older: false }),
      status: () => Promise.resolve({ configured: true, connected: true, signed_in: true }),
      mediaUrl: (p) => p,
    };
    const errStore = new SourceConversationsStore(errProvider);
    const pErr = errStore.refresh();
    setToken("tok-gamma");
    lateErr.reject(new ApiError(500, "stale error", {}));
    await pErr;

    expect(errStore.state.problem).toBeUndefined();
    expect(errStore.state.loaded).toBe(false);
    expect(errStore.state.loading).toBe(false);
  });

  it("drops late SourceConversationsStore.more pagination results/errors and preserves new inflight lock after credential change", async () => {
    const src: MessagingSource = {
      extension: "chat-ext",
      id: "paged_chat",
      name: "Paged Chat",
      icon: "chat",
      capabilities: ["send", "read"],
    };
    const caps = resolveMessagingCapabilities(src);

    let mode: "alpha-p1" | "alpha-p2" | "beta-p1" = "alpha-p1";
    const alphaPage2 = deferred<MessagingConversationPage>();
    const betaPage1 = deferred<MessagingConversationPage>();
    let betaRefreshCalls = 0;

    const provider: MessagingSourceProvider = {
      source: src,
      capabilities: caps,
      conversations: () => {
        if (mode === "alpha-p1") {
          return Promise.resolve({
            conversations: [sampleConv("a1", "Alpha One")],
            next_cursor: "cur-alpha-2",
          });
        }
        if (mode === "alpha-p2") return alphaPage2.promise;
        betaRefreshCalls += 1;
        return betaPage1.promise;
      },
      messages: () => Promise.resolve({ messages: [], has_older: false }),
      status: () => Promise.resolve({ configured: true, connected: true, signed_in: true }),
      mediaUrl: (p) => p,
    };

    setToken("tok-alpha");
    const store = new SourceConversationsStore(provider);
    await store.refresh();
    expect(store.state.rows.map((r) => r.id)).toEqual(["a1"]);
    expect(store.state.cursor).toBe("cur-alpha-2");

    // Start Account A pagination, then switch to Account B and start Account B refresh.
    mode = "alpha-p2";
    const pMoreA = store.more();
    expect(store.state.loadingMore).toBe(true);

    setToken("tok-beta");
    mode = "beta-p1";
    const pRefreshB = store.refresh();
    expect(betaRefreshCalls).toBe(1);
    expect(store.state.loading).toBe(true);

    // Account A's page 2 resolves late: must NOT append Account A's rows or clear Account B's inflight lock.
    alphaPage2.resolve({
      conversations: [sampleConv("a2", "Alpha Two Leaked")],
      next_cursor: "cur-alpha-3",
    });
    await pMoreA;

    expect(store.state.rows).toEqual([]);
    expect(store.state.cursor).toBeUndefined();
    expect(store.state.loading).toBe(true);

    // Duplicate refresh while Account B is still in flight must coalesce rather than issuing a second concurrent call.
    await store.refresh();
    expect(betaRefreshCalls).toBe(1);

    betaPage1.resolve({ conversations: [sampleConv("b1", "Beta One")] });
    await pRefreshB;

    expect(store.state.rows.map((r) => r.id)).toEqual(["b1"]);
    expect(store.state.loading).toBe(false);
    expect(store.state.loadingMore).toBe(false);

    // Verify late more() success on a standalone store after credential switch WITHOUT a new refresh() still drops stale rows.
    setToken("tok-alpha");
    const lateMoreSuccess = deferred<MessagingConversationPage>();
    const standaloneMoreStore = new SourceConversationsStore({
      ...provider,
      conversations: (opts) => (opts?.cursor ? lateMoreSuccess.promise : Promise.resolve({
        conversations: [sampleConv("a1", "Alpha One")],
        next_cursor: "cur-standalone",
      })),
    });
    await standaloneMoreStore.refresh();
    const pStandaloneMore = standaloneMoreStore.more();
    setToken("tok-beta");
    lateMoreSuccess.resolve({
      conversations: [sampleConv("a2-leaked", "Leaked Page Two")],
      next_cursor: "cur-leaked",
    });
    await pStandaloneMore;
    expect(standaloneMoreStore.state.rows).toEqual([]);
    expect(standaloneMoreStore.state.cursor).toBeUndefined();
    expect(standaloneMoreStore.state.loadingMore).toBe(false);

    // Verify late more() error rejection after credential switch does not stamp moreProblem.
    setToken("tok-alpha");
    mode = "alpha-p1";
    const lateMoreErr = deferred<MessagingConversationPage>();
    const errStore2 = new SourceConversationsStore({
      ...provider,
      conversations: (opts) => (opts?.cursor ? lateMoreErr.promise : Promise.resolve({
        conversations: [sampleConv("a1", "Alpha One")],
        next_cursor: "cur-err",
      })),
    });
    await errStore2.refresh();
    const pMoreErr = errStore2.more();
    setToken("tok-gamma");
    lateMoreErr.reject(new ApiError(502, "stale pagination error", {}));
    await pMoreErr;

    expect(errStore2.state.moreProblem).toBeUndefined();
    expect(errStore2.state.loadingMore).toBe(false);
    expect(errStore2.state.rows).toEqual([]);
  });

  it("drops late 404 discovery response and halts mid-flight pinned/status steps after credential change", async () => {
    // Late 404 from Account A after switching to Account B must not mark Account B as loaded.
    const late404 = deferred<Response>();
    setToken("tok-alpha");
    stubFetch(() => late404.promise);
    const p404 = messagingSourcesStore.refresh();
    setToken("tok-beta");
    late404.resolve(jsonResponse({ error: "not found" }, 404));
    await p404;

    expect(messagingSourcesStore.state.loaded).toBe(false);
    expect(messagingSourcesStore.state.error).toBeUndefined();
    expect(messagingSourcesStore.state.sources).toEqual([]);

    // Mid-flight credential switch during SourceConversationsStore.conversations() must skip pinned()/status() and commit nothing.
    const src = sampleSource("team_chat", "Team Chat");
    const convGate = deferred<MessagingConversationPage>();
    let pinnedCalls = 0;
    let statusCalls = 0;
    const provider: MessagingSourceProvider = {
      source: { ...src, capabilities: ["send", "read", "pinned"] },
      capabilities: resolveMessagingCapabilities({ capabilities: ["send", "read", "pinned"] }),
      conversations: () => convGate.promise,
      messages: () => Promise.resolve({ messages: [], has_older: false }),
      pinned: () => {
        pinnedCalls += 1;
        return Promise.resolve({ conversations: [sampleConv("p1", "Pinned")] });
      },
      status: () => {
        statusCalls += 1;
        return Promise.resolve({ configured: true, connected: true, signed_in: true });
      },
      mediaUrl: (p) => p,
    };

    const store = new SourceConversationsStore(provider);
    const pConv = store.refresh();
    setToken("tok-gamma");
    convGate.resolve({ conversations: [sampleConv("stale-c1", "Stale Row")] });
    await pConv;

    expect(pinnedCalls).toBe(0);
    expect(statusCalls).toBe(0);
    expect(store.state.rows).toEqual([]);
    expect(store.state.loaded).toBe(false);
    expect(store.state.loading).toBe(false);
  });
});
