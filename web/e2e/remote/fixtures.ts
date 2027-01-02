// A page driven by six keys only. `Remote` has no way to use the mouse or to set the focus: a test that needs one of
// those has found something a remote cannot reach.
import { spawn, type ChildProcess } from "node:child_process";
import { createServer } from "node:net";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { test as base, expect, type Locator, type Page } from "@playwright/test";
import { preview, type PreviewServer } from "vite";

const web = resolve(dirname(fileURLToPath(import.meta.url)), "../..");

/** The build under test; another one for a comparison. */
const dist = process.env.REMOTE_DIST ?? resolve(web, "dist");

const KEYS = { up: "ArrowUp", down: "ArrowDown", left: "ArrowLeft", right: "ArrowRight", ok: "Enter", back: "Escape" } as const;
export type Key = keyof typeof KEYS;

/** What the ring is on, read from the page: its label, its box and the zone it is in. */
export interface Spot {
  label: string;
  role: string;
  x: number;
  y: number;
  w: number;
  h: number;
  ring: string;
  zone: "sidebar" | "dock" | "panel" | "over" | "main" | "none";
}

export class Remote {
  constructor(readonly page: Page, readonly pause = 60) {}

  /** The first press only shows the ring. */
  async wake(): Promise<Spot> {
    await this.page.waitForTimeout(300);
    return this.press("down");
  }

  async press(key: Key, times = 1): Promise<Spot> {
    for (let i = 0; i < times; i++) {
      await this.page.keyboard.press(KEYS[key]);
      await this.page.waitForTimeout(this.pause);
    }
    return this.spot();
  }

  /** Holds a key as the operating system reports it: down again and again, up once. */
  async hold(key: Key, repeats: number): Promise<void> {
    for (let i = 0; i <= repeats; i++) {
      await this.page.keyboard.down(KEYS[key]);
      await this.page.waitForTimeout(30);
    }
    await this.page.keyboard.up(KEYS[key]);
    await this.page.waitForTimeout(this.pause);
  }

  /** What a voice key or an on-screen keyboard puts into the field: text, with no key events. */
  async say(text: string): Promise<void> {
    await this.page.keyboard.insertText(text);
  }

  async spot(): Promise<Spot> {
    return this.page.evaluate(async () => {
      for (let i = 0; i < 2; i++) await new Promise(requestAnimationFrame); // the ring follows on the next frame
      const ring = document.querySelector<HTMLElement>("[data-remote-ring]");
      const at = document.activeElement as HTMLElement | null;
      const none = { label: "", role: "", x: 0, y: 0, w: 0, h: 0, ring: "off", zone: "none" as const };
      if (!ring || ring.hidden || !at) return none;
      const r = ring.getBoundingClientRect();
      const field = at.matches("input, textarea, [contenteditable]") ? at : at.querySelector<HTMLElement>("input, textarea, [contenteditable]");
      const own = at.matches("button, a, [role], summary, [data-user-bubble], [data-answer], [data-reply-anchor]") ? at : field ?? at;
      return {
        label: (own.getAttribute("aria-label") || own.getAttribute("placeholder") || own.textContent || "").trim().replace(/\s+/g, " ").slice(0, 160),
        role: own.getAttribute("role") ?? own.tagName.toLowerCase(),
        x: Math.round(r.x + 4), y: Math.round(r.y + 4), w: Math.round(r.width - 8), h: Math.round(r.height - 8),
        ring: ring.dataset.remoteRing || "on",
        zone: at.closest("[role=dialog], [role=menu], [role=alertdialog]") ? "over" as const
          : at.closest("[data-chat-dock]") ? "dock" as const : at.closest("[data-sidebar-root]") ? "sidebar" as const
          : at.closest("[data-side-panel]") ? "panel" as const : "main" as const,
      };
    });
  }

  /** Presses `key` until the ring is on something whose label matches. Fails when it does not get there. */
  async walk(key: Key, to: RegExp | ((s: Spot) => boolean), most = 60): Promise<Spot> {
    const hit = typeof to === "function" ? to : (s: Spot) => to.test(s.label);
    let s = await this.spot();
    const seen: string[] = [];
    for (let i = 0; i < most && !hit(s); i++) {
      s = await this.press(key);
      seen.push(s.label.slice(0, 40));
    }
    expect(hit(s), `${key} never reached ${to}; it passed: ${seen.join(" | ")}`).toBe(true);
    return s;
  }

  /** Waits until the ring rests on something matching, without pressing anything. */
  async rests(to: RegExp | ((s: Spot) => boolean)): Promise<Spot> {
    const hit = typeof to === "function" ? to : (s: Spot) => to.test(s.label);
    await expect.poll(async () => hit(await this.spot()), { message: `the ring should rest on ${to}` }).toBe(true);
    return this.spot();
  }
}

export interface Hub {
  url: string;
  /** GET on the mock hub's own test switches. */
  mock: (path: string) => Promise<unknown>;
}

async function freePort(): Promise<number> {
  return new Promise((done, fail) => {
    const s = createServer();
    s.once("error", fail);
    s.listen(0, "127.0.0.1", () => {
      const port = (s.address() as { port: number }).port;
      s.close(() => done(port));
    });
  });
}

interface Options {
  hubEnv: Record<string, string>;
  theme: "light" | "dark";
  lab: boolean;
}

export const test = base.extend<Options & { hub: Hub; sent: string[]; open: (path: string) => Promise<Remote> }>({
  hubEnv: [{ MOCK_CORE_TASKS: "1", MOCK_PERSONAL_TODOS: "1", MOCK_RECAP_LONG: "1", MOCK_LEADERS: "1", MOCK_RECENT: "1" }, { option: true }],
  theme: ["light", { option: true }],
  lab: [true, { option: true }],

  // eslint-disable-next-line no-empty-pattern
  hub: async ({ hubEnv }, use) => {
    const port = await freePort();
    const child: ChildProcess = spawn("python3", [resolve(web, "../scripts/mock/mock_hub.py")], {
      env: { ...process.env, ...hubEnv, PORT: String(port) }, stdio: "ignore",
    });
    let site: PreviewServer | undefined;
    try {
      const api = `http://127.0.0.1:${port}`;
      await expect.poll(async () => fetch(`${api}/api/v1/health`).then((r) => r.ok, () => false), { timeout: 30_000 }).toBe(true);
      site = await preview({
        configFile: false, root: dist, base: "./", logLevel: "silent", build: { outDir: dist },
        preview: { host: "127.0.0.1", port: await freePort(), strictPort: true, proxy: { "/api": { target: api, changeOrigin: true, ws: true } } },
      });
      await use({
        url: site.resolvedUrls!.local[0]!.replace(/\/$/, "").replace("localhost", "127.0.0.1"),
        mock: (path) => fetch(`${api}${path}`, { headers: { Authorization: "Bearer mock" } }).then((r) => r.json()),
      });
    } finally {
      await site?.close();
      child.kill();
    }
  },

  /** Every write the page sent to the hub: "POST /api/v1/…  body". */
  sent: async ({ page }, use) => {
    const sent: string[] = [];
    page.on("request", (r) => {
      if (r.method() !== "GET") sent.push(`${r.method()} ${new URL(r.url()).pathname} ${r.postData() ?? ""}`);
    });
    page.on("websocket", (ws) => ws.on("framesent", (f) => sent.push(`WS ${String(f.payload)}`)));
    await use(sent);
  },

  open: async ({ page, hub, theme, lab }, use) => {
    await page.emulateMedia({ colorScheme: theme });
    await page.addInitScript(([t, on]) => {
      localStorage.setItem("persona.token", "mock");
      localStorage.setItem("persona.language", "en");
      localStorage.setItem("persona.theme", t as string);
      if (on && !sessionStorage.getItem("remote-test")) localStorage.setItem("persona.labs.remote_navigation", "1");
      sessionStorage.setItem("remote-test", "1");
    }, [theme, lab] as const);
    await use(async (path) => {
      await page.goto(`${hub.url}${path}`);
      if (lab) await page.locator("[data-remote-ring]").waitFor({ state: "attached" });
      return new Remote(page);
    });
  },
});

export { expect };
export const AGENT = (n: number, machine = "macbook") => `/s/${machine}/a1f3c2d4-0000-4000-8000-${String(n).padStart(12, "0")}`;

/** Waits until it can be seen, not only until it is there: cards and menus fade in, and what is still clear is no stop. */
export const appears = (at: Locator) =>
  expect.poll(() => at.evaluate((el) => el.checkVisibility({ opacityProperty: true })).catch(() => false), { intervals: [20] }).toBe(true);
