// @vitest-environment node
import { afterEach, expect, it, vi } from "vitest";
import { cachedAsset, fetchAsset, openCache } from "./sw-assets";

const request = new Request("https://example.test/assets/main-1.js");
const stuck = () => new Promise<never>(() => {});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it.each(["open", "match"])("bounds a stalled cache %s and permits a network read", async (operation) => {
  vi.useFakeTimers();
  vi.stubGlobal("caches", { open: operation === "open" ? stuck : async () => ({ match: stuck }) });
  vi.stubGlobal("fetch", async () => new Response("fresh"));
  const result = cachedAsset(request).then((hit) => hit ?? fetchAsset(request));
  await vi.advanceTimersByTimeAsync(501);
  expect(await (await result).text()).toBe("fresh");
});

it("bounds cache maintenance and aborts a network request even if fetch ignores the signal", async () => {
  vi.useFakeTimers();
  const fetcher = vi.fn((_req: RequestInfo, _init: RequestInit) => stuck());
  vi.stubGlobal("fetch", fetcher);
  vi.stubGlobal("caches", { open: async () => ({ put: stuck, keys: stuck, delete: stuck }) });
  const cache = await openCache("test");
  const failed = Promise.all([
    cache.put(request, new Response()), cache.keys(), cache.delete(request), fetchAsset(request),
  ].map((work) => expect(work).rejects.toThrow("stalled")));
  await vi.advanceTimersByTimeAsync(8001);
  await failed;
  expect(fetcher.mock.calls[0]![1].signal?.aborted).toBe(true);
});

it("renews the body deadline only on actual bytes and aborts a stalled body", async () => {
  vi.useFakeTimers();
  let stream!: ReadableStreamDefaultController<Uint8Array>;
  const fetcher = vi.fn(async (_req: RequestInfo, _init: RequestInit) => new Response(
    new ReadableStream<Uint8Array>({ start(controller) { stream = controller; } }),
  ));
  vi.stubGlobal("fetch", fetcher);
  const progress = vi.fn();
  const result = await fetchAsset(request, progress);
  const signal = fetcher.mock.calls[0]![1].signal!;
  for (let i = 0; i < 3; i++) {
    await vi.advanceTimersByTimeAsync(5000);
    stream.enqueue(new Uint8Array([i]));
  }
  await vi.advanceTimersByTimeAsync(1);
  expect(signal.aborted).toBe(false);
  expect(progress).toHaveBeenCalledTimes(3);
  await vi.advanceTimersByTimeAsync(8000);
  expect(signal.aborted).toBe(true);
  stream.close();
  expect([...new Uint8Array(await result.arrayBuffer())]).toEqual([0, 1, 2]);
});
