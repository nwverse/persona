import { describe, expect, it } from "vitest";
import { commentBlock, parseCommentBlock } from "./comments";
import {
  addressOf, canvasFit, commandLine, DIRECT_IFRAME_SANDBOX, DIRECT_LOAD_TIMEOUT_MS, directOriginURL, editCommand, elementQuote,
  frameImageMime, frameLogicalSize, frameMatchesViewport, initialPreviewMode, keyMessage, localhostLink, modsOf, normalizeSelectOpen, parseBinary,
  parseDirectNav, parsePreviewGrant, parseUnreachableMessage, placeSelectPopup, prettyHTML, PREVIEW_MAX_DPR, PREVIEW_MAX_HEIGHT,
  PREVIEW_MAX_WIDTH, PREVIEW_MIN_SIDE, PREVIEW_ORIGIN_FEATURE, PREVIEW_RESIZE_DEBOUNCE_MS, previewOptions, previewPortKey,
  previewProblems, previewSocketURL, previewURLOrigin, previewViewportSize, remotePreviewSocketURL, safeExternal, samePreviewSize,
  stepSelectOption, toPage, type PickedElement, type PreviewServers,
} from "./preview";

const res: PreviewServers = {
  file: "/home/me/proj/.claude/launch.json",
  browser: "Google Chrome 131",
  servers: [
    { name: "web", port: 5173, command: ["npm", "run", "dev"], cwd: "/home/me/proj", listening: true, title: "Acme" },
    { name: "api", port: 8080, command: ["go", "run", "."], env: { PORT: "8080", MODE: "a b" }, listening: false },
    { name: "docs", port: 4000, url: "http://localhost:4000/guide?x=1#top", listening: false },
    { name: "staging", listening: false, problem: "not_local" },
  ],
};

describe("previewOptions", () => {
  it("lists the usable launch.json entries, then the agents' other ports", () => {
    const got = previewOptions(res, [{ port: 8080 }, { port: 3000, title: "Storybook" }]);
    expect(got.map((o) => [o.key, o.port, o.path, o.listening, o.from])).toEqual([
      ["launch:web", 5173, "/", true, "launch"],
      // an agent listens there: running, even if the probe missed it
      ["launch:api", 8080, "/", true, "launch"],
      ["launch:docs", 4000, "/guide?x=1#top", false, "launch"],
      ["port:3000", 3000, "/", true, "agent"],
    ]);
    expect(got[3].name).toBe("Storybook");
    expect(previewProblems(res).map((p) => p.name)).toEqual(["staging"]);
    expect(previewOptions(null, [])).toEqual([]);
  });

  it("shows the command as the node runs it", () => {
    expect(commandLine(previewOptions(res)[1])).toBe("env 'MODE=a b' 'PORT=8080' go run .");
    expect(commandLine({ command: ["npm", "run", "dev; rm -rf ~"] })).toBe("npm run 'dev; rm -rf ~'");
    expect(commandLine({ command: ["sh", "-c", "it's"] })).toBe(`sh -c 'it'\\''s'`);
  });
});

describe("the socket", () => {
  it("carries the port, the page and its size without placing a token in the query", () => {
    const u = new URL(previewSocketURL({ protocol: "https:", host: "hub.example.com" }, "mac 1", 5173, "/a b", { w: 800.4, h: 600, dpr: 2, mobile: true }));
    expect(u.protocol).toBe("wss:");
    expect(u.pathname).toBe("/api/v1/machines/mac%201/preview/connect");
    expect(Object.fromEntries(u.searchParams)).toEqual({ port: "5173", path: "/a b", w: "800", h: "600", dpr: "2", mobile: "1" });
    expect(new URL(previewSocketURL({ protocol: "http:", host: "h" }, "m", 1, "", { w: 1, h: 1, dpr: 1, mobile: false })).search).toBe("?port=1&path=%2F&w=1&h=1&dpr=1");
  });

  it("reads pictures and screenshots", () => {
    const frame = new Uint8Array([0x66, 0, 0, 0, 7, 1, 144, 2, 88, 0xff, 0xd8]).buffer;
    const f = parseBinary(frame);
    expect(f).toMatchObject({ kind: "frame", seq: 7, w: 400, h: 600 });
    expect(Array.from((f as { data: Uint8Array }).data)).toEqual([0xff, 0xd8]);
    expect(parseBinary(new Uint8Array([0x73, 0, 0, 0, 3, 0x89]).buffer)).toMatchObject({ kind: "shot", id: 3 });
    expect(parseBinary(new Uint8Array([0x78, 0, 0, 0, 0]).buffer)).toBeNull();
    expect(parseBinary(new Uint8Array([0x66, 1]).buffer)).toBeNull();
  });

  it("detects PNG and JPEG frames by magic bytes instead of assuming JPEG", () => {
    expect(frameImageMime(new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]))).toBe("image/png");
    expect(frameImageMime(new Uint8Array([0xff, 0xd8, 0xff, 0xe0]))).toBe("image/jpeg");
    expect(frameImageMime(new Uint8Array([0xff, 0xd8]))).toBeNull();
    expect(frameImageMime(new Uint8Array([0x89, 0x50, 0x4e]))).toBeNull();
    expect(frameImageMime(new Uint8Array([0x52, 0x49, 0x46, 0x46]))).toBeNull();
    expect(frameImageMime(new Uint8Array([]))).toBeNull();
  });

  it("computes high-DPI canvas display size and aligns desktop physical pixels without shrinking on 3x", () => {
    // 2x desktop: exact 1:1 CSS layout box
    expect(canvasFit({ w: 600.4, h: 800.7 }, { w: 600, h: 800 }, { mobile: false, dpr: 2 })).toEqual({ w: 600, h: 800, scale: 1 });
    // Fractional 1.5x desktop: CSS layout stays the requested logical viewport, independent of backing pixel rounding
    expect(canvasFit({ w: 543, h: 700 }, { w: 543, h: 700 }, { mobile: false, dpr: 1.5 })).toEqual({ w: 543, h: 700, scale: 1 });
    // 3x display with 2x-capped backing must keep full CSS layout size
    expect(canvasFit({ w: 600, h: 800 }, { w: 600, h: 800 }, { mobile: false, dpr: 3 })).toEqual({ w: 600, h: 800, scale: 1 });
    // Phone mode scales proportionally into panel area
    expect(canvasFit({ w: 300, h: 600 }, { w: 390, h: 844 }, { mobile: true, dpr: 2 })).toEqual({ w: 277, h: 600, scale: 600 / 844 });
    // A smaller panel shrinks proportionally; the box never depends on a transient frame/backing size
    expect(canvasFit({ w: 300, h: 600 }, { w: 600, h: 800 }, { mobile: false, dpr: 2 })).toEqual({ w: 300, h: 400, scale: 0.5 });
  });

  it("derives one clamped logical viewport for layout, resize messages and stale-frame rejection", () => {
    expect(PREVIEW_RESIZE_DEBOUNCE_MS).toBeGreaterThanOrEqual(200);
    expect(PREVIEW_RESIZE_DEBOUNCE_MS).toBeLessThanOrEqual(250);
    expect(previewViewportSize(null, false, 2)).toBeNull();
    expect(previewViewportSize({ w: 600.9, h: 800.2 }, false, 2)).toEqual({ w: 600, h: 800, dpr: 2, mobile: false });
    expect(previewViewportSize({ w: 10, h: 99999 }, false, 0.5)).toEqual({
      w: PREVIEW_MIN_SIDE, h: PREVIEW_MAX_HEIGHT, dpr: 1, mobile: false,
    });
    expect(previewViewportSize({ w: 99999, h: 10 }, false, 3)).toEqual({
      w: PREVIEW_MAX_WIDTH, h: PREVIEW_MIN_SIDE, dpr: PREVIEW_MAX_DPR, mobile: false,
    });
    expect(previewViewportSize({ w: 600, h: 800 }, true, 2)).toEqual({ w: 390, h: 844, dpr: 2, mobile: true });

    expect(samePreviewSize({ w: 600, h: 800, dpr: 2, mobile: false }, { w: 600, h: 800, dpr: 2, mobile: false })).toBe(true);
    expect(samePreviewSize({ w: 600, h: 800, dpr: 2, mobile: false }, { w: 600, h: 800, dpr: 2, mobile: true })).toBe(false);
    expect(samePreviewSize({ w: 600, h: 800, dpr: 2, mobile: false }, { w: 601, h: 800, dpr: 2, mobile: false })).toBe(false);

    expect(frameMatchesViewport({ w: 600, h: 800 }, { w: 600, h: 800 })).toBe(true);
    expect(frameMatchesViewport({ w: 1200, h: 1600 }, { w: 600, h: 800 })).toBe(false);
    expect(frameMatchesViewport({ w: 600, h: 800 }, null)).toBe(true);
  });

  it("accepts legacy physical-pixel frame headers from pre-change nodes and normalizes them to the logical viewport", () => {
    const viewport = { w: 600, h: 800, dpr: 2 };
    // Current nodes: exact logical CSS dimensions.
    expect(frameLogicalSize({ w: 600, h: 800 }, viewport)).toEqual({ w: 600, h: 800 });
    // Pre-change nodes: Math.round(size * dpr) physical pixel headers on high-DPI displays.
    expect(frameLogicalSize({ w: 1200, h: 1600 }, viewport)).toEqual({ w: 600, h: 800 });
    expect(frameMatchesViewport({ w: 1200, h: 1600 }, viewport)).toBe(true);
    expect(frameLogicalSize({ w: 390 * 2, h: 844 * 2 }, { w: 390, h: 844, dpr: 2, mobile: true })).toEqual({ w: 390, h: 844 });
    // Fractional DPR physical dimensions round the same way the socket URL rounds the logical size and allow the
    // same +/-1 px screencast metadata rounding as the node's own viewport check.
    expect(frameLogicalSize({ w: 815, h: 1050 }, { w: 543, h: 700, dpr: 1.5 })).toEqual({ w: 543, h: 700 });
    expect(frameLogicalSize({ w: 814, h: 1049 }, { w: 543, h: 700, dpr: 1.5 })).toEqual({ w: 543, h: 700 });
    expect(frameLogicalSize({ w: 816, h: 1051 }, { w: 543, h: 700, dpr: 1.5 })).toEqual({ w: 543, h: 700 });
    // dpr 1.25: 640 * 1.25 = 800; 333 * 1.25 = 416.25 -> 416. +/-1 is accepted, 2 px off is stale.
    const dpr125 = { w: 640, h: 333, dpr: 1.25 };
    expect(frameLogicalSize({ w: 800, h: 416 }, dpr125)).toEqual({ w: 640, h: 333 });
    expect(frameLogicalSize({ w: 799, h: 415 }, dpr125)).toEqual({ w: 640, h: 333 });
    expect(frameLogicalSize({ w: 801, h: 417 }, dpr125)).toEqual({ w: 640, h: 333 });
    expect(frameLogicalSize({ w: 798, h: 416 }, dpr125)).toBeNull();
    expect(frameLogicalSize({ w: 800, h: 418 }, dpr125)).toBeNull();
    // dpr 1.333: 666 * 1.333 = 887.778 -> 888; 333 * 1.333 = 443.889 -> 444.
    const dpr1333 = { w: 666, h: 333, dpr: 1.333 };
    expect(frameLogicalSize({ w: 888, h: 444 }, dpr1333)).toEqual({ w: 666, h: 333 });
    expect(frameLogicalSize({ w: 887, h: 443 }, dpr1333)).toEqual({ w: 666, h: 333 });
    expect(frameLogicalSize({ w: 889, h: 445 }, dpr1333)).toEqual({ w: 666, h: 333 });
    expect(frameLogicalSize({ w: 886, h: 444 }, dpr1333)).toBeNull();
    expect(frameLogicalSize({ w: 888, h: 446 }, dpr1333)).toBeNull();
    // Physical headers are not accepted when the requested DPR is 1.
    expect(frameLogicalSize({ w: 1200, h: 1600 }, { w: 600, h: 800, dpr: 1 })).toBeNull();
    // The +/-1 tolerance is only for the legacy physical branch; logical headers stay exact.
    expect(frameLogicalSize({ w: 601, h: 800 }, viewport)).toBeNull();
    // Genuinely stale dimensions from a previous viewport still fail closed (more than 1 px off).
    expect(frameLogicalSize({ w: 1000, h: 1400 }, viewport)).toBeNull();
    expect(frameLogicalSize({ w: 600, h: 801 }, viewport)).toBeNull();
    expect(frameLogicalSize({ w: 1200, h: 1602 }, viewport)).toBeNull();
    expect(frameLogicalSize({ w: 1202, h: 1600 }, viewport)).toBeNull();
    expect(frameLogicalSize({ w: 1198, h: 1600 }, viewport)).toBeNull();
    expect(frameLogicalSize({ w: 1200, h: 1600 }, { w: 500, h: 700, dpr: 2 })).toBeNull();
    // Without a viewport the frame's own dimensions are the logical size (as before).
    expect(frameLogicalSize({ w: 640, h: 480 }, null)).toEqual({ w: 640, h: 480 });
  });

  it("normalizes, positions, and navigates select_open popups", () => {
    const long = "x".repeat(260);
    const norm = normalizeSelectOpen({
      id: 3,
      rect: { x: 10, y: 20, w: 150, h: 32 },
      selected: 0,
      options: [{ index: 0, label: long, group: long }],
    });
    expect(norm?.options[0].label).toHaveLength(200);
    expect(norm?.options[0].group).toHaveLength(200);
    expect(normalizeSelectOpen({ id: 0, rect: { x: 0, y: 0, w: 10, h: 10 }, selected: -1, options: [] })).toBeNull();

    // Below when space permits, flips above when near bottom
    const below = placeSelectPopup({ x: 20, y: 100, w: 200, h: 36 }, { w: 600, h: 800 }, { left: 0, top: 0, w: 600, h: 800 }, { w: 600, h: 800 }, 160);
    expect(below.placement).toBe("bottom");
    expect(below.top).toBeGreaterThanOrEqual(136);
    expect(below.minWidth).toBeGreaterThanOrEqual(200);

    const above = placeSelectPopup({ x: 20, y: 740, w: 200, h: 36 }, { w: 600, h: 800 }, { left: 0, top: 0, w: 600, h: 800 }, { w: 600, h: 800 }, 160);
    expect(above.placement).toBe("top");
    expect(above.top + 160).toBeLessThanOrEqual(740);

    const opts = [{ index: 0, label: "A" }, { index: 1, label: "B", disabled: true }, { index: 2, label: "C" }];
    expect(stepSelectOption(opts, 0, 1)).toBe(2);
    expect(stepSelectOption(opts, 2, 1)).toBe(2);
    expect(stepSelectOption(opts, 2, -1)).toBe(0);
    expect(stepSelectOption(opts, 0, -1)).toBe(0);
  });
});

describe("input", () => {
  const key = { key: "a", code: "KeyA", keyCode: 65, location: 0, repeat: false, isComposing: false, altKey: false, ctrlKey: false, metaKey: false, shiftKey: false };

  it("counts modifiers the way the browser on the computer does", () => {
    expect(modsOf({ altKey: true, ctrlKey: true, metaKey: true, shiftKey: true })).toBe(15);
    expect(modsOf({ altKey: false, ctrlKey: false, metaKey: false, shiftKey: true })).toBe(8);
  });

  it("maps a point on the picture to the page", () => {
    const rect = { left: 100, top: 50, width: 200, height: 100 };
    expect(toPage(200, 100, rect, { w: 800, h: 400 })).toEqual({ x: 400, y: 200 });
    expect(toPage(0, 0, rect, { w: 800, h: 400 })).toEqual({ x: 0, y: 0 });
    expect(toPage(9999, 9999, rect, { w: 800, h: 400 })).toEqual({ x: 800, y: 400 });
    // Phone mode: the scaled CSS box maps exactly onto the logical 390x844 page.
    const phoneRect = { left: 10, top: 20, width: 369, height: 800 };
    expect(toPage(194.5, 420, phoneRect, { w: 390, h: 844 })).toEqual({ x: 195, y: 422 });
    expect(toPage(10, 20, phoneRect, { w: 390, h: 844 })).toEqual({ x: 0, y: 0 });
    expect(toPage(379, 820, phoneRect, { w: 390, h: 844 })).toEqual({ x: 390, y: 844 });
  });

  it("sends characters with their text, other keys without", () => {
    expect(keyMessage(key, "down")).toEqual({ t: "key", type: "down", key: "a", code: "KeyA", key_code: 65, mods: 0, location: 0, text: "a" });
    expect(keyMessage(key, "up")).not.toHaveProperty("text");
    expect(keyMessage({ ...key, key: "Enter", code: "Enter", keyCode: 13 }, "down")).toMatchObject({ text: "\r" });
    expect(keyMessage({ ...key, key: "Backspace", code: "Backspace", keyCode: 8 }, "down")).not.toHaveProperty("text");
    expect(keyMessage({ ...key, ctrlKey: true }, "down")).toMatchObject({ mods: 2 });
    expect(keyMessage({ ...key, ctrlKey: true }, "down")).not.toHaveProperty("text");
    expect(keyMessage({ ...key, key: "😀" }, "down")).toMatchObject({ text: "😀" });
    // an input method at work: its text comes when it is done
    expect(keyMessage({ ...key, isComposing: true }, "down")).toBeNull();
    expect(keyMessage({ ...key, key: "Process" }, "down")).toBeNull();
    expect(keyMessage({ ...key, repeat: true }, "down")).toMatchObject({ repeat: true });
  });

  it("turns editing shortcuts into the page's commands", () => {
    const k = (key: string, m: Partial<typeof keyMod> = {}) => ({ ...keyMod, key, ...m });
    const keyMod = { key: "", altKey: false, ctrlKey: false, metaKey: false, shiftKey: false };
    expect(editCommand(k("a", { metaKey: true }), true)).toBe("selectAll");
    expect(editCommand(k("a", { ctrlKey: true }), true)).toBeNull(); // Ctrl+A on a Mac is the line's start
    expect(editCommand(k("A", { ctrlKey: true }), false)).toBe("selectAll");
    expect(editCommand(k("c", { metaKey: true }), true)).toBe("copy");
    expect(editCommand(k("x", { ctrlKey: true }), false)).toBe("cut");
    expect(editCommand(k("z", { metaKey: true }), true)).toBe("undo");
    expect(editCommand(k("z", { metaKey: true, shiftKey: true }), true)).toBe("redo");
    expect(editCommand(k("y", { ctrlKey: true }), false)).toBe("redo");
    expect(editCommand(k("v", { metaKey: true }), true)).toBeNull(); // the paste event brings it
    expect(editCommand(k("a"), true)).toBeNull();
  });
});

describe("addresses", () => {
  it("shows a path on the server previewed, the whole address elsewhere", () => {
    expect(addressOf("http://localhost:5173/settings?tab=1#a", 5173)).toBe("/settings?tab=1#a");
    expect(addressOf("http://127.0.0.1:5173/", 5173)).toBe("/");
    expect(addressOf("http://localhost:3000/x", 5173)).toBe("http://localhost:3000/x");
    expect(addressOf("about:blank", 5173)).toBe("about:blank");
  });

  it("opens only web addresses in a new tab", () => {
    expect(safeExternal("https://example.com/a")).toBe("https://example.com/a");
    expect(safeExternal("https://example.com/a?email=me@example.com")).toBe("https://example.com/a?email=me@example.com");
    expect(safeExternal("https://good.example@evil.example/a")).toBeNull();
    expect(safeExternal("http://me:pw@example.com/a")).toBeNull();
    expect(safeExternal("https:/admin")).toBeNull();
    expect(safeExternal("https://@evil.example/a")).toBeNull();
    expect(safeExternal("https://good.example\\@evil.example/a")).toBeNull();
    expect(safeExternal("https://example.com/\x00a")).toBeNull();
    expect(safeExternal("javascript:alert(1)")).toBeNull();
    expect(safeExternal("data:text/html,x")).toBeNull();
    expect(safeExternal("file:///etc/passwd")).toBeNull();
    expect(safeExternal("not a url")).toBeNull();
  });

  it("knows a reply's localhost link", () => {
    expect(localhostLink("http://localhost:5173/x?y#z")).toEqual({ port: 5173, path: "/x?y#z" });
    expect(localhostLink("localhost:3000")).toEqual({ port: 3000, path: "/" });
    expect(localhostLink("https://app.localhost:8443/")).toEqual({ port: 8443, path: "/" });
    expect(localhostLink("http://127.0.0.1:8000/")).toEqual({ port: 8000, path: "/" });
    expect(localhostLink("http://[::1]:9000/")).toEqual({ port: 9000, path: "/" });
    expect(localhostLink("http://0.0.0.0:4000/")).toEqual({ port: 4000, path: "/" });
    expect(localhostLink("http://localhost/")).toBeNull();
    expect(localhostLink("https://example.com:5173/")).toBeNull();
    expect(localhostLink("http://192.0.2.4:5173/")).toBeNull();
    expect(localhostLink("ftp://localhost:21/")).toBeNull();
  });
});

describe("a picked element as a comment", () => {
  const el: PickedElement = {
    selector: "main > form > button.save",
    tag: "button",
    text: "  Save   changes ",
    html: '<button class="save" type="submit"><span class="icon"></span><span>Save changes</span></button>',
    component: "SaveButton",
    source: { file: "/home/me/proj/src/components/SaveButton.tsx", line: 12 },
    url: "http://localhost:5173/settings",
  };
  const at = { mid: "mac", sid: "s1", cwd: "/home/me/proj", port: 5173 };

  it("carries the page, the element, its component and HTML, and reads back", () => {
    const q = elementQuote(el, at);
    expect(q.comment?.element).toEqual({
      url: "http://localhost:5173/settings", selector: "main > form > button.save", component: "SaveButton", source: "src/components/SaveButton.tsx:12",
      text: "Save   changes", omitted: 0, mid: "mac", sid: "s1", cwd: "/home/me/proj", port: 5173,
    });
    const block = commentBlock({ ...q, comment: { ...q.comment!, body: "Make it primary" } }, 2);
    expect(block).toBe(
      [
        "Element comment 2",
        "Page: http://localhost:5173/settings",
        "Element: main > form > button.save",
        "Component: SaveButton (src/components/SaveButton.tsx:12)",
        "Text: Save changes",
        "```html",
        '<button class="save" type="submit"><span class="icon"></span><span>Save changes</span></button>',
        "```",
        "",
        "Make it primary",
      ].join("\n"),
    );
    const back = parseCommentBlock(block);
    expect(back?.comment?.body).toBe("Make it primary");
    expect(back?.comment?.element).toMatchObject({ url: el.url, selector: el.selector, component: "SaveButton", source: "src/components/SaveButton.tsx:12", text: "Save changes" });
    expect(back?.text).toBe(q.text);
  });

  it("cuts long HTML and says so", () => {
    const long = { ...el, html: Array.from({ length: 80 }, (_, i) => `<li>${i}</li>`).join("\n"), component: "", source: null };
    const q = elementQuote(long, at);
    expect(q.text.split("\n")).toHaveLength(60);
    expect(q.comment?.element?.omitted).toBe(20);
    const block = commentBlock(q, 1);
    expect(block).toContain("Truncated: the first 60 of 80 lines");
    expect(block).not.toContain("Component:");
    expect(parseCommentBlock(block)?.comment?.element?.omitted).toBe(20);
  });

  it("puts a long one-line HTML a tag a line", () => {
    expect(prettyHTML("<a>x</a>")).toBe("<a>x</a>");
    expect(prettyHTML(`<div>${"<p>x</p>".repeat(20)}</div>`).split("\n")).toHaveLength(22);
  });
});

describe("isolated preview origin helpers", () => {
  it("defines feature flag, safe iframe sandbox without top navigation, and bounded load timeout", () => {
    expect(PREVIEW_ORIGIN_FEATURE).toBe("preview_origin");
    const tokens = DIRECT_IFRAME_SANDBOX.split(/\s+/);
    expect(tokens).toContain("allow-scripts");
    expect(tokens).toContain("allow-same-origin");
    expect(tokens.some((tok) => tok.startsWith("allow-top-navigation"))).toBe(false);
    expect(DIRECT_LOAD_TIMEOUT_MS).toBeGreaterThanOrEqual(5_000);
    expect(DIRECT_LOAD_TIMEOUT_MS).toBeLessThanOrEqual(30_000);
  });

  it("picks direct mode only when preview_origin is advertised and not fallen back or overridden", () => {
    expect(initialPreviewMode({ hasPreviewOrigin: false, rememberedFallback: false })).toBe("stream");
    expect(initialPreviewMode({ hasPreviewOrigin: false, rememberedFallback: false, manualChoice: "direct" })).toBe("stream");
    expect(initialPreviewMode({ hasPreviewOrigin: true, rememberedFallback: false })).toBe("direct");
    expect(initialPreviewMode({ hasPreviewOrigin: true, rememberedFallback: true })).toBe("stream");
    expect(initialPreviewMode({ hasPreviewOrigin: true, rememberedFallback: true, manualChoice: "direct" })).toBe("direct");
    expect(initialPreviewMode({ hasPreviewOrigin: true, rememberedFallback: false, manualChoice: "stream" })).toBe("stream");
    expect(previewPortKey("mac1", 5173)).toBe("mac1:5173");
  });

  it("validates preview grant responses and resolves same-origin navigation URLs safely", () => {
    expect(parsePreviewGrant({
      url: "https://p-abc.preview.example.test/__persona_preview_auth?code=123",
      origin: "https://p-abc.preview.example.test",
      expires_at: "2026-11-28T12:00:00Z",
    })).toEqual({
      url: "https://p-abc.preview.example.test/__persona_preview_auth?code=123",
      origin: "https://p-abc.preview.example.test",
      expires_at: "2026-11-28T12:00:00Z",
    });
    expect(parsePreviewGrant({ url: "https://other.example.test/", origin: "https://p-abc.preview.example.test" })).toBeNull();
    expect(parsePreviewGrant({ url: "javascript:alert(1)", origin: "https://p-abc.preview.example.test" })).toBeNull();
    expect(parsePreviewGrant(null)).toBeNull();

    expect(directOriginURL("https://p-abc.preview.example.test", "/settings?tab=1#top")).toBe("https://p-abc.preview.example.test/settings?tab=1#top");
    expect(directOriginURL("https://p-abc.preview.example.test", "//evil.example.test/a")).toBeNull();
    expect(directOriginURL("https://p-abc.preview.example.test", "https://evil.example.test/a")).toBeNull();
  });

  it("accepts unreachable postMessages only when both origin and source window match", () => {
    const iframeWin = { id: "iframe-win" };
    const otherWin = { id: "other-win" };
    const origin = "https://p-abc.preview.example.test";
    expect(parseUnreachableMessage({ origin, source: iframeWin, data: { persona_preview: "unreachable", code: "port_gone" } }, origin, iframeWin)).toEqual({ code: "port_gone" });
    expect(parseUnreachableMessage({ origin: "https://evil.example.test", source: iframeWin, data: { persona_preview: "unreachable", code: "port_gone" } }, origin, iframeWin)).toBeNull();
    expect(parseUnreachableMessage({ origin, source: otherWin, data: { persona_preview: "unreachable", code: "port_gone" } }, origin, iframeWin)).toBeNull();
    expect(parseUnreachableMessage({ origin, source: null, data: { persona_preview: "unreachable", code: "port_gone" } }, origin, iframeWin)).toBeNull();
    expect(parseUnreachableMessage({ origin, source: iframeWin, data: { persona_preview: "other", code: "port_gone" } }, origin, iframeWin)).toBeNull();
    expect(parseUnreachableMessage({ origin, source: iframeWin, data: { persona_preview: "unreachable", code: "" } }, origin, iframeWin)).toBeNull();
    expect(parseUnreachableMessage({ origin, source: iframeWin, data: "unreachable" }, origin, iframeWin)).toBeNull();
  });

  it("parses direct address bar targets into same-port path, other-port re-grant, or external URL", () => {
    expect(parseDirectNav("/settings?tab=1#a", 5173)).toEqual({ kind: "same_port", path: "/settings?tab=1#a" });
    expect(parseDirectNav("http://localhost:5173/notes", 5173)).toEqual({ kind: "same_port", path: "/notes" });
    expect(parseDirectNav("localhost:6006/story?x=1", 5173)).toEqual({ kind: "other_port", port: 6006, path: "/story?x=1" });
    expect(parseDirectNav("http://studio.local:3000/app", 5173, ["studio"])).toEqual({ kind: "other_port", port: 3000, path: "/app" });
    expect(parseDirectNav("https://docs.example.com/notes/api", 5173)).toEqual({ kind: "external", url: "https://docs.example.com/notes/api" });
    expect(parseDirectNav("//evil.example.com/x", 5173)).toEqual({ kind: "invalid" });
    expect(parseDirectNav("javascript:alert(1)", 5173)).toEqual({ kind: "invalid" });
    expect(parseDirectNav("   ", 5173)).toEqual({ kind: "invalid" });
  });
});

describe("remote URL preview socket", () => {
  it("addresses /preview/connect with url and optional allow_private_network", () => {
    const size = { w: 800, h: 600, dpr: 2, mobile: false };
    const strict = new URL(remotePreviewSocketURL({ protocol: "https:", host: "hub.example" }, "m 1", "https://example.com/a?b=1#c", false, size));
    expect(strict.pathname).toBe("/api/v1/machines/m%201/preview/connect");
    expect(strict.protocol).toBe("wss:");
    expect(strict.searchParams.get("url")).toBe("https://example.com/a?b=1#c");
    expect(strict.searchParams.get("allow_private_network")).toBeNull();
    expect(strict.searchParams.get("port")).toBeNull();
    expect(strict.searchParams.get("w")).toBe("800");

    const allowed = new URL(remotePreviewSocketURL({ protocol: "http:", host: "localhost:3000" }, "m1", "http://127.0.0.1:8080/", true, { ...size, mobile: true }));
    expect(allowed.protocol).toBe("ws:");
    expect(allowed.searchParams.get("allow_private_network")).toBe("1");
    expect(allowed.searchParams.get("mobile")).toBe("1");
    expect(allowed.searchParams.get("url")).toBe("http://127.0.0.1:8080/");
  });

  it("shows only the safe origin of an http(s) URL", () => {
    expect(previewURLOrigin("https://user:pass@example.com:8443/a?b=1#c")).toBe("https://example.com:8443");
    expect(previewURLOrigin(" http://example.com/ ")).toBe("http://example.com");
    expect(previewURLOrigin("javascript:alert(1)")).toBeNull();
    expect(previewURLOrigin("file:///etc/passwd")).toBeNull();
    expect(previewURLOrigin("not a url")).toBeNull();
  });
});
