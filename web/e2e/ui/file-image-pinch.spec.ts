import { AGENT_SESSION, MACHINE, MAIN_SESSION, expect, test, type OpenAppFn } from "./fixtures/mock-hub";
import { turnWheel } from "./helpers/wheel";

// #23169: a trackpad pinch (ctrl + wheel in Chromium) on an image in the file workbench zooms the picture, not the page;
// a plain wheel at fit still scrolls, a drag or a scroll moves the zoomed picture and a double click goes back to fit. The
// full-screen viewer takes the same gestures (#42282).
const folder = "/demo/designs";
const file = "board.svg";
const svg =
  '<svg xmlns="http://www.w3.org/2000/svg" width="600" height="400" viewBox="0 0 600 400">' +
  '<rect width="600" height="400" fill="#3b82f6"/><circle cx="300" cy="200" r="120" fill="#f59e0b"/>' +
  '<rect x="40" y="40" width="120" height="80" fill="#10b981"/></svg>';
const session = { ...AGENT_SESSION, cwd: folder };
const api = `/api/v1/machines/${MACHINE.id}`;

async function openImage(openApp: OpenAppFn, theme: "light" | "dark") {
  const page = await openApp({ theme, viewport: { width: 1280, height: 800 } });
  await page.route("**/api/v1/machines", (route) => route.fulfill({ json: { machines: [{ ...MACHINE, home: "/demo" }] } }));
  await page.route("**/api/v1/sessions", (route) => route.fulfill({ json: { sessions: [MAIN_SESSION, session] } }));
  await page.route(`**/api/v1/sessions/${MACHINE.id}/${session.session_id}`, (route) => route.fulfill({ json: { session } }));
  await page.route(`**${api}/fs?**`, (route) => {
    const path = new URL(route.request().url()).searchParams.get("path");
    return route.fulfill({ json: { path, entries: path === folder ? [{ name: file, dir: false, size: svg.length }] : [], truncated: false } });
  });
  await page.route(`**${api}/file?**`, (route) =>
    route.fulfill({ json: { path: `${folder}/${file}`, name: file, size: svg.length, mime: "image/svg+xml", text: svg, next: 0, revision: "r1", truncated: false } }),
  );
  await page.routeWebSocket("**/api/v1/ws**", (socket) => {
    socket.send(JSON.stringify({ type: "hello", server_version: "demo", features: [] }));
  });
  await page.goto(`/s/${MACHINE.id}/${session.session_id}`);
  await page.getByRole("button", { name: "Files", exact: true }).click();
  await page.getByRole("treeitem").getByRole("button", { name: file, exact: true }).click();
  const workbench = page.getByTestId("file-workbench");
  const img = workbench.getByRole("img", { name: file, exact: true });
  await expect(img).toBeVisible();
  // loaded: its size is in the header and it is drawn at fit
  await expect(workbench.getByText("600 × 400", { exact: true })).toBeVisible();
  await expect.poll(async () => Math.round((await img.boundingBox())?.width ?? 0)).toBeGreaterThan(150);
  return { page, workbench, img };
}

test("a pinch zooms the image in the file workbench, not the page", async ({ openApp }) => {
  const { page, img } = await openImage(openApp, "light");
  const canvas = page.locator("[data-image-zoomed]");
  const box = (await img.boundingBox())!;
  const centre = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  await page.mouse.move(centre.x, centre.y);

  // a plain wheel does not zoom
  await page.mouse.wheel(0, -120);
  await expect(canvas).toHaveCount(0);

  const prevented = page.evaluate(
    () => new Promise<boolean>((resolve) => addEventListener("wheel", (e) => setTimeout(() => resolve(e.ctrlKey && e.defaultPrevented)), { once: true, capture: true })),
  );
  await page.keyboard.down("Control");
  await page.mouse.wheel(0, -80);
  await page.keyboard.up("Control");
  expect(await prevented, "the pinch never reaches the browser's page zoom").toBe(true);
  await expect(canvas).toHaveCount(1);
  await expect.poll(async () => (await img.boundingBox())!.width).toBeGreaterThan(box.width * 1.2);
  expect(await page.evaluate(() => visualViewport?.scale ?? 1)).toBe(1);

  // a drag moves the zoomed picture, and its click does not open the full-screen viewer
  const before = (await img.boundingBox())!;
  await page.mouse.down();
  await page.mouse.move(centre.x + 60, centre.y + 30, { steps: 4 });
  await page.mouse.up();
  await expect.poll(async () => Math.round((await img.boundingBox())!.x)).not.toBe(Math.round(before.x));
  await expect(page.getByRole("dialog")).toHaveCount(0);

  // so does a scroll, at the same size
  let dragged = before;
  await expect.poll(async () => {
    const last = dragged.x;
    dragged = (await img.boundingBox())!;
    return dragged.x - last;
  }, "the drag has ended").toBe(0);
  await page.mouse.move(centre.x, centre.y);
  const turned = await turnWheel(page, 20, 0);
  await expect.poll(async () => (await img.boundingBox())!.x).toBeCloseTo(dragged.x - turned.x, 0);
  expect((await img.boundingBox())!.width).toBeCloseTo(dragged.width);

  // a double click goes back to fit; a click then opens the viewer as before
  await page.mouse.dblclick(centre.x, centre.y);
  await expect(canvas).toHaveCount(0);
  await expect.poll(async () => Math.round((await img.boundingBox())!.width)).toBe(Math.round(box.width));
  await img.click();
  const viewer = page.getByRole("dialog");
  await expect(viewer).toBeVisible();

  // there a scroll at fit does nothing, a pinch zooms and a scroll then moves the picture
  const big = viewer.locator("img");
  await expect.poll(async () => (await big.boundingBox())!.width).toBeGreaterThan(600);
  await big.evaluate((el) => Promise.all(el.getAnimations().map((a) => a.finished)));
  const fit = (await big.boundingBox())!;
  await page.mouse.move(fit.x + fit.width / 2, fit.y + fit.height / 2);
  await turnWheel(page, 20, 60);
  const pinched = await turnWheel(page, 0, -160, { steps: 10, ctrl: true });
  await expect.poll(async () => (await big.boundingBox())!.width / fit.width).toBeCloseTo(Math.exp(-pinched.y / 100), 2);
  const zoomed = (await big.boundingBox())!;
  expect(zoomed.x + zoomed.width / 2, "zoomed where the pointer is, still centred").toBeCloseTo(fit.x + fit.width / 2, 0);
  const moved = await turnWheel(page, 30, 40);
  await expect.poll(async () => (await big.boundingBox())!.x).toBeCloseTo(zoomed.x - moved.x, 0);
  expect((await big.boundingBox())!.y).toBeCloseTo(zoomed.y - moved.y, 0);
  expect(await page.evaluate(() => visualViewport?.scale ?? 1)).toBe(1);
});
