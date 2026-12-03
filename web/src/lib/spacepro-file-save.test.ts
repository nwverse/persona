// @vitest-environment jsdom
// @vitest-environment-options {"url":"http://p-0123456789abcdef0123456789abcdef.persona.localhost:32123/work"}
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { installSpaceProFileSave, workspaceDownloadName, workspaceDownloadURL } from "./spacepro-file-save";

type Item = { op: string; id: string; data?: string; name?: string; bytes?: number; mime?: string };
const items: Item[] = [];
let replyTo: (item: Item) => void;
const bridge = { onmessage: null as ((event: MessageEvent<string>) => void) | null, postMessage(message: string) {
  const item: Item = JSON.parse(message); items.push(item); queueMicrotask(() => replyTo(item));
} };
const reply = (item: Item, status: string) => bridge.onmessage?.(new MessageEvent("message", { data: JSON.stringify({ id: item.id, status }) }));
function click(href: string, name: string, detached = false) {
  const a = document.createElement("a"); a.href = href; a.download = name;
  if (!detached) document.body.append(a);
  a.click();
}

describe("PICO Save As", () => {
  beforeAll(() => { window.personaSpaceProSave = bridge; installSpaceProFileSave(); });
  beforeEach(() => {
    items.length = 0;
    replyTo = (item) => { if (item.op === "begin" || item.op === "chunk") reply(item, "ready"); if (item.op === "finish") reply(item, "saved"); };
  });
  afterEach(() => { document.body.replaceChildren(); vi.unstubAllGlobals(); });

  it("streams same-origin file data with its Chinese server filename and bounded chunks", async () => {
    const raw = new TextEncoder().encode("一次文件下载。\n".repeat(8000));
    const fetcher = vi.fn(async () => new Response(raw, { headers: { "Content-Type": "text/plain", "Content-Disposition": `attachment; filename*=UTF-8''${encodeURIComponent("原始说明.txt")}` } }));
    vi.stubGlobal("fetch", fetcher);
    click("/api/m/test/file/download", "");
    await vi.waitFor(() => expect(items.at(-1)?.op).toBe("finish"));
    const chunks = items.filter((i) => i.op === "chunk").map((i) => Buffer.from(i.data!, "base64"));
    expect(Math.max(...chunks.map((c) => c.length))).toBeLessThanOrEqual(32768);
    expect(Buffer.concat(chunks).equals(Buffer.from(raw))).toBe(true);
    expect(items[0]).toMatchObject({ name: "原始说明.txt", mime: "text/plain" });
    expect(items.at(-1)?.bytes).toBe(raw.length);
    expect(fetcher).toHaveBeenCalledWith(`${location.origin}/api/m/test/file/download`, expect.objectContaining({ mode: "same-origin", redirect: "error" }));
  });

  it("opens a detached image export before its blob URL is revoked", async () => {
    const name = "附件图片.png";
    const png = Uint8Array.from(Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+iQFoAAAAASUVORK5CYII=", "base64"));
    const fetcher = vi.fn(async () => new Response(png, { headers: { "Content-Type": "image/png" } }));
    vi.stubGlobal("fetch", fetcher);
    click(`blob:${location.origin}/photo`, name, true);
    expect(fetcher).toHaveBeenCalledOnce();
    await vi.waitFor(() => expect(items.at(-1)?.op).toBe("finish"));
    expect(Buffer.from(items.find((i) => i.op === "chunk")!.data!, "base64").equals(Buffer.from(png))).toBe(true);
    expect(items[0]).toMatchObject({ name, mime: "image/png" });
    expect(items.at(-1)?.bytes).toBe(png.length);
  });

  it("drops outside origins and file URLs before any request or browser save", async () => {
    const fetcher = vi.fn(); vi.stubGlobal("fetch", fetcher);
    for (const url of ["file:///tmp/test", "data:text/html,x", "https://outside.example/pic", "blob:https://outside.example/file", `http://name@${location.host}/x`]) {
      expect(workspaceDownloadURL(url, location.origin)).toBeNull(); click(url, "外源.txt", true);
    }
    await Promise.resolve(); expect(fetcher).not.toHaveBeenCalled(); expect(items).toHaveLength(0);
  });

  it("releases the active transfer on system cancel and on navigation while a chunk is pending", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("中文")));
    replyTo = (item) => { if (item.op === "begin") reply(item, "cancel"); };
    click("/download", "取消.txt");
    await vi.waitFor(() => expect(items.at(-1)?.op).toBe("cancel"));
    expect(items.some((i) => i.op === "chunk")).toBe(false);
    items.length = 0;
    replyTo = (item) => { if (item.op === "begin") reply(item, "ready"); else if (item.op === "chunk") window.dispatchEvent(new PopStateEvent("popstate")); };
    click("/download", "换页.txt");
    await vi.waitFor(() => expect(items.at(-1)?.op).toBe("cancel"));
    expect(items.some((i) => i.op === "finish")).toBe(false);
  });

  it("keeps the explicit original name and decodes ordinary and RFC 5987 filename headers", () => {
    const url = new URL("/original/%E8%AF%B4%E6%98%8E.txt", location.href);
    expect(workspaceDownloadName("界面名.txt", 'attachment; filename="a"', url)).toBe("界面名.txt");
    expect(workspaceDownloadName("", 'attachment; filename="notes.txt"', url)).toBe("notes.txt");
    expect(workspaceDownloadName("", null, url)).toBe("说明.txt");
  });
});
