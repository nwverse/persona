// The avatar's poster on the web call page (docs/assistant/voice.md 5.13 "Poster"): the portrait the avatar service
// renders now, shown in the square frame wherever the call has no video. `ready.avatar` and `avatar` frames name its
// version; this fetches the picture once per version through the hub (GET …/avatar/poster), decodes it before it is
// shown, reads the colour of its edge (the avatar's flat backdrop, which the frame and its glow take so the square
// blends into the page), and keeps the last one per extension for the next call, so a call that starts again shows it at
// once. No version (an older extension, a service without the endpoint) is no poster, and the page is as it was.

/** What a poster fetch brings: the picture and the version its ETag names (null when it names none). */
export interface AvatarPosterFetch {
  blob: Blob;
  version: string | null;
}

/** Where a poster is: none (no version, or not offered), loading (known, picture not decoded yet), ready, failed. */
export type AvatarPosterState = "none" | "loading" | "ready" | "failed";

export interface AvatarPosterSnapshot {
  avatarPosterState: AvatarPosterState;
  /** Object URL of the decoded poster while ready (also while a newer version loads). */
  avatarPoster: string | null;
  /** The poster's edge colour, `rgb(r, g, b)`, or null when it could not be read. */
  avatarPosterBackdrop: string | null;
}

export interface AvatarPosterDeps {
  /** Fetches the current poster; null when the hub has none (404) or the request failed. */
  fetchPoster?(): Promise<AvatarPosterFetch | null>;
  /** Names the extension (and its manager) whose last poster a later call may show at once. */
  cacheKey?: string;
  /** Turns a blob into a decoded, displayable URL and its edge colour (browser default; tests stub it). */
  decode?(blob: Blob): Promise<{ url: string; backdrop: string | null; release(): void }>;
  onChange(): void;
}

interface Loaded {
  version: string;
  url: string;
  backdrop: string | null;
  release(): void;
}

/** The last decoded poster of each extension on this page (by cacheKey). */
const lastPosters = new Map<string, Loaded>();

/** Forgets every kept poster (tests). */
export function resetAvatarPosterCache(): void {
  for (const p of lastPosters.values()) p.release();
  lastPosters.clear();
}

/** Average colour of the outer ring of `src` drawn at 16×16, as `rgb(r, g, b)`; null where it cannot be read. */
export function edgeColor(src: CanvasImageSource): string | null {
  const n = 16;
  let ctx: CanvasRenderingContext2D | OffscreenCanvasRenderingContext2D | null = null;
  try {
    if (typeof OffscreenCanvas === "function") {
      ctx = new OffscreenCanvas(n, n).getContext("2d", { willReadFrequently: true });
    } else if (typeof document !== "undefined") {
      const c = document.createElement("canvas");
      c.width = c.height = n;
      ctx = c.getContext("2d", { willReadFrequently: true });
    }
    if (!ctx) return null;
    ctx.drawImage(src, 0, 0, n, n);
    const d = ctx.getImageData(0, 0, n, n).data;
    let r = 0, g = 0, b = 0, count = 0;
    for (let y = 0; y < n; y++) {
      for (let x = 0; x < n; x++) {
        if (x !== 0 && y !== 0 && x !== n - 1 && y !== n - 1) continue;
        const i = (y * n + x) * 4;
        if (d[i + 3]! < 200) continue; // a transparent edge says nothing about the backdrop
        r += d[i]!;
        g += d[i + 1]!;
        b += d[i + 2]!;
        count++;
      }
    }
    if (count < n) return null;
    return `rgb(${Math.round(r / count)}, ${Math.round(g / count)}, ${Math.round(b / count)})`;
  } catch {
    return null;
  }
}

/** The browser's decode: an object URL decoded by an <img> (so it paints at once) and its edge colour. */
async function browserDecode(blob: Blob): Promise<{ url: string; backdrop: string | null; release(): void }> {
  const url = URL.createObjectURL(blob);
  const release = () => URL.revokeObjectURL(url);
  try {
    const img = new Image();
    img.decoding = "async";
    img.src = url;
    await img.decode();
    return { url, backdrop: edgeColor(img), release };
  } catch (err) {
    release();
    throw err;
  }
}

export class AvatarPosterLoader {
  private wanted: string | null = null;
  private loaded: Loaded | null = null;
  private failed: string | null = null;
  private inflight: string | null = null;
  private disposed = false;

  constructor(private readonly deps: AvatarPosterDeps) {
    const kept = deps.cacheKey !== undefined ? lastPosters.get(deps.cacheKey) : undefined;
    if (kept) this.loaded = kept;
  }

  getSnapshot(): AvatarPosterSnapshot {
    const shown = this.wanted !== null ? this.loaded : null;
    let state: AvatarPosterState = "none";
    if (this.wanted !== null) {
      if (shown) state = "ready";
      else if (this.failed === this.wanted) state = "failed";
      else state = "loading";
    }
    return { avatarPosterState: state, avatarPoster: shown?.url ?? null, avatarPosterBackdrop: shown?.backdrop ?? null };
  }

  /** The call named poster `version` (null: none) in `ready.avatar` or an `avatar` frame. */
  want(version: string | null | undefined): void {
    const v = version ?? null;
    if (!this.deps.fetchPoster) return;
    const before = this.wanted;
    this.wanted = v;
    if (v !== null && this.loaded?.version !== v && this.failed !== v && this.inflight !== v) void this.fetch(v);
    if (before !== v) this.deps.onChange();
  }

  /** The call ended: nothing is wanted any more (the kept poster stays for the next call). */
  dispose(): void {
    this.disposed = true;
    if (this.wanted !== null) {
      this.wanted = null;
      this.deps.onChange();
    }
  }

  private async fetch(version: string): Promise<void> {
    this.inflight = version;
    let got: AvatarPosterFetch | null = null;
    try {
      got = (await this.deps.fetchPoster?.()) ?? null;
    } catch {
      got = null;
    }
    if (this.inflight === version) this.inflight = null;
    if (this.disposed) return;
    if (!got) return this.fail(version);
    const actual = got.version ?? version;
    let decoded: { url: string; backdrop: string | null; release(): void };
    try {
      decoded = await (this.deps.decode ?? browserDecode)(got.blob);
    } catch {
      return this.fail(version);
    }
    if (this.disposed) {
      // The call ended while it loaded: still the extension's poster for the next call.
      this.keep({ version: actual, ...decoded });
      return;
    }
    this.keep({ version: actual, ...decoded });
    this.deps.onChange();
    // The hub answered a newer poster than the call was told of, or the call moved on meanwhile.
    if (this.wanted !== null && this.wanted !== actual && this.inflight !== this.wanted && this.failed !== this.wanted) {
      void this.fetch(this.wanted);
    }
  }

  private keep(next: Loaded): void {
    const prev = this.loaded;
    this.loaded = next;
    this.failed = null;
    if (this.deps.cacheKey !== undefined) {
      const kept = lastPosters.get(this.deps.cacheKey);
      lastPosters.set(this.deps.cacheKey, next);
      // The page may still show the one before for a frame: let it go a moment later.
      if (kept && kept !== next) setTimeout(() => kept.release(), 1000);
      if (prev && prev !== kept && prev !== next) setTimeout(() => prev.release(), 1000);
    } else if (prev && prev !== next) {
      setTimeout(() => prev.release(), 1000);
    }
  }

  private fail(version: string): void {
    if (this.wanted !== version) return;
    this.failed = version;
    // A poster that does not load is the call's own fallback; one kept from before stays only if it is this version.
    if (this.loaded && this.loaded.version !== version) this.loaded = null;
    this.deps.onChange();
  }
}
