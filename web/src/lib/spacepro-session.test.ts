// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api, embeddedPageToken, getTemporaryViewToken, getToken, isTemporaryViewSession, setPairedToken, setTemporaryViewToken, setToken } from "./api";
import { openLinkedToken, pair, takeToken } from "./auth";
import { feedCacheScope } from "./feed-cache";
import { wsQuery } from "./reconnect";
import { isSpaceProGateway, SPACEPRO_SESSION } from "./spacepro-session";

const first = "http://p-0123456789abcdef0123456789abcdef.persona.localhost:41001";
const second = "http://p-abcdef0123456789abcdef0123456789.persona.localhost:41002";
const app = "Mozilla/5.0 Android PersonaSpacePro/1";

function open(origin: string, userAgent = app) {
  vi.stubGlobal("location", new URL(origin));
  vi.stubGlobal("navigator", { userAgent });
}

beforeEach(() => { localStorage.clear(); sessionStorage.clear(); });
afterEach(() => { vi.unstubAllGlobals(); });

it("recognizes only the app's versioned gateway on each panel's origin", () => {
  const scopes = new Set<string | null>();
  for (const origin of [first, second]) {
    open(origin);
    expect(isSpaceProGateway()).toBe(true);
    expect(getToken()).toBe(SPACEPRO_SESSION);
    scopes.add(feedCacheScope());
  }
  expect(scopes.size).toBe(2);
  expect(scopes.has(null)).toBe(false);
  for (const origin of [
    first.replace("http:", "https:"), first.replace(":41001", ""), first.replace(":41001", ":443"),
    first.replace(".persona.localhost", ".localhost"), first.replace("01234567", "01234g67"),
    first.replace(".localhost", ".localhost.example"), first.replace("//p-", "//other.p-"),
    "http://localhost:41001", "http://127.0.0.1:41001",
  ]) {
    open(origin);
    expect(isSpaceProGateway()).toBe(false);
  }
  for (const ua of ["PicoBrowser", "PersonaSpacePro/10", "otherPersonaSpacePro/1", "PersonaSpacePro/1.2"]) {
    open(first, ua);
    expect(isSpaceProGateway()).toBe(false);
    expect(getToken()).toBe("");
  }
});

it("never adopts credentials from storage or deep links, or creates another browser device", async () => {
  open(first);
  localStorage.setItem("persona.token", "synthetic-stale-login");
  sessionStorage.setItem("persona.viewToken", "jv_example");
  const request = vi.fn();
  vi.stubGlobal("fetch", request);
  expect(getToken()).toBe(SPACEPRO_SESSION);
  expect(isTemporaryViewSession()).toBe(false);
  expect(getTemporaryViewToken()).toBe("");
  expect(takeToken(first + "/agents?token=synthetic-query#token=synthetic-fragment&tab=active"))
    .toEqual({ token: "", rest: "/agents#tab=active" });
  expect(embeddedPageToken("synthetic-screen", () => "synthetic-stored")).toBe(SPACEPRO_SESSION);
  await openLinkedToken("synthetic-link");
  await expect(pair("synthetic-link")).rejects.toMatchObject({ status: 403 });
  setTemporaryViewToken("jv_replacement");
  setPairedToken("synthetic-replacement", "example");
  setToken("synthetic-replacement");
  expect(localStorage.getItem("persona.token")).toBe("synthetic-stale-login");
  expect(request).not.toHaveBeenCalled();
});

it("uses same-origin REST without a bearer, including requests carrying a captured session", async () => {
  open(first);
  const request = vi.fn(async (_url: string, _init: RequestInit) => Response.json({ machines: [] }));
  vi.stubGlobal("fetch", request);
  await api("/machines");
  await api("/machines", { method: "POST", token: getToken(), headers: { Authorization: "Bearer synthetic-account" }, json: {} });
  for (const [url, init] of request.mock.calls) {
    expect(url).toBe("/api/v1/machines");
    expect(new Headers(init.headers).has("Authorization")).toBe(false);
    expect(init.credentials ?? "same-origin").toBe("same-origin");
  }
  expect(localStorage.getItem("persona.token")).toBeNull();
});

it("opens the official workspace, screen control and video sockets without token parameters", async () => {
  const { screenTarget, screenSocket } = await import("../modules/screen-share/screen");
  const { videoSocket } = await import("../modules/screen-share/video-stream");
  const { helloFeatures } = await import("../modules/standalone");
  open(first);
  let handshake = "";
  vi.stubGlobal("WebSocket", class {
    onmessage?: (e: { data: string }) => void;
    constructor(url: string) {
      handshake = url;
      queueMicrotask(() => this.onmessage?.({ data: JSON.stringify({ type: "hello", features: ["screen_share"] }) }));
    }
    close() {}
  });
  expect(await helloFeatures(getToken())).toEqual(["screen_share"]);
  expect(handshake).toBe(`ws://${location.host}/api/v1/ws`);
  const events = wsQuery(getToken(), { stream: "replay", seq: 42 }, ["sessions_delta"]);
  expect(events).toBe("event_stream=replay&event_seq=42&features=sessions_delta");
  const { target, rest } = screenTarget(first + "/screen/computer#token=synthetic-screen&embed=1&name=Desk");
  expect(rest).toBe("/screen/computer");
  expect(target).toMatchObject({ token: SPACEPRO_SESSION, mid: "computer", embedded: true, name: "Desk" });
  expect(screenSocket(location, "computer", target!.token)).toBe(`ws://${location.host}/api/v1/machines/computer/ports/5900/connect`);
  expect(screenSocket(location, "computer", target!.token, "frame pair")).toBe(`ws://${location.host}/api/v1/machines/computer/ports/5900/connect?pair=frame%20pair`);
  expect(videoSocket(location, "computer", target!.token, "pair")).toBe(`ws://${location.host}/api/v1/machines/computer/screen/video/connect?pair=pair&refusals=close`);
  expect(screenTarget(first + "/screen/computer").target?.token).toBe(SPACEPRO_SESSION);
  open("https://hub.example.com");
  expect(screenSocket(location, "computer", "browser token", "pair")).toBe("wss://hub.example.com/api/v1/machines/computer/ports/5900/connect?token=browser%20token&pair=pair");
  expect(screenTarget("https://hub.example.com/screen/computer#token=synthetic-screen").target?.token).toBe("synthetic-screen");
});

it("uses native cookies for a port preview and a voice extension while retaining their destinations", async () => {
  const { voiceSocketURL } = await import("../modules/voice/frames");
  const { previewSocketURL } = await import("./preview");
  open(first);
  const preview = new URL(previewSocketURL(location, "workstation", 5173, "/p?q=1", { w: 600, h: 400, dpr: 2, mobile: true }));
  expect(preview.host).toBe(location.host);
  expect(Object.fromEntries(preview.searchParams)).toEqual({ port: "5173", path: "/p?q=1", w: "600", h: "400", dpr: "2", mobile: "1" });
  expect(voiceSocketURL(location, "/base", "/extensions", "live voice", getToken())).toBe(`ws://${location.host}/base/api/v1/extensions/live%20voice/ws`);
});

it("retires this document's owner when the hub refuses it and does not turn network loss into a logout", async () => {
  vi.resetModules();
  const { api, credentialOwner, handleUnauthorized, getToken, setToken } = await import("./api");
  const { feedCacheScope } = await import("./feed-cache");
  open(first);
  const owner = credentialOwner();
  const unauthorized = vi.fn(() => setToken(""));
  handleUnauthorized(unauthorized);
  vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("offline"); }));
  await expect(api("/machines")).rejects.toThrow();
  expect(unauthorized).not.toHaveBeenCalled();
  expect(credentialOwner()).toBe(owner);
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ error: "invalid token" }, { status: 401 })));
  await expect(api("/machines")).rejects.toMatchObject({ status: 401 });
  expect(unauthorized).toHaveBeenCalledOnce();
  expect(getToken()).toBe("");
  expect(credentialOwner()).not.toBe(owner);
  expect(feedCacheScope()).toBeNull();
});
