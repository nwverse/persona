// Every page walked with the four arrows: each button that can be seen is reached, and from each the walk goes on to all
// the others, so nothing can be entered and not left. What should be reached is read from the page here, not from the
// code under test. The walk learns the page as it goes: which arrow leads where, taking the nearest untried one next.
import { AGENT, expect, test, type Remote } from "./fixtures";
import type { Page } from "@playwright/test";

interface Node { id: number; label: string; tag: string }

/** Marks what a person sees as pressable: enabled, on screen, and not covered at its middle. */
async function expected(page: Page): Promise<Node[]> {
  return page.evaluate(() => {
    const w = window as unknown as { __walk?: { ids: WeakMap<Element, number>; next: number } };
    w.__walk ??= { ids: new WeakMap(), next: 1 };
    const id = (el: Element) => w.__walk!.ids.get(el) ?? (w.__walk!.ids.set(el, w.__walk!.next), w.__walk!.next++);
    const layers = [...document.querySelectorAll('[role="dialog"], [role="alertdialog"], [role="menu"]')].filter((el) => el.checkVisibility({ visibilityProperty: true, opacityProperty: true }) && !el.closest("main, [inert]"));
    const root = layers.at(-1) ?? document.body;
    const out = [];
    for (const el of root.querySelectorAll<HTMLElement>("button, a[href], input, textarea, select, summary, [role=button], [role=switch], [role=tab], [role=radio], [role=checkbox], [role^=menuitem], [role=option]")) {
      if (el.matches(":disabled, [aria-disabled=true], [type=hidden]") || el.closest("[inert], [aria-hidden=true]") || !el.checkVisibility({ visibilityProperty: true, opacityProperty: true })) continue;
      const r = el.getBoundingClientRect();
      if (r.width < 4 || r.height < 4) continue;
      const [x, y] = [r.left + r.width / 2, r.top + r.height / 2];
      const hit = x > 0 && y > 0 && x < innerWidth && y < innerHeight ? document.elementFromPoint(x, y) : null;
      if (!hit || !(el.contains(hit) || hit.contains(el) && !hit.matches("main, body, aside"))) continue;
      out.push({ id: id(el), label: (el.getAttribute("aria-label") || el.textContent || el.getAttribute("placeholder") || "").trim().replace(/\s+/g, " ").slice(0, 60), tag: el.getAttribute("role") ?? el.tagName.toLowerCase() });
    }
    return out;
  });
}

/** Presses one key and says where the ring is then. The key is handled at once, so this needs no waiting. */
async function go(page: Page, key: string | null): Promise<Node> {
  if (key) await page.keyboard.press(key);
  return page.evaluate(() => {
    const w = window as unknown as { __walk: { ids: WeakMap<Element, number>; next: number } };
    const at = document.activeElement as HTMLElement;
    // a marked field has the focus on its box
    const el = at.matches("button, a, input, textarea, [role], summary, [data-user-bubble], [data-answer], [data-reply-anchor]") && !at.matches("[role=group], [role=dialog]") ? at : at.querySelector<HTMLElement>(":scope > input, :scope > textarea, :scope > select, :scope > [contenteditable]") ?? at;
    const id = w.__walk.ids.get(el) ?? (w.__walk.ids.set(el, w.__walk.next), w.__walk.next++);
    return { id, label: (el.getAttribute("aria-label") || el.textContent || el.getAttribute("placeholder") || "").trim().replace(/\s+/g, " ").slice(0, 60), tag: el.getAttribute("role") ?? el.tagName.toLowerCase() };
  });
}

const ARROWS = ["ArrowDown", "ArrowRight", "ArrowUp", "ArrowLeft"];

async function walk(remote: Remote, most = 1500) {
  const { page } = remote;
  const want = await expected(page);
  const nodes = new Map<number, Node>();
  const edges = new Map<number, Map<string, number>>();
  let at = await go(page, "ArrowDown");
  let presses = 1;
  const note = (n: Node) => { if (!nodes.has(n.id)) { nodes.set(n.id, n); edges.set(n.id, new Map()); } };
  note(at);
  /** The keys to the nearest place where `there` holds, by what has been learned. */
  const route = (from: number, there: (id: number) => boolean): string[] | null => {
    const seen = new Map<number, string[]>([[from, []]]);
    for (const [id, path] of seen) {
      if (there(id)) return path;
      for (const [key, to] of edges.get(id) ?? []) if (!seen.has(to)) seen.set(to, [...path, key]);
    }
    return null;
  };
  const press = async (key: string) => {
    const from = at.id;
    at = await go(page, key);
    presses++;
    note(at);
    edges.get(from)!.set(key, at.id);
  };
  const missing = () => want.filter((n) => !nodes.has(n.id));
  while (presses < most) {
    const path = route(at.id, (id) => edges.get(id)!.size < 4);
    if (!path) break;
    if (!path.length) await press(ARROWS.find((k) => !edges.get(at.id)!.has(k))!);
    else await press(path[0]!);
    if (!missing().length && presses > 40) break;
  }
  // No way in without a way out: from everywhere the walk has been, what it learned leads back to where it is now.
  const stuck = [...nodes.values()].filter((n) => edges.get(n.id)!.size > 0 && !route(n.id, (id) => id === at.id));
  return { want, missing: missing(), stuck, visited: nodes.size, presses };
}

const PAGES: [name: string, path: string, ready: string][] = [
  ["the new conversation page", "/persona/new", "[data-composer-input]"],
  ["the main conversation", "/persona", "[data-user-bubble]"],
  ["an Agent's conversation", AGENT(6), "[data-user-bubble]"],
  ["a conversation with waiting cards", AGENT(2), "[data-card]"],
  ["a conversation with a plan to approve", AGENT(5, "studio"), "[data-card]"],
  ["the Agents list", "/agents", "main"],
  ["the Inbox", "/inbox", "main a[href*='/inbox/']"],
  ["the task list", "/tasks", "main button:has-text('Export the invoice data')"],
  ["a task and its details", "/tasks/todo_demo_offline?manager=assistant", "main button:has-text('Export the invoice data')"],
  ["personal to-dos", "/personal-todos", "main :text('Call Mum')"],
  ["all conversations", "/history", "main"],
  ["the knowledge base", "/kb", "main"],
  ["the computers", "/machines", "main"],
  ["Settings, General", "/settings/general", "main [role=switch]"],
  ["Settings, Appearance", "/settings/appearance", "main button"],
  ["Settings, Shortcuts", "/settings/shortcuts", "main button"],
  ["Settings, Labs", "/settings/labs", "main [role=switch]"],
];

for (const [name, path, ready] of PAGES) {
  test(`every button seen on ${name} is reached`, async ({ open, page }) => {
    test.setTimeout(180_000);
    const remote = await open(path);
    await page.locator(ready).first().waitFor();
    await page.waitForTimeout(2500);
    const got = await walk(remote);
    console.log(`WALK ${name} (${path}): seen ${got.want.length}, missing ${got.missing.length}, stuck ${got.stuck.length}, visited ${got.visited}, presses ${got.presses}`);
    expect(got.want.length).toBeGreaterThan(5);
    expect(got.missing, "seen but never reached").toEqual([]);
    expect(got.stuck, "entered but not left").toEqual([]);
  });
}

const OVERLAYS: [name: string, path: string, open: (r: Remote) => Promise<unknown>][] = [
  ["the search dialog", "/personal-todos", async (r) => { await r.wake(); await r.press("left"); await r.walk("up", /^Search/, 30); await r.press("ok"); }],
  ["the assistant menu", "/personal-todos", async (r) => { await r.wake(); await r.press("left"); await r.walk("up", /^Search/, 30); await r.press("down"); await r.press("ok"); }],
  ["a message's menu", AGENT(6), async (r) => { await r.wake(); await r.walk("up", /第 7 个提交把/); await r.press("ok"); }],
];

for (const [name, path, show] of OVERLAYS) {
  test(`every button in ${name} is reached, and Back closes it`, async ({ open, page }) => {
    test.setTimeout(120_000);
    const remote = await open(path);
    await page.waitForTimeout(2500);
    await show(remote);
    await remote.rests((s) => s.zone === "over");
    await page.waitForTimeout(500);
    const got = await walk(remote, 500);
    console.log(`WALK ${name}: seen ${got.want.length}, missing ${got.missing.length}, stuck ${got.stuck.length}, visited ${got.visited}, presses ${got.presses}`);
    expect(got.missing, "seen but never reached").toEqual([]);
    expect(got.stuck, "entered but not left").toEqual([]);
    expect((await remote.spot()).zone).toBe("over");
    await remote.press("back");
    await remote.rests((s) => s.zone !== "over");
  });
}
