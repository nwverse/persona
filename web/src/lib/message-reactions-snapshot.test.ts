// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it, vi } from "vitest";
import { api, credentialOwner, sessionPath, subscribeCredentialOwner } from "./api";
import { CREDENTIAL_EPOCH_KEY } from "./credential-epoch";
import { ReactionCache, useReactionCanWrite, useReactions } from "./message-reactions";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual, api: vi.fn(), credentialOwner: vi.fn(actual.credentialOwner),
    sessionPath: vi.fn(actual.sessionPath), subscribeCredentialOwner: vi.fn(actual.subscribeCredentialOwner),
  };
});
vi.mock("./store", () => ({ onHubEvent: () => () => {} }));

it("renders a message without a reaction source even when a DOM is present", () => {
  vi.clearAllMocks();
  function Hidden() {
    return String(useReactionCanWrite(undefined, undefined, undefined, false));
  }
  expect(renderToStaticMarkup(createElement(Hidden))).toBe("false");
  expect(credentialOwner).not.toHaveBeenCalled();
  expect(api).not.toHaveBeenCalled();
});

it("keeps static reactions empty beside a writable client and follows the next client credential", async () => {
  const source = { mid: "box", sid: "chat", item: "m1" };
  const page = { history: "h", revision: 1, can_write: true, items: [{ item_id: "m1", actor: "owner", key: "yes", revision: 1 }] };
  const request = vi.mocked(api).mockResolvedValueOnce(page).mockResolvedValueOnce({ ...page, can_write: false, items: [] });
  const host = document.createElement("div");
  const root = createRoot(host);
  const read = vi.spyOn(ReactionCache.prototype, "view");
  const watch = vi.spyOn(ReactionCache.prototype, "watch");
  const choose = vi.spyOn(ReactionCache.prototype, "choose");
  const previous = localStorage.getItem(CREDENTIAL_EPOCH_KEY);
  let reactions!: ReturnType<typeof useReactions>;
  function Probe() {
    reactions = useReactions(source.mid, source.sid, "h", undefined, source.item, "");
    const writable = useReactionCanWrite(source, "h", undefined, true);
    return [reactions.view.owner ?? "none", reactions.view.canWrite, writable].join("/");
  }

  try {
    await act(async () => root.render(createElement(Probe)));
    expect(host.textContent).toBe("yes/true/true");
    expect(request).toHaveBeenCalledTimes(1);
    expect(sessionPath).toHaveBeenCalledTimes(1);
    expect(watch).toHaveBeenCalledTimes(2);
    const prior = request.mock.calls[0][1];
    expect(prior?.isAuthContextCurrent?.()).toBe(true);

    vi.clearAllMocks();
    expect(renderToStaticMarkup(createElement(Probe))).toBe("none/false/false");
    const snapshot = reactions.view;
    expect(snapshot).toEqual({ canWrite: false, pending: false });
    expect(renderToStaticMarkup(createElement(Probe))).toBe("none/false/false");
    expect(reactions.view).toBe(snapshot);
    const failed = vi.fn();
    await reactions.choose("yes", failed);
    expect(failed).not.toHaveBeenCalled();
    expect(credentialOwner).not.toHaveBeenCalled();
    expect(subscribeCredentialOwner).not.toHaveBeenCalled();
    expect(sessionPath).not.toHaveBeenCalled();
    expect(read).not.toHaveBeenCalled();
    expect(watch).not.toHaveBeenCalled();
    expect(choose).not.toHaveBeenCalled();
    expect(request).not.toHaveBeenCalled();
    expect(host.textContent).toBe("yes/true/true");

    await act(async () => {
      localStorage.setItem(CREDENTIAL_EPOCH_KEY, "next");
      window.dispatchEvent(new StorageEvent("storage", { key: CREDENTIAL_EPOCH_KEY }));
    });
    expect(host.textContent).toBe("none/false/false");
    expect(request).toHaveBeenCalledTimes(1);
    const current = request.mock.calls[0][1];
    expect(current?.tokenOwner).not.toBe(prior?.tokenOwner);
    expect(current?.isAuthContextCurrent?.()).toBe(true);
    expect(prior?.isAuthContextCurrent?.()).toBe(false);
  } finally {
    act(() => root.unmount());
    vi.restoreAllMocks();
    if (previous === null) localStorage.removeItem(CREDENTIAL_EPOCH_KEY);
    else localStorage.setItem(CREDENTIAL_EPOCH_KEY, previous);
  }
});
