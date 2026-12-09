// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";

const state = vi.hoisted(() => ({
  apiMock: vi.fn(),
  currentToken: "jd_synthetic_device_token",
  currentOwner: "owner-a",
  ownerListeners: new Set<(owner: string) => void>(),
}));

vi.mock("./api", async (orig) => {
  const actual = await orig<typeof import("./api")>();
  return {
    ...actual,
    api: (...args: unknown[]) => state.apiMock(...args),
    getToken: () => state.currentToken,
    credentialOwner: () => state.currentOwner,
    onCredentialChange: (cb: (owner: string) => void) => {
      state.ownerListeners.add(cb);
      return () => state.ownerListeners.delete(cb);
    },
    subscribeCredentialOwner: (cb: () => void) => {
      const fn = () => cb();
      state.ownerListeners.add(fn);
      return () => state.ownerListeners.delete(fn);
    },
  };
});

import {
  authHeaders,
  downloadHubFile,
  fetchWithAuth,
  fileOpenRoutePath,
  isHubApiURL,
  openSignedSocket,
  peekSignedURL,
  resetSignedURLCache,
  signSocketURL,
  signURL,
  wsAuthProtocols,
} from "./url-sign";

function switchOwner(nextOwner: string, nextToken: string) {
  state.currentOwner = nextOwner;
  state.currentToken = nextToken;
  state.ownerListeners.forEach((cb) => cb(nextOwner));
}

beforeEach(() => {
  state.apiMock.mockReset();
  state.currentToken = "jd_synthetic_device_token";
  state.currentOwner = "owner-a";
  resetSignedURLCache();
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("url-sign", () => {
  it("batches concurrent signURL calls in the same microtask and caches until half-TTL", async () => {
    const exp = new Date(Date.now() + 5 * 60_000).toISOString();
    state.apiMock.mockImplementation(async (_path: string, init: { json: { urls: string[] } }) => ({
      urls: init.json.urls.map((u, i) => `${u}${u.includes("?") ? "&" : "?"}sig=v1.batch.${i}`),
      expires_at: exp,
    }));

    const a = "/api/v1/machines/m1/file/download?path=%2Fa.png&inline=1";
    const b = "/api/v1/machines/m1/file/thumb?path=%2Fb.png&size=256";
    const [sa, sb, saDup] = await Promise.all([signURL(a), signURL(b), signURL(a)]);

    expect(state.apiMock).toHaveBeenCalledTimes(1);
    expect(state.apiMock.mock.calls[0][0]).toBe("/auth/url-sign");
    expect(state.apiMock.mock.calls[0][1].json).toEqual({ urls: [a, b] });
    expect(sa).toBe(`${a}&sig=v1.batch.0`);
    expect(saDup).toBe(sa);
    expect(sb).toBe(`${b}&sig=v1.batch.1`);
    expect(sa).not.toContain(state.currentToken);

    // Warm cache returns synchronously via peekSignedURL and avoids a second request.
    expect(peekSignedURL(a)).toBe(sa);
    expect(await signURL(a)).toBe(sa);
    expect(state.apiMock).toHaveBeenCalledTimes(1);

    // Switching credentials immediately clears cached signed URLs.
    switchOwner("owner-b", "jd_other_device_token");
    expect(peekSignedURL(a)).toBeUndefined();
  });

  it("retries URLs individually when a batch fails with 403", async () => {
    const exp = new Date(Date.now() + 5 * 60_000).toISOString();
    state.apiMock.mockImplementation(async (_path: string, init: { json: { urls: string[] } }) => {
      const urls = init.json.urls;
      if (urls.includes("/api/v1/machines/m2/file/download?path=%2Fsecret")) {
        throw new ApiError(403, "forbidden", {}, true);
      }
      return { urls: urls.map((u) => `${u}&sig=v1.ok`), expires_at: exp };
    });

    const ok = "/api/v1/machines/m1/file/download?path=%2Fpublic";
    const denied = "/api/v1/machines/m2/file/download?path=%2Fsecret";
    const [r1, r2] = await Promise.allSettled([signURL(ok), signURL(denied)]);

    expect(r1.status).toBe("fulfilled");
    if (r1.status === "fulfilled") expect(r1.value).toBe(`${ok}&sig=v1.ok`);
    expect(r2.status).toBe("rejected");
  });

  it("passes non-hub URLs through unchanged and omits Authorization on non-hub fetchWithAuth", async () => {
    expect(isHubApiURL("https://example.com/a.png")).toBe(false);
    expect(isHubApiURL("data:image/png;base64,AA")).toBe(false);
    expect(await signURL("https://example.com/a.png")).toBe("https://example.com/a.png");

    const fetchSpy = vi.fn().mockResolvedValue(new Response("ok"));
    vi.stubGlobal("fetch", fetchSpy);

    await fetchWithAuth("https://example.com/a.png");
    expect(fetchSpy).toHaveBeenLastCalledWith("https://example.com/a.png");

    await fetchWithAuth("/api/v1/machines/m1/file/download?path=%2Fa.txt");
    const lastInit = fetchSpy.mock.calls[1][1] as RequestInit;
    expect((lastInit.headers as Headers).get("Authorization")).toBe(`Bearer ${state.currentToken}`);
    expect(authHeaders().get("Authorization")).toBe(`Bearer ${state.currentToken}`);
  });

  it("encodes WebSocket subprotocol auth without placing tokens in URLs", () => {
    const protocols = wsAuthProtocols("jd_synthetic_token+1/2=");
    expect(protocols).toHaveLength(2);
    expect(protocols?.[0]).toBe("persona");
    expect(protocols?.[1]).toMatch(/^persona-auth\.[A-Za-z0-9_-]+$/);
    const decoded = atob(protocols![1].slice("persona-auth.".length).replace(/-/g, "+").replace(/_/g, "/"));
    expect(decoded).toBe("jd_synthetic_token+1/2=");
    expect(wsAuthProtocols("")).toBeUndefined();
  });

  it("signs ws:// and wss:// hub socket URLs with a fresh sig and supports openSignedSocket", async () => {
    state.apiMock.mockResolvedValue({
      urls: ["/api/v1/machines/m1/ports/5900/connect?sig=v1.ws"],
      expires_at: new Date(Date.now() + 60_000).toISOString(),
    });
    const signed = await signSocketURL("wss://hub.example.com/api/v1/machines/m1/ports/5900/connect");
    expect(signed).toBe("wss://hub.example.com/api/v1/machines/m1/ports/5900/connect?sig=v1.ws");
    expect(signed).not.toContain(state.currentToken);

    const opened: string[] = [];
    class FakeWS {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSING = 2;
      static CLOSED = 3;
      readyState = 0;
      binaryType: BinaryType = "blob";
      onopen: ((ev: Event) => void) | null = null;
      onmessage: ((ev: MessageEvent) => void) | null = null;
      onerror: ((ev: Event) => void) | null = null;
      onclose: ((ev: CloseEvent) => void) | null = null;
      constructor(url: string) {
        opened.push(url);
      }
      send() {}
      close() {
        this.readyState = 3;
      }
    }
    vi.stubGlobal("WebSocket", FakeWS);

    const sock = openSignedSocket("wss://hub.example.com/api/v1/machines/m1/ports/5900/connect");
    sock.binaryType = "arraybuffer";
    await new Promise((r) => setTimeout(r, 10));
    expect(opened).toEqual(["wss://hub.example.com/api/v1/machines/m1/ports/5900/connect?sig=v1.ws"]);
    sock.close();
  });

  it("builds tokenless /file routes and triggers signed streaming downloads", async () => {
    const raw = "/api/v1/machines/m1/file/download?path=%2Frepo%2Fnotes.txt&cwd=%2Frepo&inline=1";
    const route = fileOpenRoutePath(raw);
    expect(route).toBe("/file?machine=m1&path=%2Frepo%2Fnotes.txt&cwd=%2Frepo&inline=1");
    expect(route).not.toContain("token=");
    expect(route).not.toContain("sig=");

    const dlRoute = fileOpenRoutePath("/api/v1/mail/messages/a/1/attachments/att1?mailbox=INBOX", { download: true, name: "report.pdf" });
    expect(dlRoute).toContain("/file?target=");
    expect(dlRoute).toContain("download=1");
    expect(dlRoute).not.toContain("token=");

    state.apiMock.mockResolvedValue({
      urls: [`${raw}&sig=v1.dl`],
      expires_at: new Date(Date.now() + 60_000).toISOString(),
    });
    const clicks: { href: string; download: string }[] = [];
    const origClick = HTMLAnchorElement.prototype.click;
    HTMLAnchorElement.prototype.click = function clickSpy(this: HTMLAnchorElement) {
      clicks.push({ href: this.getAttribute("href") ?? "", download: this.download });
    };
    try {
      await downloadHubFile(raw, "notes.txt");
    } finally {
      HTMLAnchorElement.prototype.click = origClick;
    }
    expect(clicks).toEqual([{ href: `${raw}&sig=v1.dl`, download: "notes.txt" }]);
  });
});
