import type { Locator, Page } from "@playwright/test";
import { expect, test } from "./fixtures/mock-hub";
import { openTerminal, READY_TEXT, routeTerminal, terminalPath } from "./fixtures/terminal-fixture";
import { terminalPixels } from "./fixtures/terminal-webgl-pixels";
import { activeWebglId, expectWebgl, installWebglProbe, loseWebgl, sampleWebgl } from "./fixtures/terminal-webgl-probe";

const ESC = "\x1b";
const ST = `${ESC}\\`;
const SWATCH = [255, 0, 170] as const;
const SIXEL = `${ESC}Pq#0;2;100;0;0!60~-!60~${ST}`;
// 16 × 12 RGB PNG, all pixels the test swatch color.
const PNG = "iVBORw0KGgoAAAANSUhEUgAAABAAAAAMCAIAAADkharWAAAAFUlEQVR4nGP4z7CKJMQwqmFUA3YEAGf+PtAmZ1wNAAAAAElFTkSuQmCC";
const OSC_PNG = `${ESC}]1337;File=inline=1;size=78:${PNG}${ST}`;
const IMAGE_CHUNK = /\/(?:terminal-image|addon-image|image-addon|inline-image|sixel)[^/]*\.(?:js|wasm)$/i;

// The pane passthrough gate excludes both image protocols. Paint a controlled 2D overlay to exercise the
// renderer lifecycle independently of image decoding. Append it above the GL canvas just as ImageRenderer can.
async function installPaintedOverlay(page: Page): Promise<void> {
  await page.addInitScript((swatch) => {
    const append = Node.prototype.appendChild;
    const overlays = new WeakMap<Element, HTMLCanvasElement>();
    Node.prototype.appendChild = function <T extends Node>(this: Node, child: T): T {
      const result = append.call(this, child) as T;
      if (!(this instanceof Element) || !this.matches(".xterm-screen")
        || !(child instanceof HTMLCanvasElement) || !window.terminalWebglProbe.id(child)) {
        return result;
      }
      let overlay = overlays.get(this);
      if (!overlay) {
        overlay = document.createElement("canvas");
        overlay.className = "xterm-image-layer";
        overlay.dataset.testOverlay = "true";
        overlay.width = 24;
        overlay.height = 16;
        Object.assign(overlay.style, { position: "absolute", left: "4px", top: "28px", zIndex: "3", pointerEvents: "none" });
        const context = overlay.getContext("2d")!;
        context.fillStyle = `rgb(${swatch.join(",")})`;
        context.fillRect(0, 0, overlay.width, overlay.height);
        overlays.set(this, overlay);
      }
      append.call(this, overlay);
      return result;
    };
  }, SWATCH);
}

async function swatchPixels(screen: Locator): Promise<number> {
  const png = (await terminalPixels(screen, 85, 55)).toString("base64");
  return screen.page().evaluate(async ({ png, swatch }) => {
    const data = Uint8Array.from(atob(png), (char) => char.charCodeAt(0));
    const bitmap = await createImageBitmap(new Blob([data], { type: "image/png" }));
    const drawing = new OffscreenCanvas(bitmap.width, bitmap.height).getContext("2d")!;
    drawing.drawImage(bitmap, 0, 0);
    bitmap.close();
    const { data: pixels } = drawing.getImageData(0, 0, drawing.canvas.width, drawing.canvas.height);
    let count = 0;
    for (let i = 0; i < pixels.length; i += 4) {
      if (pixels[i] === swatch[0] && pixels[i + 1] === swatch[1] && pixels[i + 2] === swatch[2]) count++;
    }
    return count;
  }, { png, swatch: SWATCH });
}

test("a painted 2D overlay above the GPU canvas survives Full View context loss, DOM fallback and reparenting", async ({ page, openApp }) => {
  await installWebglProbe(page);
  await installPaintedOverlay(page);
  const { hub } = await openTerminal(openApp, { mode: "full", frame: READY_TEXT });
  const terminal = page.locator(".xterm:visible");
  const screen = terminal.locator(".xterm-screen");
  const overlay = screen.locator("canvas[data-test-overlay]");
  await expectWebgl(terminal);
  await expect.poll(() => swatchPixels(screen)).toBeGreaterThan(250);
  const original = await overlay.elementHandle();

  await loseWebgl(terminal, READY_TEXT, true);
  await expect.poll(async () => (await sampleWebgl(page)).contexts.map(({ lost }) => lost)).toEqual([true, true, true]);
  expect(await activeWebglId(terminal)).toBeUndefined();
  await expect(terminal.locator(".xterm-rows")).toContainText(READY_TEXT);
  expect(await overlay.evaluate((canvas, expected) => canvas === expected, original)).toBe(true);
  await expect.poll(() => swatchPixels(screen)).toBeGreaterThan(250);

  const nextPane = "pane:w1:p2";
  await routeTerminal(page, terminalPath("full", "demo", nextPane));
  await expect.poll(() => hub.messages).toContainEqual(expect.objectContaining({ type: "herdr_focus", session_id: nextPane }));
  expect(await overlay.evaluate((canvas, expected) => canvas === expected, original)).toBe(true);
  await expect.poll(() => swatchPixels(screen)).toBeGreaterThan(250);
  expect(hub.messages.filter(({ type }) => type === "herdr_open")).toHaveLength(1);
  await original?.dispose();
});

test("default Full View ignores unverified graphics bytes and keeps text, cursor, ACK and network behavior", async ({ page, openApp, baseURL }) => {
  const requests: URL[] = [];
  page.on("request", (request) => requests.push(new URL(request.url())));
  const { hub } = await openTerminal(openApp, { mode: "full", renderer: "standard", frame: READY_TEXT });
  const terminal = page.locator(".xterm:visible");
  const rows = terminal.locator(".xterm-rows");
  const acknowledged = () => Number(hub.messages.filter(({ type }) => type === "herdr_ack").at(-1)?.bytes ?? 0);
  await expect(rows).toContainText(READY_TEXT);
  await expect.poll(acknowledged).toBeGreaterThan(0);

  const before = acknowledged();
  const oversized = `${ESC}Pq${"?".repeat((1 << 20) + 1)}${ST}`;
  const external = "https://example.invalid/terminal-swatch.png";
  const malformed = `${ESC}]1337;File=inline=1;name=${external}:${external}${ST}`;
  const after = "Text after image escapes";
  const wire = SIXEL + OSC_PNG + oversized + malformed + (SIXEL + OSC_PNG).repeat(6)
    + `\r\n${after}${ESC}[?25h`;
  // The production relay caps one herdr_data frame at 32 KiB.
  for (let offset = 0; offset < wire.length; offset += 16 << 10) hub.write(wire.slice(offset, offset + (16 << 10)));
  await expect(rows).toContainText(after);
  await expect(rows.locator(".xterm-cursor")).toBeVisible();
  await expect.poll(acknowledged).toBe(before + Buffer.byteLength(wire));
  await terminal.locator("textarea").press("q");
  await expect.poll(() => hub.messages).toContainEqual(expect.objectContaining({ type: "herdr_input", data: "q" }));

  const alternate = "Alternate screen text";
  const enterAlternate = `${ESC}[?1049h${SIXEL}${OSC_PNG}${alternate}`;
  const clear = `${ESC}[2J${ESC}[H`;
  const leaveAlternate = `${ESC}[?1049l`;
  hub.write(enterAlternate);
  await expect(rows).toContainText(alternate);
  await expect(rows).not.toContainText(after);
  await expect(terminal.locator(".xterm-image-layer")).toHaveCount(0);
  hub.write(clear);
  await expect(rows).not.toContainText(alternate);
  hub.write(leaveAlternate);
  await expect(rows).toContainText(after);
  await expect.poll(acknowledged).toBe(before + Buffer.byteLength(wire + enterAlternate + clear + leaveAlternate));

  await expect(terminal.locator(".xterm-image-layer")).toHaveCount(0);
  expect(await swatchPixels(terminal.locator(".xterm-screen"))).toBe(0);
  expect(requests.filter(({ pathname }) => IMAGE_CHUNK.test(pathname))).toEqual([]);
  expect(requests.filter(({ origin, protocol }) => /^https?:$/.test(protocol) && origin !== baseURL)).toEqual([]);
});
