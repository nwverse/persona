// Lazy-loaded sandboxed renderer for `<agent-embed src="file:///...html">` blocks.
// Fetches the local HTML through the hub's authenticated file endpoint (capped at 2 MB), inlines
// relative sibling assets within `htmlReadScope`, injects theme tokens + ResizeObserver + lightbox
// bridge + strict CSP, and degrades to a clickable file card on failure.

import { useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { credentialOwner, errorText, fileDownloadURL, HubTimeoutError, isAbort, READ_TIMEOUT_MS, subscribeCredentialOwner } from "../lib/api";
import { fetchWithAuth } from "../lib/url-sign";
import { AGENT_EMBED_MAX_BYTES, isTrustedAgentEmbedPath } from "../lib/agent-embed";
import {
  AGENT_EMBED_NARROW_BREAKPOINT_PX,
  buildAgentEmbedDocument,
  mapPersonaToAntigravityThemeVars,
  parseAgentEmbedLightboxMessage,
  releaseAgentEmbedPendingShrink,
  stepAgentEmbedResize,
  type AgentEmbedLightboxRequest,
  type AgentEmbedResizeState,
} from "../lib/agent-embed-doc";
import { isAgentEmbedPathApproved, rememberAgentEmbedPathApproval } from "../lib/agent-embed-trust";
import { boundedBlobReader } from "../lib/bounded-blob";
import { fileName } from "../lib/files";
import { inlineSiblings } from "../lib/html-inline";
import { relativeRefs } from "../lib/html-preview";
import { htmlReadScope } from "../lib/html-read-scope";
import { observePageThemeTokens, readPageThemeTokens, type ThemeSnapshot } from "../lib/html-runtime/theme-tokens";
import { openPanel } from "../lib/panel";
import { useStore } from "../lib/store";
import { ImageViewer } from "../views/chat/LazyImageViewer";
import type { ViewerImage } from "../views/chat/ImageViewer";
import { Icon } from "./icons";
import { FileGlyph } from "../views/session/files/file-glyph";
import { ReplyStreaming } from "./reply-streaming";

const ALLOWED_HTML_MIMES = [
  "text/html",
  "application/xhtml+xml",
  "text/plain",
  "application/octet-stream",
  "",
] as const;

export const AGENT_EMBED_SANDBOX = "allow-scripts allow-popups allow-popups-to-escape-sandbox";

const DEFAULT_AGENT_EMBED_HEIGHT = 160;

// Shared per-scroller shrink budget pool: when multiple visible embeds shrink or release deferred
// shrinks within the same scroll/resize tick (before React commits layout), each reads the same
// pre-commit `sc.scrollHeight`. Tracking reserved shrink bytes per scroller prevents their combined
// reduction from exceeding `belowSpace` and causing browser `scrollTop` clamping.
const reservedShrinkByScroller = new WeakMap<HTMLElement, number>();

function availableBelowSpace(sc: HTMLElement): number {
  const raw = Math.max(0, sc.scrollHeight - (sc.scrollTop + sc.clientHeight));
  const reserved = reservedShrinkByScroller.get(sc) ?? 0;
  return Math.max(0, raw - reserved);
}

function reserveShrinkBudget(sc: HTMLElement, amount: number): void {
  if (amount <= 0) return;
  reservedShrinkByScroller.set(sc, (reservedShrinkByScroller.get(sc) ?? 0) + amount);
}

function releaseShrinkBudget(sc: HTMLElement, amount: number): void {
  if (amount <= 0) return;
  const next = Math.max(0, (reservedShrinkByScroller.get(sc) ?? 0) - amount);
  if (next === 0) reservedShrinkByScroller.delete(sc);
  else reservedShrinkByScroller.set(sc, next);
}

/** Finds the nearest scrollable ancestor (preferring Persona's chat scroll container) for scroll-jump compensation. */
function findScrollParent(el: HTMLElement | null): HTMLElement | null {
  if (typeof window === "undefined") return null;
  let cur = el?.parentElement ?? null;
  while (cur) {
    if (cur.hasAttribute("data-chat-scroll")) return cur;
    const overflowY = window.getComputedStyle(cur).overflowY;
    if ((overflowY === "auto" || overflowY === "scroll" || overflowY === "overlay") && cur.scrollHeight > cur.clientHeight + 1) {
      return cur;
    }
    cur = cur.parentElement;
  }
  return document.scrollingElement instanceof HTMLElement ? document.scrollingElement : null;
}

/** Returns the scroll container and box rects together with viewport visibility (treats unmocked zero-rect jsdom containers as visible). */
function measureScrollAnchor(boxEl: HTMLElement, sc: HTMLElement): { visible: boolean; boxTop: number; scTop: number } {
  const scRect = sc.getBoundingClientRect();
  const boxRect = boxEl.getBoundingClientRect();
  if (scRect.width === 0 && scRect.height === 0) {
    return { visible: true, boxTop: boxRect.top, scTop: scRect.top };
  }
  const visible =
    (boxRect.width > 0 || boxRect.height > 0) &&
    boxRect.bottom > scRect.top &&
    boxRect.top < scRect.bottom;
  return { visible, boxTop: boxRect.top, scTop: scRect.top };
}

function makeNonce(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID();
  }
  return `ae-${Math.random().toString(36).slice(2)}-${Date.now().toString(36)}`;
}

async function readBlobText(blob: Blob): Promise<string> {
  if (typeof blob.text === "function") return await blob.text();
  if (typeof blob.arrayBuffer === "function") {
    return new TextDecoder("utf-8").decode(await blob.arrayBuffer());
  }
  return await new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result ?? ""));
    reader.onerror = () => reject(reader.error ?? new Error("Failed to read HTML blob"));
    reader.readAsText(blob, "utf-8");
  });
}

function useNarrowViewport(): boolean {
  const [narrow, setNarrow] = useState(() => {
    if (typeof window === "undefined") return false;
    if (typeof window.matchMedia === "function") {
      return window.matchMedia(`(max-width: ${AGENT_EMBED_NARROW_BREAKPOINT_PX - 1}px)`).matches;
    }
    return window.innerWidth < AGENT_EMBED_NARROW_BREAKPOINT_PX;
  });

  useEffect(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
    const mq = window.matchMedia(`(max-width: ${AGENT_EMBED_NARROW_BREAKPOINT_PX - 1}px)`);
    const update = () => setNarrow(mq.matches);
    update();
    mq.addEventListener?.("change", update);
    return () => mq.removeEventListener?.("change", update);
  }, []);

  return narrow;
}

export interface AgentEmbedProps {
  mid: string;
  cwd?: string;
  path: string;
  readOnly?: boolean;
}

type LoadState =
  | { status: "idle" }
  | { status: "loading" }
  | { status: "ready"; html: string; initialTheme: ThemeSnapshot }
  | { status: "error"; reason: string };

function initialResizeState(): AgentEmbedResizeState {
  return {
    settled: false,
    renderedHeight: DEFAULT_AGENT_EMBED_HEIGHT,
    pendingShrink: null,
    lastResizeDir: 0,
    oscillationFlips: 0,
    runawayGrowthSteps: 0,
    lastGrowthDelta: 0,
    runawayFirstDelta: 0,
    oscillationWindowStartMs: 0,
    lastResizeEventMs: 0,
    oscillationPeakHeight: DEFAULT_AGENT_EMBED_HEIGHT,
    oscillationLockedHeight: null,
  };
}

export function AgentEmbed({ mid, cwd, path, readOnly }: AgentEmbedProps) {
  const streaming = useContext(ReplyStreaming);
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const machineHome = useStore((s) => s.machines.find((m) => m.id === mid)?.home ?? null);
  const trusted = useMemo(() => isTrustedAgentEmbedPath(path), [path]);
  const targetKey = `${mid}\0${path}\0${owner}`;
  const rememberedApproved = useMemo(
    () => !trusted && isAgentEmbedPathApproved(mid, path),
    [trusted, mid, path, owner],
  );
  const [approvedTarget, setApprovedState] = useState<string | null>(null);
  const setApproved = useCallback(
    (next: string | null) => {
      if (next === targetKey) rememberAgentEmbedPathApproval(mid, path);
      setApprovedState(next);
    },
    [mid, path, targetKey],
  );
  const approved = trusted || rememberedApproved || approvedTarget === targetKey;
  const [reloadCount, setReloadCount] = useState(0);
  const [stateEntry, setStateEntry] = useState<{ key: string; state: LoadState }>({
    key: targetKey,
    state: { status: "idle" },
  });
  const state: LoadState = stateEntry.key === targetKey ? stateEntry.state : { status: "idle" };
  const [renderedHeight, setRenderedHeight] = useState<number>(DEFAULT_AGENT_EMBED_HEIGHT);
  const [lightbox, setLightbox] = useState<AgentEmbedLightboxRequest | null>(null);
  const narrow = useNarrowViewport();
  const boxRef = useRef<HTMLDivElement | null>(null);
  const iframeRef = useRef<HTMLIFrameElement | null>(null);
  const resizeStateRef = useRef<AgentEmbedResizeState>(initialResizeState());
  const rawMeasuredHeightRef = useRef<number | null>(null);
  const pendingAnchorRef = useRef<{ sc: HTMLElement; boxTopBefore: number; scTopBefore: number } | null>(null);
  const reservedShrinkRef = useRef<{ sc: HTMLElement; amount: number } | null>(null);
  const nonceRef = useRef<string>("");
  if (!nonceRef.current) nonceRef.current = makeNonce();
  const nonce = nonceRef.current;
  const loadedKeyRef = useRef<string>("");
  const latestThemeRef = useRef<ThemeSnapshot>(readPageThemeTokens());

  const clearOwnReservedShrink = useCallback(() => {
    const owned = reservedShrinkRef.current;
    if (!owned) return;
    reservedShrinkRef.current = null;
    releaseShrinkBudget(owned.sc, owned.amount);
  }, []);

  const recordOwnReservedShrink = useCallback((sc: HTMLElement, amount: number) => {
    if (amount <= 0) return;
    reserveShrinkBudget(sc, amount);
    const owned = reservedShrinkRef.current;
    if (owned && owned.sc === sc) {
      owned.amount += amount;
    } else {
      if (owned) releaseShrinkBudget(owned.sc, owned.amount);
      reservedShrinkRef.current = { sc, amount };
    }
  }, []);

  const applyMeasuredHeight = useCallback(
    (rawH: number, nowMs = Date.now()) => {
      rawMeasuredHeightRef.current = rawH;
      const boxEl = boxRef.current;
      const sc = findScrollParent(boxEl);
      const anchorBefore = boxEl && sc ? measureScrollAnchor(boxEl, sc) : null;
      const visible = anchorBefore ? anchorBefore.visible : true;
      const scrollable = Boolean(sc && sc.scrollHeight > sc.clientHeight);
      const belowSpace = sc ? availableBelowSpace(sc) : 0;
      const prevState = resizeStateRef.current;
      const prevH = prevState.renderedHeight;
      const next = stepAgentEmbedResize(prevState, {
        rawHeight: rawH,
        narrowViewport: narrow,
        visible,
        scrollable,
        belowSpace,
        nowMs,
      });
      resizeStateRef.current = next.state;
      if (!next.changed) return;
      if (sc && scrollable && next.state.renderedHeight < prevH) {
        recordOwnReservedShrink(sc, prevH - next.state.renderedHeight);
      } else if (next.state.renderedHeight > prevH) {
        clearOwnReservedShrink();
      }
      if (next.dispatchAnchor && boxEl) {
        boxEl.dispatchEvent(new CustomEvent("persona:html-card-resize", { bubbles: true }));
      }
      if (next.captureAnchor && anchorBefore && sc) {
        pendingAnchorRef.current = {
          sc,
          boxTopBefore: anchorBefore.boxTop,
          scTopBefore: anchorBefore.scTop,
        };
      } else {
        pendingAnchorRef.current = null;
      }
      setRenderedHeight(next.state.renderedHeight);
    },
    [narrow, clearOwnReservedShrink, recordOwnReservedShrink],
  );

  useLayoutEffect(() => {
    clearOwnReservedShrink();
    const pending = pendingAnchorRef.current;
    pendingAnchorRef.current = null;
    if (!pending || !boxRef.current || !pending.sc.isConnected) return;
    const boxTopAfter = boxRef.current.getBoundingClientRect().top;
    const scTopAfter = pending.sc.getBoundingClientRect().top;
    const drift = (boxTopAfter - scTopAfter) - (pending.boxTopBefore - pending.scTopBefore);
    if (Math.abs(drift) >= 0.5) {
      pending.sc.scrollTop += drift;
    }
  }, [renderedHeight, clearOwnReservedShrink]);

  useEffect(() => clearOwnReservedShrink, [clearOwnReservedShrink]);

  // Re-clamp when the viewport crosses the narrow/wide breakpoint.
  useEffect(() => {
    if (state.status !== "ready" || rawMeasuredHeightRef.current === null) return;
    applyMeasuredHeight(rawMeasuredHeightRef.current);
  }, [state.status, narrow, applyMeasuredHeight]);

  // Release any deferred shrink smoothly once the user scrolls away from the bottom edge
  // or when the scroll container becomes non-scrollable (e.g. viewport grew or content above collapsed).
  useEffect(() => {
    if (state.status !== "ready") return;
    const sc = findScrollParent(boxRef.current);
    if (!sc) return;
    const tryRelease = () => {
      const prevState = resizeStateRef.current;
      if (prevState.pendingShrink === null) return;
      const boxEl = boxRef.current;
      const anchorBefore = boxEl ? measureScrollAnchor(boxEl, sc) : null;
      const scrollable = sc.scrollHeight > sc.clientHeight;
      const belowSpace = availableBelowSpace(sc);
      const prevH = prevState.renderedHeight;
      const next = releaseAgentEmbedPendingShrink(prevState, {
        visible: Boolean(anchorBefore?.visible),
        belowSpace,
        scrollable,
      });
      resizeStateRef.current = next.state;
      if (!next.changed) return;
      if (scrollable && next.state.renderedHeight < prevH) {
        recordOwnReservedShrink(sc, prevH - next.state.renderedHeight);
      }
      if (next.captureAnchor && anchorBefore) {
        pendingAnchorRef.current = {
          sc,
          boxTopBefore: anchorBefore.boxTop,
          scTopBefore: anchorBefore.scTop,
        };
      } else {
        pendingAnchorRef.current = null;
      }
      setRenderedHeight(next.state.renderedHeight);
    };
    sc.addEventListener("scroll", tryRelease, { passive: true });
    let ro: ResizeObserver | null = null;
    if (typeof ResizeObserver === "function") {
      ro = new ResizeObserver(tryRelease);
      ro.observe(sc);
      if (sc.firstElementChild) ro.observe(sc.firstElementChild);
    }
    return () => {
      sc.removeEventListener("scroll", tryRelease);
      ro?.disconnect();
    };
  }, [state.status, targetKey, reloadCount, recordOwnReservedShrink]);

  // Reset approval, lightbox, and cached fetch key when the target path, machine, or credential owner changes.
  useEffect(() => {
    setApprovedState((prev) => (prev === targetKey ? prev : null));
    setLightbox(null);
    loadedKeyRef.current = "";
    setStateEntry((prev) => (prev.key === targetKey ? prev : { key: targetKey, state: { status: "idle" } }));
  }, [targetKey]);

  // Fetch local HTML (and inline relative sibling assets within htmlReadScope) once streaming completes
  // and the path is trusted or user-approved.
  const homeScopeKey = path.startsWith("~/") ? (machineHome ?? "") : "";
  useEffect(() => {
    if (streaming || !approved) return;
    const fetchKey = `${targetKey}\0${reloadCount}\0${homeScopeKey}`;
    if (loadedKeyRef.current === fetchKey) return;

    let alive = true;
    const closed = new AbortController();
    const targetOwner = owner;
    setStateEntry({ key: targetKey, state: { status: "loading" } });

    const run = async () => {
      const attempt = new AbortController();
      const onClosed = () => attempt.abort();
      if (closed.signal.aborted) attempt.abort();
      else closed.signal.addEventListener("abort", onClosed, { once: true });
      let timedOut = false;
      const timer = setTimeout(() => {
        timedOut = true;
        attempt.abort();
      }, READ_TIMEOUT_MS);
      try {
        const res = await fetchWithAuth(fileDownloadURL(mid, path, ""), { signal: attempt.signal });
        if (!res.ok) {
          await res.body?.cancel();
          throw new Error(res.status === 404 ? t("ui-markdown.embed_not_found") : `HTTP ${res.status}`);
        }
        const blob = await boundedBlobReader({
          maxBytes: AGENT_EMBED_MAX_BYTES,
          mimeTypes: ALLOWED_HTML_MIMES,
        })(res, attempt.signal);
        let html = await readBlobText(blob);
        clearTimeout(timer);
        if (!alive || closed.signal.aborted || credentialOwner() !== targetOwner) return;

        // Inline relative sibling resources (images, stylesheets, scripts, icons) inside the page's
        // confined read scope so multi-asset local HTML reports render completely offline under
        // strict `default-src 'none'` CSP without exposing parent/hidden/out-of-scope files.
        if (relativeRefs(html) > 0) {
          const scope = htmlReadScope(path, undefined, machineHome);
          const within = scope.roots.length > 0 ? scope.roots.map((r) => r.folder) : undefined;
          try {
            const inlined = await inlineSiblings(
              html,
              path,
              async (siblingPath, maxBytes) => {
                closed.signal.throwIfAborted();
                const sibAttempt = new AbortController();
                const onSibClosed = () => sibAttempt.abort();
                closed.signal.addEventListener("abort", onSibClosed, { once: true });
                const sibTimer = setTimeout(() => sibAttempt.abort(), READ_TIMEOUT_MS);
                try {
                  let sibRes = await fetchWithAuth(fileDownloadURL(mid, siblingPath, "", { within }), {
                    signal: sibAttempt.signal,
                  });
                  // Older nodes without `within` support reply 409 `node_outdated`; fall back while
                  // keeping the client-side `htmlReadScope` enforcement active.
                  if (
                    within &&
                    sibRes.status === 409 &&
                    (await sibRes.clone().json().catch(() => null))?.code === "node_outdated"
                  ) {
                    sibRes = await fetchWithAuth(fileDownloadURL(mid, siblingPath, ""), {
                      signal: sibAttempt.signal,
                    });
                  }
                  if (!sibRes.ok) {
                    await sibRes.body?.cancel();
                    return null;
                  }
                  const mime = sibRes.headers.get("Content-Type")?.split(";")[0].trim() ?? "";
                  return await boundedBlobReader({ maxBytes, mimeTypes: [mime] })(sibRes, sibAttempt.signal);
                } finally {
                  clearTimeout(sibTimer);
                  closed.signal.removeEventListener("abort", onSibClosed);
                }
              },
              closed.signal,
              scope,
              machineHome,
            );
            html = inlined.html;
          } catch (inlineErr) {
            if (closed.signal.aborted || isAbort(inlineErr)) return;
            // Degrade gracefully to the primary HTML document if sibling inlining fails unexpectedly.
          }
        }

        if (!alive || closed.signal.aborted || credentialOwner() !== targetOwner) return;
        const snap = readPageThemeTokens();
        latestThemeRef.current = snap;
        loadedKeyRef.current = fetchKey;
        clearOwnReservedShrink();
        rawMeasuredHeightRef.current = null;
        resizeStateRef.current = initialResizeState();
        setRenderedHeight(DEFAULT_AGENT_EMBED_HEIGHT);
        setStateEntry({ key: targetKey, state: { status: "ready", html, initialTheme: snap } });
      } catch (err) {
        if (!alive || closed.signal.aborted) return;
        if (timedOut) {
          setStateEntry({ key: targetKey, state: { status: "error", reason: errorText(new HubTimeoutError()) } });
          return;
        }
        if (isAbort(err)) return;
        setStateEntry({ key: targetKey, state: { status: "error", reason: errorText(err) } });
      } finally {
        clearTimeout(timer);
        closed.signal.removeEventListener("abort", onClosed);
      }
    };

    void run();
    return () => {
      alive = false;
      closed.abort();
    };
  }, [mid, path, targetKey, owner, machineHome, homeScopeKey, streaming, approved, reloadCount, clearOwnReservedShrink]);

  const doc = useMemo(() => {
    if (state.status !== "ready") return null;
    return buildAgentEmbedDocument({
      html: state.html,
      nonce,
      theme: state.initialTheme,
    });
  }, [state, nonce]);

  const postTheme = (snap: ThemeSnapshot) => {
    const win = iframeRef.current?.contentWindow;
    if (!win) return;
    win.postMessage(
      {
        __personaAgentEmbed: true,
        nonce,
        kind: "theme",
        dark: snap.dark,
        vars: mapPersonaToAntigravityThemeVars(snap),
      },
      "*",
    );
  };

  // Live theme sync without reloading the iframe.
  useEffect(() => {
    if (state.status !== "ready") return;
    return observePageThemeTokens((snap) => {
      latestThemeRef.current = snap;
      postTheme(snap);
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [state.status, nonce]);

  // Listen for ResizeObserver height updates and image lightbox requests from this iframe only.
  useEffect(() => {
    if (state.status !== "ready") return;
    const onMessage = (event: MessageEvent) => {
      if (!iframeRef.current || event.source !== iframeRef.current.contentWindow) return;
      const data = event.data as { __personaAgentEmbed?: unknown; nonce?: unknown; kind?: unknown; height?: unknown } | null;
      if (data && data.__personaAgentEmbed === true && data.nonce === nonce && data.kind === "resize") {
        if (typeof data.height === "number" && Number.isFinite(data.height) && data.height > 0) {
          applyMeasuredHeight(Math.ceil(data.height));
        }
        return;
      }
      const lightboxRequest = parseAgentEmbedLightboxMessage(event.data, nonce);
      if (lightboxRequest) {
        setLightbox(lightboxRequest);
      }
    };
    window.addEventListener("message", onMessage);
    return () => window.removeEventListener("message", onMessage);
  }, [state.status, nonce, applyMeasuredHeight]);

  const name = fileName(path);
  const openLocalFile = () => {
    openPanel({ kind: "file", mid, path, cwd, ...(readOnly ? { readOnly: true } : {}) });
  };
  const viewerImages = useMemo<ViewerImage[]>(
    () =>
      lightbox
        ? lightbox.images.map((img, i) => ({
            id: `agent-embed:${targetKey}:${i}`,
            src: img.src,
            label: img.name || name,
            name: img.name,
          }))
        : [],
    [lightbox, targetKey, name],
  );

  // While streaming, hold off fetching until the reply finishes.
  if (streaming) {
    return (
      <div
        className="not-prose my-2 flex items-center gap-2 rounded-card border border-line bg-inset/60 px-3 py-2 text-label text-ink-3"
        data-agent-embed="streaming"
      >
        <FileGlyph name={name} size={14} />
        <span className="min-w-0 flex-1 truncate font-mono">{name}</span>
        <span className="shrink-0">{t("ui-markdown.embed_streaming")}</span>
      </div>
    );
  }

  // Untrusted paths require an explicit user click before fetching and executing scripts.
  if (!approved) {
    return (
      <div
        className="not-prose my-2 flex flex-wrap items-center gap-2 rounded-card border border-line bg-inset/60 px-3 py-2 text-label text-ink-2"
        data-agent-embed="gated"
      >
        <Icon name="layers" size={14} className="shrink-0 text-ink-3" />
        <div className="min-w-0 flex-1">
          <div className="truncate font-medium text-ink" title={path}>{name}</div>
          <div className="truncate font-mono text-submeta text-ink-3" title={path}>{path}</div>
        </div>
        <button
          type="button"
          onClick={() => setApproved(targetKey)}
          className="touch-hit inline-flex h-7 shrink-0 items-center gap-1 rounded-control bg-accent px-2.5 text-label font-medium text-accent-ink transition-opacity hover:opacity-90"
          data-agent-embed-load
        >
          {t("ui-markdown.embed_click_to_load")}
        </button>
        <button
          type="button"
          onClick={openLocalFile}
          className="touch-hit inline-flex h-7 shrink-0 items-center gap-1 rounded-control border border-line px-2 text-label text-ink-2 transition-colors hover:bg-hover hover:text-ink"
          aria-label={t("ui-markdown.embed_open_file")}
          title={t("ui-markdown.embed_open_file")}
        >
          <Icon name="external" size={12} />
        </button>
      </div>
    );
  }

  if (state.status === "idle" || state.status === "loading") {
    return (
      <div
        className="not-prose my-2 flex items-center gap-2 rounded-card border border-line bg-inset/60 px-3 py-2 text-label text-ink-3"
        data-agent-embed="loading"
      >
        <FileGlyph name={name} size={14} />
        <span className="min-w-0 flex-1 truncate font-mono" title={path}>{name}</span>
        <span className="shrink-0">{t("ui-markdown.embed_loading")}</span>
      </div>
    );
  }

  if (state.status === "error" || !doc) {
    return (
      <div
        className="not-prose my-2 flex flex-wrap items-center gap-2 rounded-card border border-line bg-inset/60 px-3 py-2 text-label text-ink-2"
        data-agent-embed="error"
      >
        <FileGlyph name={name} size={14} />
        <button
          type="button"
          onClick={openLocalFile}
          className="touch-hit min-w-0 flex-1 text-left hover:underline"
          title={path}
          data-agent-embed-fallback-link
        >
          <div className="truncate font-medium text-ink">{name}</div>
          <div className="truncate text-submeta text-ink-3">
            {t("ui-markdown.embed_load_failed")}
            {state.status === "error" && state.reason ? ` · ${state.reason}` : ""}
          </div>
        </button>
        <button
          type="button"
          onClick={() => {
            loadedKeyRef.current = "";
            setReloadCount((n) => n + 1);
          }}
          className="touch-hit inline-flex h-7 shrink-0 items-center gap-1 rounded-control border border-line px-2 text-label text-ink-2 transition-colors hover:bg-hover hover:text-ink"
          data-agent-embed-retry
        >
          <Icon name="retry" size={12} />
          {t("ui-markdown.embed_retry")}
        </button>
      </div>
    );
  }

  return (
    <div ref={boxRef} className="not-prose my-2 w-full min-w-0" data-agent-embed="ready" data-agent-embed-path={path}>
      <iframe
        ref={iframeRef}
        title={name}
        sandbox={AGENT_EMBED_SANDBOX}
        srcDoc={doc.srcDoc}
        onLoad={() => postTheme(latestThemeRef.current)}
        style={{ height: `${renderedHeight}px` }}
        className="block w-full border-0 bg-transparent"
      />
      {lightbox && viewerImages.length > 0 && (
        <ImageViewer
          images={viewerImages}
          start={lightbox.index}
          onClose={() => setLightbox(null)}
          openInFiles={() => openLocalFile()}
        />
      )}
    </div>
  );
}
