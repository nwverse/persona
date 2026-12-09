// Short-lived, single-resource-scoped signed URLs and WebSocket auth helpers.
// Browser elements that cannot send an Authorization header (<img>, <video>, <audio>, <iframe>, streaming downloads,
// and relayed WebSockets) obtain a short-lived `?sig=` URL from `POST /api/v1/auth/url-sign` instead of embedding the
// long-lived device token in any URL.
import { useEffect, useState, useSyncExternalStore } from "react";
import { api, ApiError, credentialOwner, enc, getToken, onCredentialChange, subscribeCredentialOwner } from "./api";
import { BASE } from "./base";
import { wsAuthProtocols as encodeWSAuthProtocols } from "./ws-auth";

const MAX_BATCH = 64;
const FALLBACK_TTL_MS = 5 * 60_000;
const MIN_CACHE_MS = 10_000;
const MAX_CACHE_ENTRIES = 1024;

interface CacheEntry {
  signed: string; // relative `/api/v1/...&sig=...` (without BASE)
  refreshAt: number;
  expiresAt: number;
}

interface PendingSign {
  owner: string;
  token: string;
  apiPath: string;
  resolve: (signed: string) => void;
  reject: (err: unknown) => void;
}

let cacheOwner = "";
const cache = new Map<string, CacheEntry>();
const inFlight = new Map<string, Promise<string>>();
let queued: PendingSign[] = [];
let flushScheduled = false;

function clearCacheForOwner(nextOwner: string) {
  cacheOwner = nextOwner;
  cache.clear();
  inFlight.clear();
}

if (typeof onCredentialChange === "function") {
  onCredentialChange((nextOwner) => {
    clearCacheForOwner(nextOwner);
  });
}

/** Test helper to clear cached signed URLs between test cases. */
export function resetSignedURLCache() {
  clearCacheForOwner("");
  queued = [];
  flushScheduled = false;
}

/** Whether any short-lived URL sign requests are currently queued or in flight. */
export function hasPendingSigns(): boolean {
  return queued.length > 0 || inFlight.size > 0;
}

function apiPrefix(): string {
  return `${BASE}/api/v1/`;
}

/** Whether `url` points at a hub `/api/v1/...` route (with or without the deployment's `BASE` sub-path). */
export function isHubApiURL(url: string | undefined): url is string {
  if (!url) return false;
  return url.startsWith("/api/v1/") || (BASE !== "" && url.startsWith(apiPrefix()));
}

/** Normalizes a hub URL (with optional `BASE` prefix) to a relative `/api/v1/...` path+query. */
export function toHubApiPath(url: string): string {
  if (BASE !== "" && url.startsWith(apiPrefix())) return url.slice(BASE.length);
  return url;
}

function hasSigParam(url: string): boolean {
  return /[?&]sig=/.test(url);
}

function stripSigParam(apiPath: string): string {
  const q = apiPath.indexOf("?");
  if (q < 0) return apiPath;
  const params = new URLSearchParams(apiPath.slice(q + 1));
  if (!params.has("sig")) return apiPath;
  params.delete("sig");
  const rest = params.toString();
  return rest ? `${apiPath.slice(0, q)}?${rest}` : apiPath.slice(0, q);
}

function putCache(owner: string, apiPath: string, signed: string, expiresAtMs: number) {
  if (cacheOwner !== owner) clearCacheForOwner(owner);
  const now = Date.now();
  const ttl = Math.max(MIN_CACHE_MS, expiresAtMs - now);
  const refreshAt = now + Math.max(MIN_CACHE_MS, Math.floor(ttl / 2));
  if (cache.size >= MAX_CACHE_ENTRIES) {
    for (const [k, v] of cache) {
      if (now >= v.refreshAt) cache.delete(k);
    }
    if (cache.size >= MAX_CACHE_ENTRIES) cache.clear();
  }
  cache.set(apiPath, { signed, refreshAt, expiresAt: expiresAtMs });
}

/** Returns a cached signed URL synchronously when warm, or the input unchanged for non-hub URLs. */
export function peekSignedURL(url: string | undefined): string | undefined {
  if (!url) return undefined;
  if (!isHubApiURL(url)) return url;
  if (hasSigParam(url)) return url;
  const owner = credentialOwner();
  if (cacheOwner !== owner) return undefined;
  const entry = cache.get(toHubApiPath(url));
  if (!entry || Date.now() >= entry.refreshAt) return undefined;
  return `${BASE}${entry.signed}`;
}

async function requestSignBatch(owner: string, token: string, apiPaths: string[], explicitToken?: boolean): Promise<{ urls: string[]; expiresAtMs: number }> {
  const res = await api<{ urls?: string[]; expires_at?: string }>("/auth/url-sign", {
    method: "POST",
    json: { urls: apiPaths },
    token,
    ...(explicitToken
      ? {}
      : {
          tokenOwner: owner,
          isAuthContextCurrent: () => credentialOwner() === owner && getToken() === token,
        }),
  });
  if (!Array.isArray(res?.urls) || res.urls.length !== apiPaths.length) {
    throw new Error("Invalid URL sign response");
  }
  const parsedExp = res.expires_at ? Date.parse(res.expires_at) : NaN;
  const expiresAtMs = Number.isFinite(parsedExp) ? parsedExp : Date.now() + FALLBACK_TTL_MS;
  return { urls: res.urls, expiresAtMs };
}

async function runBatch(items: PendingSign[]) {
  if (!items.length) return;
  const { owner, token } = items[0];
  const uniquePaths: string[] = [];
  const waitersByPath = new Map<string, PendingSign[]>();
  for (const item of items) {
    const list = waitersByPath.get(item.apiPath);
    if (list) list.push(item);
    else {
      uniquePaths.push(item.apiPath);
      waitersByPath.set(item.apiPath, [item]);
    }
  }
  try {
    const { urls, expiresAtMs } = await requestSignBatch(owner, token, uniquePaths);
    uniquePaths.forEach((p, i) => {
      const signed = urls[i];
      if (signed) putCache(owner, p, signed, expiresAtMs);
      const out = signed ? `${BASE}${signed}` : "";
      for (const w of waitersByPath.get(p) ?? []) w.resolve(out);
    });
  } catch (err) {
    // If one forbidden URL poisoned a multi-URL batch (e.g. under a read-only view link), retry each URL alone.
    if (uniquePaths.length > 1 && err instanceof ApiError && (err.status === 400 || err.status === 403)) {
      await Promise.all(
        uniquePaths.map(async (p) => {
          try {
            const { urls, expiresAtMs } = await requestSignBatch(owner, token, [p]);
            const signed = urls[0];
            if (signed) putCache(owner, p, signed, expiresAtMs);
            const out = signed ? `${BASE}${signed}` : "";
            for (const w of waitersByPath.get(p) ?? []) w.resolve(out);
          } catch (singleErr) {
            for (const w of waitersByPath.get(p) ?? []) w.reject(singleErr);
          }
        }),
      );
      return;
    }
    for (const item of items) item.reject(err);
  }
}

function flushQueue() {
  flushScheduled = false;
  const pending = queued;
  queued = [];
  if (!pending.length) return;
  // Partition by (owner, token) and MAX_BATCH.
  const groups = new Map<string, PendingSign[]>();
  for (const item of pending) {
    const key = `${item.owner}\0${item.token}`;
    const list = groups.get(key);
    if (list) list.push(item);
    else groups.set(key, [item]);
  }
  for (const list of groups.values()) {
    for (let i = 0; i < list.length; i += MAX_BATCH) {
      void runBatch(list.slice(i, i + MAX_BATCH));
    }
  }
}

/** Mints (or returns a cached) short-lived single-resource signed URL for a hub `/api/v1/...` target. */
export function signURL(url: string, opts?: { fresh?: boolean; signal?: AbortSignal; token?: string }): Promise<string> {
  if (!url) return Promise.resolve("");
  if (!isHubApiURL(url)) return Promise.resolve(url);
  if (!opts?.fresh && hasSigParam(url)) return Promise.resolve(url);
  const explicitToken = opts?.token !== undefined && opts.token !== getToken();
  const token = opts?.token ?? getToken();
  if (!token) return Promise.resolve("");
  const apiPath = stripSigParam(toHubApiPath(url));
  if (explicitToken) {
    const p = requestSignBatch("", token, [apiPath], true).then(({ urls }) => (urls[0] ? `${BASE}${urls[0]}` : ""));
    const signal = opts?.signal;
    if (!signal) return p;
    if (signal.aborted) return Promise.reject(signal.reason ?? new DOMException("Aborted", "AbortError"));
    return new Promise<string>((resolve, reject) => {
      const onAbort = () => reject(signal.reason ?? new DOMException("Aborted", "AbortError"));
      signal.addEventListener("abort", onAbort, { once: true });
      p.then(
        (value) => {
          signal.removeEventListener("abort", onAbort);
          resolve(value);
        },
        (err) => {
          signal.removeEventListener("abort", onAbort);
          reject(err);
        },
      );
    });
  }
  const owner = credentialOwner();
  if (cacheOwner !== owner) clearCacheForOwner(owner);

  if (!opts?.fresh) {
    const hit = cache.get(apiPath);
    if (hit && Date.now() < hit.refreshAt) return Promise.resolve(`${BASE}${hit.signed}`);
  }

  const key = `${owner}\0${apiPath}`;
  let promise = !opts?.fresh ? inFlight.get(key) : undefined;
  if (!promise) {
    promise = new Promise<string>((resolve, reject) => {
      queued.push({ owner, token, apiPath, resolve, reject });
      if (!flushScheduled) {
        flushScheduled = true;
        queueMicrotask(flushQueue);
      }
    }).finally(() => {
      if (inFlight.get(key) === promise) inFlight.delete(key);
    });
    if (!opts?.fresh) inFlight.set(key, promise);
  }

  const signal = opts?.signal;
  if (!signal) return promise;
  if (signal.aborted) return Promise.reject(signal.reason ?? new DOMException("Aborted", "AbortError"));
  return new Promise<string>((resolve, reject) => {
    const onAbort = () => reject(signal.reason ?? new DOMException("Aborted", "AbortError"));
    signal.addEventListener("abort", onAbort, { once: true });
    promise.then(
      (value) => {
        signal.removeEventListener("abort", onAbort);
        resolve(value);
      },
      (err) => {
        signal.removeEventListener("abort", onAbort);
        reject(err);
      },
    );
  });
}

/** React hook that resolves a hub `/api/v1/...` URL to a short-lived signed URL (non-hub URLs pass through synchronously). */
export function useSignedURL(url: string | undefined): string | undefined {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, () => "");
  const immediate = peekSignedURL(url);
  const [resolved, setResolved] = useState<{ key: string; signed: string } | null>(null);
  const key = url ? `${owner}\0${url}` : "";

  useEffect(() => {
    if (!url || !isHubApiURL(url) || hasSigParam(url)) return;
    if (peekSignedURL(url)) return;
    const ac = new AbortController();
    void signURL(url, { signal: ac.signal })
      .then((signed) => {
        if (!ac.signal.aborted && signed) setResolved({ key, signed });
      })
      .catch(() => {
        // Callers handle missing/failed loads cleanly; never fall back to device tokens in URLs.
      });
    return () => ac.abort();
  }, [url, owner, key]);

  if (!url) return undefined;
  if (immediate !== undefined) return immediate;
  return resolved?.key === key ? resolved.signed : undefined;
}

/** React hook that resolves a list of URLs to short-lived signed URLs in a single batched sign call. */
export function useSignedURLs(urls: readonly string[]): (string | undefined)[] {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, () => "");
  const sigKey = `${owner}\0${urls.join("\n")}`;
  const [map, setMap] = useState<Record<string, string>>({});

  useEffect(() => {
    const missing = [...new Set(urls.filter((u) => isHubApiURL(u) && !hasSigParam(u) && !peekSignedURL(u)))];
    if (!missing.length) return;
    const ac = new AbortController();
    void Promise.all(
      missing.map((u) =>
        signURL(u, { signal: ac.signal })
          .then((signed) => [u, signed] as const)
          .catch(() => [u, ""] as const),
      ),
    ).then((pairs) => {
      if (ac.signal.aborted) return;
      setMap((prev) => {
        let changed = false;
        const next = { ...prev };
        for (const [u, signed] of pairs) {
          const k = `${owner}\0${u}`;
          if (signed && next[k] !== signed) {
            next[k] = signed;
            changed = true;
          }
        }
        return changed ? next : prev;
      });
    });
    return () => ac.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sigKey]);

  return urls.map((u) => peekSignedURL(u) ?? map[`${owner}\0${u}`]);
}

/** Returns Authorization headers for same-origin hub `fetch()` calls without placing credentials in URLs. */
export function authHeaders(extra?: HeadersInit, token = getToken()): Headers {
  const headers = new Headers(extra);
  if (token && !headers.has("Authorization")) headers.set("Authorization", `Bearer ${token}`);
  return headers;
}

/** `fetch()` wrapper that attaches `Authorization: Bearer` only for hub `/api/v1/...` URLs. */
export function fetchWithAuth(url: string, init?: RequestInit): Promise<Response> {
  if (!isHubApiURL(url)) return init === undefined ? fetch(url) : fetch(url, init);
  return fetch(url, { ...init, headers: authHeaders(init?.headers) });
}

/** WebSocket subprotocols carrying auth off the URL for `/api/v1/ws` (`Sec-WebSocket-Protocol`). */
export function wsAuthProtocols(token = getToken()): string[] | undefined {
  return encodeWSAuthProtocols(token);
}

/** Signs a `ws://` or `wss://` hub WebSocket URL with a fresh short-lived `?sig=` parameter. */
export async function signSocketURL(wsURL: string, opts?: AbortSignal | { signal?: AbortSignal; token?: string }): Promise<string> {
  const u = new URL(wsURL);
  const pathWithQuery = `${u.pathname}${u.search}`;
  if (!isHubApiURL(pathWithQuery)) return wsURL;
  const signOpts = opts instanceof AbortSignal ? { fresh: true, signal: opts } : { fresh: true, signal: opts?.signal, token: opts?.token };
  const signed = await signURL(pathWithQuery, signOpts);
  if (!signed) return "";
  return `${u.protocol}//${u.host}${signed}`;
}

export interface SignedSocketLike {
  binaryType: BinaryType;
  readonly readyState: number;
  onopen: ((ev: Event) => unknown) | null;
  onmessage: ((ev: MessageEvent) => unknown) | null;
  onerror: ((ev: Event) => unknown) | null;
  onclose: ((ev: CloseEvent) => unknown) | null;
  send(data: string | ArrayBufferLike | Blob | ArrayBufferView): void;
  close(code?: number, reason?: string): void;
}

/**
 * Opens a relayed hub WebSocket after asynchronously minting a fresh short-lived `?sig=` URL, presenting the standard
 * socket handle immediately so state machines (`VoiceConversation`, meeting `recorder`) can bind handlers synchronously.
 */
export function openSignedSocket(wsURL: string, opts?: { token?: string }): SignedSocketLike {
  const ac = new AbortController();
  let real: WebSocket | null = null;
  let closed = false;
  let binaryType: BinaryType = "blob";

  const proxy: SignedSocketLike = {
    get binaryType() {
      return real ? real.binaryType : binaryType;
    },
    set binaryType(v: BinaryType) {
      binaryType = v;
      if (real) real.binaryType = v;
    },
    get readyState() {
      if (real) return real.readyState;
      return closed ? WebSocket.CLOSED : WebSocket.CONNECTING;
    },
    onopen: null,
    onmessage: null,
    onerror: null,
    onclose: null,
    send(data) {
      real?.send(data);
    },
    close(code?: number, reason?: string) {
      if (closed) return;
      closed = true;
      ac.abort();
      if (real) {
        real.close(code, reason);
      }
    },
  };

  const failClosed = () => {
    if (closed) return;
    closed = true;
    proxy.onerror?.(new Event("error"));
    proxy.onclose?.(typeof CloseEvent !== "undefined" ? new CloseEvent("close") : ({ type: "close" } as CloseEvent));
  };

  void signSocketURL(wsURL, { signal: ac.signal, token: opts?.token })
    .then((signed) => {
      if (closed) return;
      if (!signed) {
        failClosed();
        return;
      }
      const ws = new WebSocket(signed);
      ws.binaryType = binaryType;
      real = ws;
      ws.onopen = (ev) => proxy.onopen?.(ev);
      ws.onmessage = (ev) => proxy.onmessage?.(ev);
      ws.onerror = (ev) => proxy.onerror?.(ev);
      ws.onclose = (ev) => {
        closed = true;
        proxy.onclose?.(ev);
      };
    })
    .catch(() => failClosed());

  return proxy;
}

/** Tokenless SPA route (`/file?...`) for plain links, copied links, and open-in-new-tab without any credential in the URL. */
export function fileOpenRoutePath(apiURL: string, opts?: { download?: boolean; name?: string }): string {
  if (!isHubApiURL(apiURL)) return apiURL;
  const apiPath = stripSigParam(toHubApiPath(apiURL));
  const m = /^\/api\/v1\/machines\/([^/?#]+)\/file\/download\?(.+)$/.exec(apiPath);
  if (m && !opts?.download) {
    const mid = decodeURIComponent(m[1]);
    const q = new URLSearchParams(m[2]);
    const path = q.get("path");
    const cwd = q.get("cwd") ?? "";
    const inline = q.get("inline") === "1";
    if (path) {
      const out = new URLSearchParams({ machine: mid, path });
      if (cwd) out.set("cwd", cwd);
      if (inline) out.set("inline", "1");
      if (opts?.name) out.set("name", opts.name);
      return `${BASE}/file?${out}`;
    }
  }
  const out = new URLSearchParams({ target: apiPath });
  if (opts?.download) out.set("download", "1");
  if (opts?.name) out.set("name", opts.name);
  return `${BASE}/file?${out}`;
}

/** Triggers a native streaming browser download using a fresh short-lived single-file signed URL (supports large files). */
export async function downloadHubFile(apiURL: string, filename?: string): Promise<void> {
  const signed = isHubApiURL(apiURL) ? await signURL(apiURL, { fresh: true }) : apiURL;
  if (!signed) throw new Error("Unable to sign download URL");
  const a = document.createElement("a");
  a.href = signed;
  a.download = filename ?? "";
  a.rel = "noopener";
  document.body.append(a);
  a.click();
  a.remove();
}

/** Opens a hub file in a new tab synchronously via the tokenless `/file` SPA route (avoids popup blockers and token leaks). */
export function openHubFileInNewTab(apiURL: string, opts?: { download?: boolean; name?: string }): void {
  const target = isHubApiURL(apiURL) ? fileOpenRoutePath(apiURL, opts) : apiURL;
  if (!target) return;
  window.open(target, "_blank", "noopener,noreferrer");
}

/** Convenience click handler for download links (`<a>`) that keeps `href` tokenless and streams via a fresh signed URL on click. */
export function onDownloadLinkClick(
  e: { defaultPrevented: boolean; button: number; metaKey: boolean; ctrlKey: boolean; shiftKey: boolean; altKey: boolean; preventDefault: () => void },
  apiURL: string,
  filename?: string,
  onError?: (err: unknown) => void,
): void {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  e.preventDefault();
  void downloadHubFile(apiURL, filename).catch((err) => onError?.(err));
}

export { enc };
