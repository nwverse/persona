import { ASSET_CACHE } from "./sw-routes";
import type { CacheLike } from "./sw-shell";

// A slow cache must leave room for a network request and one last cache lookup.
const CACHE_MS = 500;
const NETWORK_MS = 8_000;

export async function bounded<T>(work: Promise<T>, ms = CACHE_MS): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([work, new Promise<never>((_, reject) => {
      timer = setTimeout(() => reject(new Error("Service worker operation stalled")), ms);
    })]);
  } finally {
    clearTimeout(timer);
  }
}

// Reject on a timeout. Treating a timeout as a miss during verification would evict a usable shell.
export async function openCache(name: string): Promise<CacheLike> {
  const cache = await bounded(caches.open(name));
  return {
    match: (key, options) => bounded(cache.match(key, options)),
    keys: () => bounded(cache.keys()),
    delete: (key, options) => bounded(cache.delete(key, options)),
    put: (key, response) => bounded(cache.put(key, response), NETWORK_MS),
  };
}

// Preserve the original response and its URL for native module loading. Monitor the other
// stream branch so a body that stalls after headers is aborted, even without CacheStorage.
export async function fetchAsset(req: RequestInfo, progress?: () => void): Promise<Response> {
  const controller = new AbortController();
  try {
    const response = await bounded(fetch(req, { signal: controller.signal }), NETWORK_MS);
    if (!response.body) return response;
    const reader = response.clone().body!.getReader();
    void (async () => {
      let next = 0;
      for (;;) {
        const { done, value } = await bounded(reader.read(), NETWORK_MS);
        if (done) return;
        if (progress && value.length && Date.now() >= next) {
          next = Date.now() + 1000;
          progress();
        }
      }
    })().catch(() => controller.abort());
    return response;
  } catch (error) {
    controller.abort();
    throw error;
  }
}

export async function cachedAsset(req: Request): Promise<Response | undefined> {
  try {
    return await (await openCache(ASSET_CACHE)).match(req, { ignoreVary: true });
  } catch {
    return undefined;
  }
}
