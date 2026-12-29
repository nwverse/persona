// @vitest-environment jsdom
// Several managers (docs/assistant/managers.md "Clients"): an inbox item's chat is its manager's Lark. Every request its view
// makes names that manager where it is made (no page-wide pin), so one still going out after the next item opened (the
// read report flushed as the chat closes) keeps its own; a chat of the default's names none.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setPairedToken, setToken } from "../../lib/api";
import type { LarkMessage } from "../../lib/inbox";
import { draftKey, loadDraft, saveDraft } from "../../lib/lark-chat";
import { chosenManager, ItemManager, managerHeaderFor, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { resetSignedURLCache } from "../../lib/url-sign";
import { mockUrlSignResponse } from "../../test/url-sign-fixture";
import { LarkThread } from "./LarkThread";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const msg = (id: string): LarkMessage => ({
  id, position: id.replace(/\D/g, ""), sender_name: "示例同事", created_at: "2026-11-01T09:00:00Z", text: `消息 ${id}`,
});

let host: HTMLDivElement;
let root: Root;
const calls: { url: string; header: string | null; auth: string | null; method: string }[] = [];
const flush = async (n = 8) => {
  for (let i = 0; i < n; i++) await act(async () => { await Promise.resolve(); });
};

/** Every watched message is half in view at once: the list reports it seen. */
class SeenObserver {
  constructor(private cb: IntersectionObserverCallback) {}
  observe(el: Element) {
    const entry = { target: el, isIntersecting: true, intersectionRatio: 1, rootBounds: null, intersectionRect: { height: 0 } };
    this.cb([entry as unknown as IntersectionObserverEntry], this as unknown as IntersectionObserver);
  }
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}

beforeEach(() => {
  resetSignedURLCache();
  calls.length = 0;
  resetManagerChoice();
  setRosterDefault("assistant");
  vi.stubGlobal("IntersectionObserver", SeenObserver);
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("CSS", { escape: (v: string) => v }); // jsdom has none
  Element.prototype.scrollIntoView = vi.fn();
  localStorage.clear();
  setToken("tok-test");
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    if (url.endsWith("/auth/url-sign")) {
      return { ok: true, status: 200, text: async () => JSON.stringify(mockUrlSignResponse(init)), headers: new Headers() };
    }
    const reqHeaders = new Headers(init?.headers);
    const auth = reqHeaders.get("Authorization");
    calls.push({ url, header: reqHeaders.get("X-Persona-Manager"), auth, method: init?.method ?? "GET" });
    let body: unknown = { error: "not found" };
    let status = 404;
    if (url.includes("/conversations/faces/messages")) {
      const account = new URL(url, "http://hub").searchParams.get("ol_account");
      body = { messages: [{ ...msg("m1"), sender_id: "person", sender_avatar: "/agent/v1/media/old-person", sender_avatar_url: `/api/v1/avatars/lark/c2VuZGVy?lark_account=${account}`,
        parts: [{ kind: "image", url: "/api/v1/lark/media/attachment" }] }] };
      status = 200;
    } else if (url.includes("/lark/users/person")) {
      const account = new URL(url, "http://hub").searchParams.get("ol_account");
      body = { displayName: "Example person", avatarUrl: "/agent/v1/media/old-profile", avatar_url: `/api/v1/avatars/lark/cHJvZmlsZQ?lark_account=${account}` };
      status = 200;
    } else if (/\/conversations\/f3\/messages\?/.test(url)) {
      // two pictures: the viewer pages through both
      const pic = (id: string, key: string): LarkMessage => ({ ...msg(id), text: "", parts: [{ kind: "image", url: `/api/v1/lark/media/${key}` }] });
      body = { messages: [pic("p1", "k1"), pic("p2", "k2")], read_cursor: "0" };
      status = 200;
    } else if ((init?.method ?? "GET") === "POST" && (/\/messages\/[^/]+\/replies/.test(url) || /\/conversations\/f[12]\/messages/.test(url))) {
      body = { message_id: "m99" };
      status = 200;
    } else if (/\/conversations\/f[12]\/messages\?/.test(url)) {
      if (auth === "Bearer jd_secret_token_alpha_9911") {
        body = { messages: [{ ...msg("m1"), text: "Account A secret msg m1" }, { ...msg("m2"), text: "Account A secret msg m2" }], read_cursor: "0" };
      } else if (auth === "Bearer jd_secret_token_beta_2288") {
        body = { messages: [{ ...msg("m1"), text: "Account B private msg m1" }, { ...msg("m2"), text: "Account B private msg m2" }], read_cursor: "0" };
      } else {
        body = { messages: [msg("m1"), msg("m2")], read_cursor: "0" };
      }
      status = 200;
    } else if (url.endsWith("/assistant/conversations")) {
      body = { session: { machine_id: "mac", session_id: "s-sum" } };
      status = 200;
    } else if (url.includes("/read-states")) {
      body = { states: [] };
      status = 200;
    } else if (url.includes("/read")) {
      body = {};
      status = 200;
    }
    return { ok: status < 400, status, text: async () => JSON.stringify(body), headers: new Headers() };
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetSignedURLCache();
  vi.unstubAllGlobals();
});

const lark = (feed: string) => calls.filter((c) => c.url.includes(`/lark/conversations/${feed}/`));
const named = (url: string) => new URL(url, "http://hub").searchParams.get("manager");

describe("an inbox item's chat of another manager", () => {
  it("uses the item's own manager and account for the sender and profile, including same-named people on another manager", async () => {
    const expectFace = (value: string, size: number, manager: string, account: number) => {
      const img = document.querySelector<HTMLImageElement>(`img[src*="/avatars/lark/${value}"]`);
      expect(img).not.toBeNull();
      const url = new URL(img!.src);
      expect([url.searchParams.get("lark_account"), url.searchParams.get("size"), url.searchParams.get("manager")]).toEqual([String(account), String(size), manager]);
      return img!;
    };
    for (const [manager, account] of [["first-copy", 7], ["second-copy", 7], ["second-copy", 8]] as const) {
      act(() => root.render(<LarkThread chat={{ feed: "faces", title: "Chat", account, manager }} />));
      await flush();
      expect(document.querySelector("[role=dialog]")).toBeNull();
      const sender = expectFace("c2VuZGVy", 32, manager, account);
      expect(host.querySelector("img[src*='/lark/media/attachment']")).not.toBeNull();
      act(() => sender.closest("button")!.click());
      await flush();
      expectFace("cHJvZmlsZQ", 56, manager, account);
    }
  });

  it("names the item's manager on its reads, and on the read report it flushes as the next item opens", async () => {
    // item B (m-2's chat f1, opened at its first unread) open and read, then item C (the default's chat f2) in its
    // place, as InboxDetail does
    act(() => root.render(<ItemManager.Provider value="m-2"><div key="b"><LarkThread chat={{ feed: "f1", title: "B", focus: "1" }} /></div></ItemManager.Provider>));
    await flush();
    act(() => void document.dispatchEvent(new Event("visibilitychange"))); // in front: what is in view counts as seen
    expect(lark("f1").length).toBeGreaterThan(0);
    act(() => root.render(<ItemManager.Provider value={undefined}><div key="c"><LarkThread chat={{ feed: "f2", title: "C" }} /></div></ItemManager.Provider>));
    await flush();

    // the report flushed as B's chat closed, after C's view took its place
    await vi.waitFor(() => expect(lark("f1").some((c) => c.method === "POST" && /\/f1\/read(\?|$)/.test(c.url))).toBe(true));
    const b = lark("f1");
    expect(b.map((c) => named(c.url) ?? c.header)).toEqual(b.map(() => "m-2"));
    const c = lark("f2");
    expect(c.length).toBeGreaterThan(0);
    expect(c.map((x) => named(x.url) ?? x.header)).toEqual(c.map(() => null));
  });

  it("asks the chat's manager's Persona when the chat itself names none (a direct chat opened from a profile in it)", async () => {
    act(() => root.render(<ItemManager.Provider value="m-1"><LarkThread chat={{ feed: "f1", title: "Direct" }} /></ItemManager.Provider>));
    await flush();
    const ask = [...host.querySelectorAll("button")].find((b) => b.title === "让 Persona 总结")!;
    await act(async () => ask.click());
    await vi.waitFor(() => expect(calls.some((c) => c.url.endsWith("/assistant/conversations"))).toBe(true));
    expect(calls.find((c) => c.url.endsWith("/assistant/conversations"))!.header).toBe("m-1");
    // the summary opens as itself: the current assistant stays
    expect(chosenManager()).toBeNull();
    // the conversation's own requests go there too
    expect(managerHeaderFor("/assistant/conversations/s-sum/feed")).toBe("m-1");
  });

  it("pages through another manager's chat's pictures from the one opened", async () => {
    act(() => root.render(<ItemManager.Provider value="m-1"><LarkThread chat={{ feed: "f3", title: "Pictures" }} /></ItemManager.Provider>));
    await flush();
    const pictures = [...host.querySelectorAll<HTMLButtonElement>('button[aria-label="查看图片"]')];
    expect(pictures).toHaveLength(2);
    act(() => pictures[1].click());
    // found in the gallery (its address names the manager as the gallery's do): 2 of 2, not a gallery of one
    expect(document.body.textContent).toContain("2 / 2");
  });

  it("a chat ref's own manager wins over the view's", async () => {
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "B", manager: "m-1" }} />));
    await flush();
    const b = lark("f1");
    expect(b.length).toBeGreaterThan(0);
    expect(b.every((c) => named(c.url) === "m-1")).toBe(true);
  });

  const typeInto = (el: HTMLTextAreaElement, value: string) => {
    const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    set.call(el, value);
    el.setSelectionRange(value.length, value.length);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  };
  const composerBox = () => host.querySelector<HTMLTextAreaElement>("textarea")!;
  const replyButtons = () => [...host.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.title === "回复");
  const clearQuoteButton = () => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.title === "取消引用");
  const sendButton = () => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "发送")!;

  it("isolates drafts and quotes per manager on the same feed and keeps each scope intact across switches and sends", async () => {
    // Manager A writes a draft and quotes m1 on feed f1.
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Chat", manager: "mgr-a" }} />));
    await flush();
    await act(async () => replyButtons()[0]!.click());
    expect(clearQuoteButton()).toBeDefined();
    await act(async () => typeInto(composerBox(), "Secret draft for manager A"));

    // Switch to Manager B on the exact same feed f1: must not see A's text or quote, nor overwrite B with A's draft.
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Chat", manager: "mgr-b" }} />));
    await flush();
    expect(composerBox().value).toBe("");
    expect(clearQuoteButton()).toBeUndefined();

    // Manager B writes its own draft and quotes m2, then sends to clear ONLY B's draft.
    await act(async () => replyButtons()[1]!.click());
    expect(clearQuoteButton()).toBeDefined();
    await act(async () => typeInto(composerBox(), "Draft for manager B"));

    // Switch back to A before B sends: A's draft and quote are restored untouched.
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Chat", manager: "mgr-a" }} />));
    await flush();
    expect(composerBox().value).toBe("Secret draft for manager A");
    expect(clearQuoteButton()).toBeDefined();
    expect(host.textContent).toContain("消息 m1");

    // Switch to B, verify B's draft and quote are restored, then send B's message to clear B's draft.
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Chat", manager: "mgr-b" }} />));
    await flush();
    expect(composerBox().value).toBe("Draft for manager B");
    expect(clearQuoteButton()).toBeDefined();
    await act(async () => sendButton().click());
    await flush();
    expect(composerBox().value).toBe("");
    expect(localStorage.getItem(draftKey("f1", undefined, "mgr-b"))).toBeNull();

    // Switching back to A proves clearing B did not clear A.
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Chat", manager: "mgr-a" }} />));
    await flush();
    expect(composerBox().value).toBe("Secret draft for manager A");
    expect(clearQuoteButton()).toBeDefined();

    // Sending A clears A's draft cleanly.
    await act(async () => sendButton().click());
    await flush();
    expect(composerBox().value).toBe("");
    expect(localStorage.getItem(draftKey("f1", undefined, "mgr-a"))).toBeNull();
  });

  it("shares the default manager draft scope between implicit undefined and explicit default manager", async () => {
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Default" }} />));
    await flush();
    await act(async () => typeInto(composerBox(), "Default assistant draft"));

    // Re-open the same chat with explicit default manager id ("assistant") and verify persistence.
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Default", manager: "assistant" }} />));
    await flush();
    expect(composerBox().value).toBe("Default assistant draft");
    expect(draftKey("f1", undefined, undefined)).toBe(draftKey("f1", undefined, "assistant"));

    // Another manager still cannot read the default manager's draft.
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Other", manager: "mgr-other" }} />));
    await flush();
    expect(composerBox().value).toBe("");

    // Switching manager via ItemManager.Provider (when chat.manager is omitted) also isolates drafts.
    act(() => root.render(<ItemManager.Provider value="mgr-ctx-1"><LarkThread chat={{ feed: "f1", title: "Ctx1" }} /></ItemManager.Provider>));
    await flush();
    expect(composerBox().value).toBe("");
    await act(async () => typeInto(composerBox(), "Context manager 1 draft"));
    act(() => root.render(<ItemManager.Provider value="mgr-ctx-2"><LarkThread chat={{ feed: "f1", title: "Ctx2" }} /></ItemManager.Provider>));
    await flush();
    expect(composerBox().value).toBe("");
    act(() => root.render(<ItemManager.Provider value="mgr-ctx-1"><LarkThread chat={{ feed: "f1", title: "Ctx1" }} /></ItemManager.Provider>));
    await flush();
    expect(composerBox().value).toBe("Context manager 1 draft");
  });

  it("isolates drafts and quotes across credential switches and sign-out re-pairs without leaking raw tokens in storage keys", async () => {
    const tokenA = "jd_secret_token_alpha_9911";
    const tokenB = "jd_secret_token_beta_2288";
    setToken(tokenA);

    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Chat", manager: "mgr-a" }} />));
    await flush();
    await act(async () => replyButtons()[0]!.click());
    await act(async () => typeInto(composerBox(), "Account A confidential draft"));
    // Unmount flushes A's draft under A's credential scope.
    act(() => root.unmount());
    const keyA = draftKey("f1", undefined, "mgr-a");
    expect(localStorage.getItem(keyA)).not.toBeNull();

    // No localStorage key may ever contain raw token material.
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i) ?? "";
      expect(k).not.toContain(tokenA);
      expect(k).not.toContain(tokenB);
    }

    // Re-mounting under the same account restores A's draft, quote, and messages.
    root = createRoot(host);
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Chat", manager: "mgr-a" }} />));
    await flush();
    expect(composerBox().value).toBe("Account A confidential draft");
    expect(clearQuoteButton()).toBeDefined();
    expect(host.textContent).toContain("Account A secret msg m1");

    // Live credential switch to Account B while mounted must discard A's message state, refetch under B, and isolate drafts/quotes.
    calls.length = 0;
    await act(async () => { setToken(tokenB); });
    await flush();
    expect(composerBox().value).toBe("");
    expect(clearQuoteButton()).toBeUndefined();
    expect(host.textContent).not.toContain("Account A secret msg m1");
    expect(host.textContent).toContain("Account B private msg m1");
    expect(calls.some((c) => c.method === "GET" && c.url.includes("/conversations/f1/messages") && c.auth === `Bearer ${tokenB}`)).toBe(true);
    expect(draftKey("f1", undefined, "mgr-a")).not.toBe(keyA);
    // Direct read of A's stale key under Account B must fail closed, and stale writes must not overwrite A or leak to B.
    expect(loadDraft(keyA)).toEqual({ text: "" });
    const rawKeyABefore = localStorage.getItem(keyA);
    saveDraft(keyA, { text: "stale-overwrite-attempt" });
    expect(localStorage.getItem(keyA)).toBe(rawKeyABefore);
    expect(composerBox().value).toBe("");

    // Writing under Account B keeps keys free of raw token material.
    await act(async () => typeInto(composerBox(), "Account B draft"));
    act(() => root.unmount());
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i) ?? "";
      expect(k).not.toContain(tokenA);
      expect(k).not.toContain(tokenB);
    }

    // Sign out and re-pair (even with the same token B) starts a fresh credential epoch and does not resurrect prior drafts.
    setToken("");
    setPairedToken(tokenB);
    root = createRoot(host);
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Chat", manager: "mgr-a" }} />));
    await flush();
    expect(composerBox().value).toBe("");
    expect(clearQuoteButton()).toBeUndefined();
  });

  it("encodes multi-segment draft keys without delimiter collisions and handles empty credentials safely", () => {
    setToken("tok-collision-check");
    expect(draftKey("b:c", 0, "a")).not.toBe(draftKey("c", 0, "a:b"));
    expect(draftKey("0:c", 0, "a")).not.toBe(draftKey("c", 0, "a:0"));
    expect(draftKey("f1", 2, "mgr-a")).not.toBe(draftKey("f1", 0, "mgr-a"));
    expect(draftKey("f1", 0, "mgr-a")).not.toBe(draftKey("f1", 0, "mgr-b"));

    // Empty/anonymous credential still works cleanly and stays isolated from signed-in credentials.
    const signedInKey = draftKey("f1", 0, "mgr-a");
    saveDraft(signedInKey, { text: "signed-in" });
    setToken("");
    const anonKey = draftKey("f1", 0, "mgr-a");
    expect(anonKey).not.toBe(signedInKey);
    expect(loadDraft(signedInKey)).toEqual({ text: "" });
    saveDraft(anonKey, { text: "anon-draft" });
    expect(loadDraft(anonKey)).toEqual({ text: "anon-draft", mentions: undefined, replyTo: undefined });
  });

  it("does not resurrect prior drafts or quotes on same-token re-pair when persona.credentialEpoch fails to persist", async () => {
    const tokenSame = "jd_same_token_epoch_fail_777";
    setToken(tokenSame);

    // 1) Live same-token re-pair while mounted with a persisted draft + quote and credentialEpoch write failing.
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Chat", manager: "mgr-a" }} />));
    await flush();
    await act(async () => replyButtons()[0]!.click());
    await act(async () => typeInto(composerBox(), "Confidential draft before failed-epoch re-pair"));
    const oldKey = draftKey("f1", undefined, "mgr-a");
    saveDraft(oldKey, { text: "Confidential draft before failed-epoch re-pair", replyTo: { id: "m1", text: "消息 m1" } });
    expect(localStorage.getItem(oldKey)).not.toBeNull();

    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new DOMException("QuotaExceededError", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    try {
      await act(async () => { setPairedToken(tokenSame); });
      await flush();
      expect(composerBox().value).toBe("");
      expect(clearQuoteButton()).toBeUndefined();
      expect(localStorage.getItem(oldKey)).toBeNull();
      expect(loadDraft(oldKey)).toEqual({ text: "" });

      // Unmounting and remounting must still not resurrect the retired draft.
      act(() => root.unmount());
      root = createRoot(host);
      act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Chat", manager: "mgr-a" }} />));
      await flush();
      expect(composerBox().value).toBe("");
      expect(clearQuoteButton()).toBeUndefined();

      // 2) Sign out and re-pair with the exact same token while credentialEpoch write still fails.
      await act(async () => replyButtons()[1]!.click());
      await act(async () => typeInto(composerBox(), "Draft before signout same-token re-pair"));
      act(() => root.unmount());
      const keyBeforeSignOut = draftKey("f1", undefined, "mgr-a");
      expect(localStorage.getItem(keyBeforeSignOut)).not.toBeNull();

      setToken("");
      setPairedToken(tokenSame);
      root = createRoot(host);
      act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Chat", manager: "mgr-a" }} />));
      await flush();
      expect(composerBox().value).toBe("");
      expect(clearQuoteButton()).toBeUndefined();
      expect(localStorage.getItem(keyBeforeSignOut)).toBeNull();
    } finally {
      setItemSpy.mockRestore();
    }
  });

  it("isolates unsettled default chats from real assistant drafts and migrates safely once custom default mgr-x settles", async () => {
    resetManagerChoice(); // default manager is unsettled (useKnownDefault() === "")
    const assistantKey = draftKey("f1", undefined, "assistant");
    saveDraft(assistantKey, { text: "Real assistant private draft", replyTo: { id: "m1", text: "消息 m1" } });

    // Unsettled default key must collide with neither real "assistant" nor a real manager literally named "pending".
    const unsettledKey = draftKey("f1", undefined, undefined);
    expect(unsettledKey).not.toBe(assistantKey);
    expect(unsettledKey).not.toBe(draftKey("f1", undefined, "pending"));

    // 1) Mount without manager while roster is unsettled: must NOT read real "assistant"'s draft.
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Unsettled Default" }} />));
    await flush();
    expect(composerBox().value).toBe("");
    expect(clearQuoteButton()).toBeUndefined();

    // User starts typing and quotes m2 before roster settles (before the 300 ms debounce fires).
    await act(async () => replyButtons()[1]!.click());
    await act(async () => typeInto(composerBox(), "Half-typed before roster settled"));

    // Roster settles to custom default "mgr-x": in-flight draft migrates to mgr-x without touching real "assistant".
    await act(async () => { setRosterDefault("mgr-x"); });
    await flush();
    expect(composerBox().value).toBe("Half-typed before roster settled");
    expect(clearQuoteButton()).toBeDefined();
    expect(host.textContent).toContain("消息 m2");
    expect(loadDraft(draftKey("f1", undefined, "mgr-x")).text).toBe("Half-typed before roster settled");
    expect(loadDraft(assistantKey).text).toBe("Real assistant private draft");
    for (let i = 0; i < localStorage.length; i++) {
      expect(localStorage.key(i) ?? "").not.toContain(":pending:");
    }

    // 2) If target custom default "mgr-x" already has a saved draft, settling must NOT overwrite it with a pending draft.
    act(() => root.unmount());
    saveDraft(draftKey("f1", undefined, "mgr-x"), { text: "Existing mgr-x draft", replyTo: { id: "m1", text: "消息 m1" } });
    resetManagerChoice();
    root = createRoot(host);
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Unsettled With Existing Target" }} />));
    await flush();
    expect(composerBox().value).toBe("");
    await act(async () => typeInto(composerBox(), "Temporary pending draft"));
    await act(async () => { setRosterDefault("mgr-x"); });
    await flush();
    expect(composerBox().value).toBe("Existing mgr-x draft");
    expect(clearQuoteButton()).toBeDefined();
    expect(loadDraft(draftKey("f1", undefined, "mgr-x")).text).toBe("Existing mgr-x draft");
    expect(loadDraft(assistantKey).text).toBe("Real assistant private draft");
  });

  it("fences pre-init same-token re-pairs with failed epoch writes while preserving normal cold-start drafts", async () => {
    const tokenSame = "jd_preinit_repair_same_tok_4422";
    setToken(tokenSame);
    const oldKey = draftKey("f1", undefined, "mgr-a");
    saveDraft(oldKey, { text: "Previous owner pre-init secret", replyTo: { id: "m1", text: "消息 m1" } });
    expect(localStorage.getItem(oldKey)).not.toBeNull();

    // 1) Normal cold start (credential-1) after lazy module load MUST preserve existing valid drafts.
    vi.resetModules();
    await (await import("../../i18n")).initI18n("zh-Hans");
    const coldApi = await import("../../lib/api");
    expect(coldApi.credentialOwner()).toBe("credential-1");
    const coldManager = await import("../../lib/manager-choice");
    coldManager.setRosterDefault("assistant");
    const coldLarkChat = await import("../../lib/lark-chat");
    const { LarkThread: ColdLarkThread } = await import("./LarkThread");
    const { createRoot: coldCreateRoot } = await import("react-dom/client");
    const { act: coldAct } = await import("react");

    const coldHost = document.createElement("div");
    document.body.append(coldHost);
    const coldRoot = coldCreateRoot(coldHost);
    try {
      coldAct(() => coldRoot.render(<ColdLarkThread chat={{ feed: "f1", title: "Cold Start", manager: "mgr-a" }} />));
      for (let i = 0; i < 8; i++) await coldAct(async () => { await Promise.resolve(); });
      expect(coldHost.querySelector<HTMLTextAreaElement>("textarea")!.value).toBe("Previous owner pre-init secret");
      expect([...coldHost.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.title === "取消引用")).toBeDefined();
      expect(coldLarkChat.loadDraft(oldKey).text).toBe("Previous owner pre-init secret");
    } finally {
      coldAct(() => coldRoot.unmount());
      coldHost.remove();
    }

    // 2) Pre-init same-token re-pair with failed persona.credentialEpoch write before lark-chat evaluates
    //    must immediately purge and retire the stale scope so neither text nor quote leaks.
    vi.resetModules();
    await (await import("../../i18n")).initI18n("zh-Hans");
    const repairApi = await import("../../lib/api");
    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new DOMException("QuotaExceededError", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    try {
      repairApi.setPairedToken(tokenSame);
      expect(repairApi.credentialOwner()).not.toBe("credential-1");
    } finally {
      setItemSpy.mockRestore();
    }

    const repairManager = await import("../../lib/manager-choice");
    repairManager.setRosterDefault("assistant");
    const repairLarkChat = await import("../../lib/lark-chat");
    const { LarkThread: RepairLarkThread } = await import("./LarkThread");
    const { createRoot: repairCreateRoot } = await import("react-dom/client");
    const { act: repairAct } = await import("react");

    const repairHost = document.createElement("div");
    document.body.append(repairHost);
    const repairRoot = repairCreateRoot(repairHost);
    try {
      repairAct(() => repairRoot.render(<RepairLarkThread chat={{ feed: "f1", title: "Pre-init Re-pair", manager: "mgr-a" }} />));
      for (let i = 0; i < 8; i++) await repairAct(async () => { await Promise.resolve(); });
      expect(repairHost.querySelector<HTMLTextAreaElement>("textarea")!.value).toBe("");
      expect([...repairHost.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.title === "取消引用")).toBeUndefined();
      expect(localStorage.getItem(oldKey)).toBeNull();
      expect(repairLarkChat.loadDraft(oldKey)).toEqual({ text: "" });
      expect(repairLarkChat.draftKey("f1", undefined, "mgr-a")).not.toBe(oldKey);
    } finally {
      repairAct(() => repairRoot.unmount());
      repairHost.remove();
    }

    // 3) Fresh sign-in with succeeded epoch write before lazy load still keeps new drafts across a later reload.
    localStorage.clear();
    vi.resetModules();
    const freshApi = await import("../../lib/api");
    expect(freshApi.credentialOwner()).toBe("credential-1");
    freshApi.setPairedToken("jd_fresh_signin_reload_3311");
    const freshLarkChat = await import("../../lib/lark-chat");
    const freshKey = freshLarkChat.draftKey("f1", undefined, "mgr-a");
    freshLarkChat.saveDraft(freshKey, { text: "Draft after fresh sign-in" });

    vi.resetModules();
    const reloadedApi = await import("../../lib/api");
    expect(reloadedApi.credentialOwner()).toBe("credential-1");
    const reloadedLarkChat = await import("../../lib/lark-chat");
    expect(reloadedLarkChat.loadDraft(reloadedLarkChat.draftKey("f1", undefined, "mgr-a")).text).toBe("Draft after fresh sign-in");
  });

  it("keeps a draft saved by another tab after a shared re-pair before chat loads", async () => {
    const token = "shared-pairing";
    setToken(token);
    vi.resetModules();
    const listeningApi = await import("../../lib/api");
    const before = listeningApi.credentialOwner();
    const stop = listeningApi.subscribeCredentialOwner(() => {});
    try {
      // The first module graph represents the tab that pairs and saves the draft.
      const epochKey = "persona.credentialEpoch";
      const oldEpoch = localStorage.getItem(epochKey);
      setPairedToken(token);
      const newEpoch = localStorage.getItem(epochKey);
      expect(newEpoch).not.toBe(oldEpoch);
      const key = draftKey("f1", undefined, "mgr-x");
      const draft = { text: "Draft from the newly paired tab", replyTo: { id: "m2", text: "Latest quote" } };
      saveDraft(key, draft);
      window.dispatchEvent(new StorageEvent("storage", { key: epochKey, oldValue: oldEpoch, newValue: newEpoch, storageArea: localStorage }));
      expect(listeningApi.credentialOwner()).not.toBe(before);

      const lateLarkChat = await import("../../lib/lark-chat");
      expect(lateLarkChat.draftKey("f1", undefined, "mgr-x")).toBe(key);
      expect(lateLarkChat.loadDraft(key)).toMatchObject(draft);
      expect(localStorage.getItem(key)).not.toBeNull();
    } finally {
      stop();
    }
  });

  it("reconciles existing pending drafts when lark-chat loads after the roster default has already settled", async () => {
    const tokenPrimary = "jd_late_load_primary_5511";
    const tokenOther = "jd_late_load_other_6622";

    // Seed pending drafts under two different credential scopes before the roster settles.
    resetManagerChoice();
    setToken(tokenOther);
    const otherPendingKey = draftKey("f1", undefined, undefined);
    saveDraft(otherPendingKey, { text: "Other credential pending draft" });

    setToken(tokenPrimary);
    const primaryPendingKey = draftKey("f1", undefined, undefined);
    saveDraft(primaryPendingKey, { text: "Pending draft before late load", replyTo: { id: "m1", text: "消息 m1" } });
    expect(primaryPendingKey).toContain(":pending:");
    expect(localStorage.getItem(primaryPendingKey)).not.toBeNull();

    // Simulate reload where watchRoster settles the default BEFORE lark-chat.ts is lazily evaluated.
    vi.resetModules();
    await (await import("../../i18n")).initI18n("zh-Hans");
    const lateApi = await import("../../lib/api");
    expect(lateApi.credentialOwner()).toBe("credential-1");
    const lateManager = await import("../../lib/manager-choice");
    lateManager.setRosterDefault("mgr-x");

    const lateLarkChat = await import("../../lib/lark-chat");
    const { LarkThread: LateLarkThread } = await import("./LarkThread");
    const { createRoot: lateCreateRoot } = await import("react-dom/client");
    const { act: lateAct } = await import("react");

    // Pending key for active scope is reconciled to mgr-x; foreign credential's pending key stays untouched.
    expect(localStorage.getItem(primaryPendingKey)).toBeNull();
    expect(localStorage.getItem(otherPendingKey)).not.toBeNull();
    const mgrXKey = lateLarkChat.draftKey("f1", undefined, "mgr-x");
    expect(lateLarkChat.loadDraft(mgrXKey)).toEqual({
      text: "Pending draft before late load",
      replyTo: { id: "m1", text: "消息 m1" },
      mentions: undefined,
    });

    const lateHost = document.createElement("div");
    document.body.append(lateHost);
    const lateRoot = lateCreateRoot(lateHost);
    try {
      // Explicit and implicit default owners both see the reconciled draft and quote.
      lateAct(() => lateRoot.render(<LateLarkThread chat={{ feed: "f1", title: "Explicit Settled", manager: "mgr-x" }} />));
      for (let i = 0; i < 8; i++) await lateAct(async () => { await Promise.resolve(); });
      expect(lateHost.querySelector<HTMLTextAreaElement>("textarea")!.value).toBe("Pending draft before late load");
      expect([...lateHost.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.title === "取消引用")).toBeDefined();

      // A later default change to mgr-y must NOT move mgr-x's reconciled draft to mgr-y.
      await lateAct(async () => { lateManager.setRosterDefault("mgr-y"); });
      for (let i = 0; i < 8; i++) await lateAct(async () => { await Promise.resolve(); });
      expect(lateLarkChat.loadDraft(lateLarkChat.draftKey("f1", undefined, "mgr-x")).text).toBe("Pending draft before late load");
      expect(lateLarkChat.loadDraft(lateLarkChat.draftKey("f1", undefined, "mgr-y")).text).toBe("");
    } finally {
      lateAct(() => lateRoot.unmount());
      lateHost.remove();
    }
  });

  it("keeps source pending drafts intact when target setItem fails on full or blocked storage", async () => {
    resetManagerChoice();
    const pendingKey = draftKey("f1", undefined, undefined);
    const targetPrefix = ":m:mgr-x:";

    // 1) Mounted composer during roster settlement when target setItem fails: source pending copy stays recoverable.
    act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Quota Full" }} />));
    await flush();
    await act(async () => replyButtons()[0]!.click());
    await act(async () => typeInto(composerBox(), "Recoverable draft under full storage"));
    saveDraft(pendingKey, { text: "Recoverable draft under full storage", replyTo: { id: "m1", text: "消息 m1" } });
    expect(localStorage.getItem(pendingKey)).not.toBeNull();

    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k.includes(targetPrefix)) throw new DOMException("QuotaExceededError", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    try {
      await act(async () => { setRosterDefault("mgr-x"); });
      await flush();

      // Target write failed: source pending key MUST NOT have been deleted prematurely.
      expect(localStorage.getItem(pendingKey)).not.toBeNull();
      expect(localStorage.getItem(draftKey("f1", undefined, "mgr-x"))).toBeNull();
      // Replacement composer still recovers the pending draft and quote instead of wiping the box.
      expect(composerBox().value).toBe("Recoverable draft under full storage");
      expect(clearQuoteButton()).toBeDefined();

      // Direct saveDraft(pendingKey, ...) when target setItem fails also keeps the source pending entry.
      saveDraft(pendingKey, { text: "Another attempt under full storage", replyTo: { id: "m1", text: "消息 m1" } });
      expect(localStorage.getItem(pendingKey)).not.toBeNull();
    } finally {
      setItemSpy.mockRestore();
    }

    // Once storage recovers, loading the resolved key migrates and cleans up the pending entry.
    const settledKey = draftKey("f1", undefined, "mgr-x");
    const recovered = loadDraft(settledKey);
    expect(recovered.text).toBe("Another attempt under full storage");
    expect(recovered.replyTo?.id).toBe("m1");
    expect(localStorage.getItem(pendingKey)).toBeNull();
    expect(localStorage.getItem(settledKey)).not.toBeNull();
  });

  it.each([false, true])("keeps newer pending edits after partial migration (independent target edit: %s)", (targetEdited) => {
    resetManagerChoice();
    const pendingKey = draftKey("f1");
    const targetKey = draftKey("f1", undefined, "mgr-x");
    const older = { text: "Old draft", replyTo: { id: "m1", text: "Old quote" } };
    const newer = { text: "Latest pending draft", replyTo: { id: "m2", text: "Latest quote" } };
    saveDraft(pendingKey, older);

    let blockTargetWrite = false;
    let blockPendingRemove = true;
    const realSetItem = Storage.prototype.setItem;
    const realRemoveItem = Storage.prototype.removeItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (blockTargetWrite && k === targetKey) throw new DOMException("Storage is full", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    const removeItemSpy = vi.spyOn(Storage.prototype, "removeItem").mockImplementation(function (this: Storage, k: string) {
      if (blockPendingRemove && k === pendingKey) throw new DOMException("Removal is blocked", "SecurityError");
      return realRemoveItem.call(this, k);
    });
    try {
      setRosterDefault("mgr-x");
      expect(JSON.parse(localStorage.getItem(targetKey)!)).toMatchObject(older);
      expect(localStorage.getItem(pendingKey)).not.toBeNull();

      blockTargetWrite = true;
      saveDraft(targetKey, newer);
      expect(JSON.parse(localStorage.getItem(pendingKey)!)).toMatchObject(newer);
      blockPendingRemove = false;

      if (targetEdited) {
        const independent = { text: "Separately edited target" };
        realSetItem.call(localStorage, targetKey, JSON.stringify(independent));
        expect(loadDraft(targetKey)).toMatchObject(independent);
        expect(JSON.parse(localStorage.getItem(pendingKey)!)).toMatchObject(newer);
      } else {
        expect(loadDraft(targetKey)).toMatchObject(newer);
        expect(localStorage.getItem(pendingKey)).not.toBeNull();
        blockTargetWrite = false;
        expect(loadDraft(targetKey)).toMatchObject(newer);
        expect(JSON.parse(localStorage.getItem(targetKey)!)).toMatchObject(newer);
        expect(localStorage.getItem(pendingKey)).toBeNull();
      }
    } finally {
      setItemSpy.mockRestore();
      removeItemSpy.mockRestore();
    }
  });

  it("restores newer edits from the resolved composer while the target draft cannot be written", async () => {
    resetManagerChoice();
    const pendingKey = draftKey("f1");
    const targetKey = draftKey("f1", undefined, "mgr-x");
    saveDraft(pendingKey, { text: "Earlier draft", replyTo: { id: "m1", text: "消息 m1" } });

    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === targetKey) throw new DOMException("Storage is full", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    const chat = { feed: "f1", title: "Draft recovery" };
    try {
      act(() => setRosterDefault("mgr-x"));
      act(() => root.render(<LarkThread chat={chat} />));
      await flush();
      expect(composerBox().value).toBe("Earlier draft");

      await act(async () => replyButtons()[1]!.click());
      await act(async () => typeInto(composerBox(), "Latest draft"));
      act(() => root.render(null));
      act(() => root.render(<LarkThread chat={chat} />));
      await flush();
      expect(localStorage.getItem(targetKey)).toBeNull();
      expect(composerBox().value).toBe("Latest draft");
      expect(loadDraft(targetKey).replyTo?.id).toBe("m2");
    } finally {
      setItemSpy.mockRestore();
    }

    expect(loadDraft(targetKey)).toMatchObject({ text: "Latest draft", replyTo: { id: "m2" } });
    expect(localStorage.getItem(pendingKey)).toBeNull();
  });

  it.each(["length", "key"] as const)("keeps chat usable when storage access to %s throws during reconciliation", async (property) => {
    resetManagerChoice();
    // Use a fresh pairing so the module reload keeps the same persisted draft partition.
    setToken(`storage-${property}`);
    const pendingKey = draftKey("f1");
    const targetKey = draftKey("f1", undefined, "mgr-x");
    saveDraft(pendingKey, { text: "Draft before storage was blocked" });
    vi.resetModules();
    const lateManager = await import("../../lib/manager-choice");
    lateManager.setRosterDefault("mgr-x");

    const descriptor = Object.getOwnPropertyDescriptor(Storage.prototype, property)!;
    Object.defineProperty(Storage.prototype, property, {
      configurable: true,
      get() { throw new DOMException("Storage access is blocked", "SecurityError"); },
    });
    try {
      const lateLarkChat = await import("../../lib/lark-chat");
      expect(lateLarkChat.draftKey("f1")).toBe(targetKey);
      expect(localStorage.getItem(pendingKey)).not.toBeNull();
      expect(lateLarkChat.loadDraft(targetKey).text).toBe("Draft before storage was blocked");
      expect(() => lateManager.setRosterDefault("mgr-y")).not.toThrow();
    } finally {
      Object.defineProperty(Storage.prototype, property, descriptor);
    }
  });

  it("isolates an earlier pairing when the storage capability check throws", async () => {
    const token = "storage-repair";
    setToken(token);
    const oldKey = draftKey("f1", undefined, "mgr-x");
    saveDraft(oldKey, { text: "Draft from the earlier pairing" });
    vi.resetModules();
    const repairApi = await import("../../lib/api");
    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new DOMException("Storage is full", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    try {
      repairApi.setPairedToken(token);
      expect(repairApi.credentialOwner()).not.toBe("credential-1");
    } finally {
      setItemSpy.mockRestore();
    }

    const lengthSpy = vi.spyOn(Storage.prototype, "length", "get").mockImplementation(() => {
      throw new DOMException("Storage access is blocked", "SecurityError");
    });
    try {
      const repairLarkChat = await import("../../lib/lark-chat");
      expect(repairLarkChat.draftKey("f1", undefined, "mgr-x")).not.toBe(oldKey);
      expect(repairLarkChat.loadDraft(oldKey)).toEqual({ text: "" });
    } finally {
      lengthSpy.mockRestore();
    }
  });

  it("preserves newer unmount flush edits after debounced pending migration while keeping genuine pre-existing target drafts", async () => {
    vi.useFakeTimers();
    try {
      // 1) Debounced pending snapshot + newer unsaved edit + roster settlement -> newer edit and quote win.
      resetManagerChoice();
      act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Debounced Pending" }} />));
      await flush();
      await act(async () => replyButtons()[0]!.click());
      await act(async () => typeInto(composerBox(), "Older debounced draft"));
      // Let the 300 ms debounce persist the older snapshot under pending:.
      await act(async () => { vi.advanceTimersByTime(350); });
      const pendingKey = draftKey("f1", undefined, undefined);
      expect(loadDraft(pendingKey).text).toBe("Older debounced draft");

      // User makes a newer edit and changes quote BEFORE the next debounce fires.
      await act(async () => replyButtons()[1]!.click());
      await act(async () => typeInto(composerBox(), "Older debounced draft + newer unsaved edit"));

      // Roster settles: migration moves the older snapshot first, then unmount flush must update it with the newer edit.
      await act(async () => { setRosterDefault("mgr-x"); });
      await flush();
      expect(composerBox().value).toBe("Older debounced draft + newer unsaved edit");
      expect(clearQuoteButton()).toBeDefined();
      expect(host.textContent).toContain("消息 m2");
      const migratedX = loadDraft(draftKey("f1", undefined, "mgr-x"));
      expect(migratedX.text).toBe("Older debounced draft + newer unsaved edit");
      expect(migratedX.replyTo?.id).toBe("m2");

      // 2) Debounced pending snapshot that the user clears before settlement must NOT resurrect after settlement.
      act(() => root.unmount());
      resetManagerChoice();
      root = createRoot(host);
      act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Cleared Pending" }} />));
      await flush();
      await act(async () => replyButtons()[0]!.click());
      await act(async () => typeInto(composerBox(), "Snapshot to be cleared"));
      await act(async () => { vi.advanceTimersByTime(350); });
      await act(async () => clearQuoteButton()!.click());
      await act(async () => typeInto(composerBox(), ""));
      await act(async () => { setRosterDefault("mgr-z"); });
      await flush();
      expect(composerBox().value).toBe("");
      expect(clearQuoteButton()).toBeUndefined();
      expect(loadDraft(draftKey("f1", undefined, "mgr-z"))).toEqual({ text: "" });

      // 3) Genuine independent pre-existing target draft MUST still win over a debounced + edited pending draft.
      act(() => root.unmount());
      saveDraft(draftKey("f1", undefined, "mgr-w"), { text: "Genuine pre-existing mgr-w draft", replyTo: { id: "m1", text: "消息 m1" } });
      resetManagerChoice();
      root = createRoot(host);
      act(() => root.render(<LarkThread chat={{ feed: "f1", title: "Existing Target Wins" }} />));
      await flush();
      await act(async () => typeInto(composerBox(), "Pending debounced text"));
      await act(async () => { vi.advanceTimersByTime(350); });
      await act(async () => typeInto(composerBox(), "Pending debounced text + extra"));
      await act(async () => { setRosterDefault("mgr-w"); });
      await flush();
      expect(composerBox().value).toBe("Genuine pre-existing mgr-w draft");
      expect(clearQuoteButton()).toBeDefined();
      expect(loadDraft(draftKey("f1", undefined, "mgr-w")).text).toBe("Genuine pre-existing mgr-w draft");
    } finally {
      vi.useRealTimers();
    }
  });
});
