// A chat picture that keeps trying until it shows or is known to be gone (#39379). Every picture the chat draws from the
// hub (a message's own images and its `<attached_images>` photos, a work step's thumbnail, a turn's viewed images) goes
// through here, so none is left as the browser's broken-image icon:
// - its sources in order (the thumbnail or preview, then the original): a failed one is signed once more before the
//   next is tried (a signature that ran out while a lazy picture waited off screen), and a sign that failed counts as a
//   failed load (no `src` would otherwise wait for ever);
// - when every source failed, a probe with the page's own credential reads the status. A file that is gone (400, 403,
//   404, 410, 415, 422) or a picture of the page's own (`data:`, `blob:`) stops there; anything else (a dropped link,
//   5xx, 429) is tried again after RETRY_DELAYS_MS, sooner when the browser is back online, only while the page is
//   shown, and once more after the hub or the computer comes back (MAX_REVIVALS);
// - then the caller's own placeholder; its tile still opens the viewer, which loads the original by itself.
// The first failed round and the last leave a breadcrumb, and a given-up picture one warning a page load per kind,
// stage and status (`PictureLoadError`, docs/web/web.md "Error reports"), never a path, a name or a query.
import { useEffect, useRef, useState, type ComponentPropsWithoutRef, type ReactNode, type Ref } from "react";
import { ApiError } from "../../lib/api";
import { reportError, requestCrumb } from "../../lib/error-hook";
import { useStore } from "../../lib/store";
import { Icon } from "../../ui/icons";
import { fetchWithAuth, hasSigParam, isHubApiURL, peekSignedURL, signURL, toHubApiPath } from "../../lib/url-sign-reads";

/** Which picture of the chat: a message's own (message), its attached photo (attached), a work step's (step), a turn's (turn). */
export type PictureKind = "message" | "attached" | "step" | "turn";
/** Which request: the hub's thumbnail, the computer's preview, the file itself. */
export type PictureStage = "thumb" | "preview" | "original";
export type PictureSource = { url: string; stage: PictureStage };

/** The waits between rounds after the first; their count is how many more rounds a picture gets. */
export const RETRY_DELAYS_MS = [2_000, 10_000, 30_000, 60_000];
/** After it gave up on a passing failure, a picture starts again this many times when the hub or its computer is back. */
export const MAX_REVIVALS = 2;
/** Statuses that say the picture is not there to load (or not this page's to see): no more rounds. */
const GONE = new Set([400, 403, 404, 410, 415, 422]);

type Phase = "load" | "wait" | "gone";
interface Try {
  /** The sources this state belongs to; new sources start over. */
  key: string;
  round: number;
  step: number;
  /** This step's URL was signed afresh (a later round signs every URL afresh). */
  fresh: boolean;
  /** Bumped on every new try, so the `<img>` (and its sign) starts again even with the same URL. */
  attempt: number;
  phase: Phase;
  /** The first failed round's status: the sign's, the probe's (0: no answer), or none for the page's own pictures. */
  status?: number;
  /** What failed in that round, `<stage>.<load|sign>` each. */
  trail: string[];
  revivals: number;
}

const start = (key: string, revivals = 0, attempt = 0): Try => ({ key, round: 0, step: 0, fresh: false, attempt, phase: "load", trail: [], revivals });

class PictureLoadError extends Error {
  override name = "PictureLoadError";
}

const reported = new Set<string>();

/** The round's breadcrumb, and once it gave up one warning a page load for each kind, trail and status. */
function record(kind: PictureKind, s: Try, url: string | undefined, gaveUp: boolean) {
  const status = s.status === undefined ? "n/a" : s.status === 0 ? "network" : String(s.status);
  if (url && isHubApiURL(url)) requestCrumb("GET", toHubApiPath(url), s.status ?? 0);
  if (!gaveUp) return;
  const message = `${kind} picture: ${s.trail.join(" ")} ${status}`;
  if (reported.has(message)) return;
  reported.add(message);
  reportError(new PictureLoadError(message), "picture", "warning");
}

/** Forgets which warnings went out (tests). */
export function resetPictureReports() {
  reported.clear();
}

/** The status of `url` with the page's own credential, the body left unread; 0 when no answer came. */
async function probe(url: string, signal: AbortSignal): Promise<number> {
  try {
    const res = await fetchWithAuth(url, { signal, cache: "no-store" });
    void res.body?.cancel().catch(() => {});
    return res.status;
  } catch {
    return 0;
  }
}

const needsSign = (url: string) => isHubApiURL(url) && !hasSigParam(url);

/** A chat image item's sources: what the chat shows inline (the computer's preview where it draws one, inline-image-source.ts),
 *  then the original the viewer opens; none while the computers' capabilities load. */
export function previewThenOriginal(shown: string | undefined, original: string): PictureSource[] {
  if (!shown) return [];
  return shown === original ? [{ url: original, stage: "original" }] : [{ url: shown, stage: "preview" }, { url: original, stage: "original" }];
}

/** Whether the hub is connected and, for a computer's picture, that computer is online. */
function useReachable(mid: string | undefined) {
  return useStore((s) => s.conn === "online" && (!mid || s.machines.find((m) => m.id === mid)?.online !== false));
}

export interface ChatPictureProps extends Omit<ComponentPropsWithoutRef<"img">, "src"> {
  sources: PictureSource[];
  kind: PictureKind;
  /** The computer the picture comes from: its coming back online starts a given-up picture again. */
  mid?: string;
  /** Drawn once the picture gave up; the picture mark, centred, by default. */
  fallback?: ReactNode;
  imgRef?: Ref<HTMLImageElement>;
}

export function ChatPicture({ sources, kind, mid, fallback, imgRef, onError, ...img }: ChatPictureProps) {
  const key = sources.map((s) => `${s.stage}:${s.url}`).join("\n");
  const [held, setHeld] = useState<Try>(() => start(key));
  const s = held.key === key ? held : start(key);
  const update = (next: (s: Try) => Try) => setHeld((prev) => next(prev.key === key ? prev : start(key)));
  const source = sources[s.step];
  const reachable = useReachable(mid);
  const wasReachable = useRef(reachable);

  const fail = (status: number | undefined, how: "load" | "sign") =>
    update((p) => {
      if (p.phase !== "load") return p;
      const at = sources[p.step];
      if (!at) return p;
      // the same URL signed afresh first: the signature may have run out while it waited
      if (!p.fresh && needsSign(at.url)) return { ...p, fresh: true, attempt: p.attempt + 1 };
      const trail = p.round === 0 ? [...p.trail, `${at.stage}.${how}`] : p.trail;
      if (p.step + 1 < sources.length) return { ...p, step: p.step + 1, fresh: p.round > 0, attempt: p.attempt + 1, trail };
      const signed = how === "sign" ? status : undefined;
      return { ...p, phase: "wait", trail, status: p.round === 0 ? signed : p.status };
    });

  // a round failed: read why once, then wait for the next round or stop
  const own = sources.every((x) => !isHubApiURL(x.url));
  const probing = s.phase === "wait" && s.round === 0 && s.status === undefined && !own;
  useEffect(() => {
    if (s.phase !== "wait") return;
    const last = sources[sources.length - 1]?.url;
    const decide = (status: number | undefined) =>
      update((p) => {
        if (p.phase !== "wait") return p;
        const next = { ...p, status: p.round === 0 ? status : p.status };
        const gone = own || (next.status !== undefined && GONE.has(next.status)) || p.round >= RETRY_DELAYS_MS.length;
        record(kind, next, last, gone);
        return gone ? { ...next, phase: "gone" } : next;
      });
    if (!probing) {
      if (s.round === 0 || s.round >= RETRY_DELAYS_MS.length || own) decide(s.status);
      return;
    }
    const ac = new AbortController();
    void probe(last!, ac.signal).then((status) => !ac.signal.aborted && decide(status));
    return () => ac.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [s.phase, s.round, probing, key]);

  // the next round: after its delay, at once when the browser is back online, never while the page is hidden
  const waiting = s.phase === "wait" && !probing && s.round < RETRY_DELAYS_MS.length && !own && !(s.status !== undefined && GONE.has(s.status));
  useEffect(() => {
    if (!waiting) return;
    let due = false;
    const go = () => {
      if (!due || (typeof navigator !== "undefined" && navigator.onLine === false) || document.visibilityState === "hidden") return;
      update((p) => (p.phase === "wait" ? { ...p, phase: "load", round: p.round + 1, step: 0, fresh: true, attempt: p.attempt + 1 } : p));
    };
    const timer = setTimeout(() => {
      due = true;
      go();
    }, RETRY_DELAYS_MS[s.round]);
    const online = () => {
      due = true;
      go();
    };
    window.addEventListener("online", online);
    document.addEventListener("visibilitychange", go);
    return () => {
      clearTimeout(timer);
      window.removeEventListener("online", online);
      document.removeEventListener("visibilitychange", go);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [waiting, s.round, key]);

  // the hub or the computer came back: a picture that gave up on a passing failure starts again
  useEffect(() => {
    const back = reachable && !wasReachable.current;
    wasReachable.current = reachable;
    if (!back) return;
    update((p) => {
      const passing = p.status === undefined || !GONE.has(p.status);
      if (own || !passing || p.revivals >= MAX_REVIVALS || (p.phase !== "gone" && p.phase !== "wait")) return p;
      return { ...start(p.key, p.revivals + 1, p.attempt + 1), fresh: true };
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [reachable]);

  if (s.phase === "gone") return <>{fallback ?? <PicturePlaceholder />}</>;
  // between rounds (and with nothing to load yet): the box without a request, nothing drawn in it
  if (!source || s.phase === "wait") return <img ref={imgRef} {...img} alt="" />;
  return (
    <Attempt
      key={`${s.attempt}:${source.url}`}
      url={source.url}
      fresh={s.fresh}
      imgRef={imgRef}
      {...img}
      onError={(e) => {
        onError?.(e);
        fail(undefined, "load");
      }}
      onSignFailed={(status) => fail(status, "sign")}
    />
  );
}

/** A picture that did not come: the picture mark in the middle of its box. */
export function PicturePlaceholder({ size = 18 }: { size?: number }) {
  return (
    <span className="flex size-full items-center justify-center text-ink-3" data-picture-failed="">
      <Icon name="image" size={size} />
    </span>
  );
}

/** One try at one URL: signed (from the cache, or afresh) before the `<img>` gets it. Until it loads it takes a newer
 *  signature of its URL from the shared cache (another copy of the picture signed it again), so a lazy picture that
 *  waited off screen asks with the newest one; once loaded it keeps its URL and is not fetched again (#29512). */
function Attempt({
  url,
  fresh,
  imgRef,
  onSignFailed,
  onLoad,
  alt = "",
  ...img
}: Omit<ComponentPropsWithoutRef<"img">, "src"> & { url: string; fresh: boolean; imgRef?: Ref<HTMLImageElement>; onSignFailed: (status: number) => void }) {
  const [src, setSrc] = useState(() => (needsSign(url) ? (fresh ? undefined : peekSignedURL(url)) : url));
  const [loaded, setLoaded] = useState(false);
  const newer = src && !loaded && needsSign(url) ? peekSignedURL(url) : undefined;
  const shown = newer ?? src;
  useEffect(() => {
    if (newer && newer !== src) setSrc(newer); // the newest it showed, never back to an older one
  }, [newer, src]);
  const failed = useRef(onSignFailed);
  failed.current = onSignFailed;
  useEffect(() => {
    if (src) return;
    const ac = new AbortController();
    signURL(url, { fresh, signal: ac.signal }).then(
      (signed) => {
        if (ac.signal.aborted) return;
        if (signed) setSrc(signed);
        else failed.current(0);
      },
      (err: unknown) => {
        if (!ac.signal.aborted) failed.current(err instanceof ApiError ? err.status : 0);
      },
    );
    return () => ac.abort();
  }, [src, url, fresh]);
  // no `src` while it is signed: no request and, with an empty alt, nothing drawn
  return (
    <img
      ref={imgRef}
      src={shown}
      alt={shown ? alt : ""}
      onLoad={(e) => {
        setLoaded(true);
        onLoad?.(e);
      }}
      {...img}
    />
  );
}
