// @vitest-environment jsdom
// "Browser sign-ins" on a Mac's page (#5821): three sites or fewer are listed in place; more fold behind one summary row
// that opens the whole list here, with a search, an order and checkboxes, and every clear (one site or several) asks first
// and goes to the hub as one DELETE naming its sites.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
// api() reads the token from localStorage, which this jsdom has none of
const fake = vi.hoisted(() => ({ machines: [] as Machine[] }));
vi.hoisted(() => {
  const kept = new Map<string, string>();
  const g = globalThis as unknown as {
    localStorage: Pick<Storage, "getItem" | "setItem" | "removeItem">;
    matchMedia: () => { matches: boolean; addEventListener: () => void; removeEventListener: () => void };
  };
  g.localStorage = { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v), removeItem: (k: string) => void kept.delete(k) };
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
});
vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) =>
      select({ ...real.getState(), loaded: true, machines: fake.machines }),
  };
});

const toasts = vi.hoisted(() => [] as { text: string; tone?: string }[]);
vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => void toasts.push({ text, tone }),
}));

import type { Machine } from "../../lib/types";
import {
  browserCookieImportBody, browserCookiesPath, browserSigninsPath, isRemoteBrowserCookieProfile, parseBrowserSigninsHash,
  type CookieSiteNow,
} from "../../lib/cookies";
import { BrowserLogins } from "./BrowserLogins";
import { MachineDetail } from "./MachineDetail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const DAY = 86_400_000;
const iso = (ms: number) => new Date(ms).toISOString();
let sites: CookieSiteNow[] = [];
let deletes: string[] = [];

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
function hub(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const url = new URL(String(input), "http://hub");
  if (url.pathname !== "/api/v1/machines/mac/browser/cookies") return Promise.resolve(json({ error: "not found" }, 404));
  if (init?.method === "DELETE") {
    deletes.push(url.search);
    const gone = url.searchParams.getAll("site");
    const removed = sites.filter((s) => gone.includes(s.domain)).reduce((n, s) => n + s.count, 0);
    sites = sites.filter((s) => !gone.includes(s.domain));
    return Promise.resolve(json({ sites, removed }));
  }
  return Promise.resolve(json({ sites }));
}

let host: HTMLDivElement;
let root: Root;
let scrollIntoView: ReturnType<typeof vi.fn>;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const settle = async () => {
  await act(async () => { await new Promise((r) => setTimeout(r, 200)); }); // the search's settle time
  await flush();
};
const listed = () => [...host.querySelectorAll("[data-browser-logins-site]")].map((e) => e.textContent);
const summary = () => host.querySelector<HTMLButtonElement>("[data-browser-logins-summary]");
const button = (label: string) => [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);
const typeIn = (input: HTMLInputElement, value: string) => {
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  set.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
};
const render = () => act(() => root.render(<BrowserLogins mid="mac" online />));

beforeEach(() => {
  deletes = [];
  toasts.length = 0;
  scrollIntoView = vi.fn();
  Element.prototype.scrollIntoView = scrollIntoView as unknown as typeof Element.prototype.scrollIntoView;
  vi.stubGlobal("fetch", vi.fn(hub));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  window.history.replaceState(null, "", "/");
  vi.unstubAllGlobals();
});

describe("BrowserLogins", () => {
  it("lists three sites in place, without a summary row", async () => {
    sites = [
      { domain: "b.example", count: 2, expires: iso(Date.now() + 30 * DAY) },
      { domain: "a.example", count: 1 },
      { domain: "c.example", count: 4, expires: iso(Date.now() + 9 * DAY) },
    ];
    render();
    await flush();
    expect(summary()).toBeNull();
    expect(listed()).toEqual(["a.example", "b.example", "c.example"]);
    expect(host.querySelector("input[type=checkbox]")).toBeNull();
  });

  it("folds four or more behind one row that counts them, says the first expiry and the expired, and opens the list", async () => {
    const now = Date.now();
    sites = [
      { domain: "d.example", count: 1, expires: iso(now + 40 * DAY) },
      { domain: "a.example", count: 2, expires: iso(now - 2 * DAY) },
      { domain: "c.example", count: 3, expires: iso(now + 5 * DAY) },
      { domain: "b.example", count: 1 },
    ];
    render();
    await flush();
    const row = summary()!;
    expect(row.getAttribute("aria-expanded")).toBe("false");
    expect(row.textContent).toContain("4 个网站");
    expect(row.textContent).toContain("1 个已过期");
    expect(row.textContent).toContain("最早");
    expect(listed()).toEqual([]);
    act(() => row.click());
    await flush();
    expect(row.getAttribute("aria-expanded")).toBe("true");
    expect(listed()).toEqual(["a.example", "b.example", "c.example", "d.example"]);
    expect(host.textContent).toContain("已过期");
  });

  it("filters by domain once the typing settles", async () => {
    sites = ["alpha", "beta", "gamma", "delta", "alder"].map((w) => ({ domain: `${w}.example`, count: 1 }));
    render();
    await flush();
    act(() => summary()!.click());
    await flush();
    const search = host.querySelector<HTMLInputElement>("[data-browser-logins] input:not([type])")!;
    act(() => typeIn(search, "AL"));
    expect(listed()).toHaveLength(5); // not yet: the search settles first
    await settle();
    expect(listed()).toEqual(["alder.example", "alpha.example"]);
    act(() => typeIn(search, "zzz"));
    await settle();
    expect(listed()).toEqual([]);
    expect(host.textContent).toContain("未找到匹配「zzz」的网站");
  });

  it("clears the checked sites in one DELETE after asking, and keeps the rest", async () => {
    sites = ["a", "b", "c", "d", "e"].map((w) => ({ domain: `${w}.example`, count: 2 }));
    render();
    await flush();
    act(() => summary()!.click());
    await flush();
    const boxes = [...host.querySelectorAll<HTMLInputElement>("li input[type=checkbox]")];
    act(() => boxes[1]!.click());
    act(() => boxes[3]!.click());
    await flush();
    act(() => button("清除 2 个")!.click());
    await flush();
    expect(document.body.textContent).toContain("清除 2 个网站的登录状态？");
    expect(deletes).toEqual([]); // nothing until confirmed
    act(() => button("清除")!.click());
    await flush();
    expect(deletes).toEqual(["?site=b.example&site=d.example"]);
    expect(listed()).toEqual(["a.example", "c.example", "e.example"]);
    expect(toasts.at(-1)).toEqual({ text: "已清除 4 条", tone: "ok" });
    expect(button("清除 2 个")).toBeUndefined();
  });

  it("clears one site from its row's menu, after asking", async () => {
    sites = [{ domain: "a.example", count: 3 }, { domain: "b.example", count: 1 }];
    render();
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('button[aria-label="a.example 的更多操作"]')!.click());
    await flush();
    const item = [...document.body.querySelectorAll<HTMLElement>("[role=menuitem]")].find((e) => e.textContent?.includes("清除登录"));
    act(() => item!.click());
    await flush();
    expect(document.body.textContent).toContain("清除 a.example 的登录状态？");
    act(() => button("清除")!.click());
    await flush();
    expect(deletes).toEqual(["?site=a.example"]);
    expect(listed()).toEqual(["b.example"]);
  });

  it("drops late clear responses from a previous machine", async () => {
    let resolveMacDelete!: (resp: Response) => void;
    const macSites: CookieSiteNow[] = [{ domain: "a.example", count: 3 }, { domain: "b.example", count: 1 }];
    const mac2Sites: CookieSiteNow[] = [{ domain: "other.example", count: 2 }];

    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub");
      if (url.pathname === "/api/v1/machines/mac/browser/cookies") {
        if (init?.method === "DELETE") {
          return new Promise<Response>((resolve) => { resolveMacDelete = resolve; });
        }
        return Promise.resolve(json({ sites: macSites }));
      }
      if (url.pathname === "/api/v1/machines/mac2/browser/cookies") {
        return Promise.resolve(json({ sites: mac2Sites }));
      }
      return Promise.resolve(json({ error: "not found" }, 404));
    }));

    render();
    await flush();
    expect(listed()).toEqual(["a.example", "b.example"]);

    // Trigger clear on mac; keep DELETE in flight.
    act(() => host.querySelector<HTMLButtonElement>('button[aria-label="a.example 的更多操作"]')!.click());
    await flush();
    const item = [...document.body.querySelectorAll<HTMLElement>("[role=menuitem]")].find((e) => e.textContent?.includes("清除登录"));
    act(() => item!.click());
    await flush();
    act(() => button("清除")!.click());
    await flush();

    // Switch to mac2 while mac's DELETE is still in flight.
    act(() => root.render(<BrowserLogins mid="mac2" online />));
    await flush();
    expect(listed()).toEqual(["other.example"]);

    // Late DELETE reply from mac must not overwrite mac2's list or toast on mac2.
    act(() => resolveMacDelete(json({ sites: [{ domain: "b.example", count: 1 }], removed: 3 })));
    await flush();
    expect(listed()).toEqual(["other.example"]);
    expect(toasts).toEqual([]);
  });

  it("aborts an in-flight GET when switching machines", async () => {
    let macGetSignal: AbortSignal | null | undefined;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub");
      if (url.pathname === "/api/v1/machines/mac/browser/cookies") {
        macGetSignal = init?.signal;
        return new Promise<Response>(() => {});
      }
      if (url.pathname === "/api/v1/machines/mac2/browser/cookies") {
        return Promise.resolve(json({ sites: [{ domain: "other.example", count: 1 }] }));
      }
      return Promise.resolve(json({ error: "not found" }, 404));
    }));

    render();
    await flush();
    expect(macGetSignal).toBeInstanceOf(AbortSignal);
    expect(macGetSignal?.aborted).toBe(false);

    act(() => root.render(<BrowserLogins mid="mac2" online />));
    await flush();
    expect(macGetSignal?.aborted).toBe(true);
    expect(listed()).toEqual(["other.example"]);
  });

  it("closes open clear confirmation dialogs and clears selections when switching machines", async () => {
    const byMachine: Record<string, CookieSiteNow[]> = {
      mac: ["a", "b", "c", "d", "e"].map((w) => ({ domain: `${w}.example`, count: 2 })),
      mac2: ["x", "y", "z", "w", "v"].map((w) => ({ domain: `${w}.example`, count: 1 })),
    };
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://hub");
      const m = url.pathname.match(/^\/api\/v1\/machines\/([^/]+)\/browser\/cookies$/);
      if (m && byMachine[m[1]!]) return Promise.resolve(json({ sites: byMachine[m[1]!] }));
      return Promise.resolve(json({ error: "not found" }, 404));
    }));

    render();
    await flush();
    act(() => summary()!.click());
    await flush();
    const boxes = [...host.querySelectorAll<HTMLInputElement>("li input[type=checkbox]")];
    act(() => boxes[0]!.click());
    act(() => boxes[1]!.click());
    await flush();
    act(() => button("清除 2 个")!.click());
    await flush();
    expect(document.body.textContent).toContain("清除 2 个网站的登录状态？");

    // Switch to mac2: confirmation dialog and expanded state/selection from mac must reset.
    act(() => root.render(<BrowserLogins mid="mac2" online />));
    await flush();
    expect(document.body.textContent).not.toContain("清除 2 个网站的登录状态？");
    expect(summary()?.getAttribute("aria-expanded")).toBe("false");
  });

  it("prevents duplicate DELETE calls when clear confirm is clicked twice before re-render", async () => {
    let resolveDelete!: (resp: Response) => void;
    let deleteCount = 0;
    const macSites: CookieSiteNow[] = [{ domain: "a.example", count: 3 }, { domain: "b.example", count: 1 }];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub");
      if (url.pathname === "/api/v1/machines/mac/browser/cookies") {
        if (init?.method === "DELETE") {
          deleteCount++;
          return new Promise<Response>((resolve) => { resolveDelete = resolve; });
        }
        return Promise.resolve(json({ sites: macSites }));
      }
      return Promise.resolve(json({ error: "not found" }, 404));
    }));

    render();
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('button[aria-label="a.example 的更多操作"]')!.click());
    await flush();
    const item = [...document.body.querySelectorAll<HTMLElement>("[role=menuitem]")].find((e) => e.textContent?.includes("清除登录"));
    act(() => item!.click());
    await flush();

    const confirmBtn = button("清除")!;
    act(() => {
      confirmBtn.click();
      confirmBtn.click();
    });
    expect(deleteCount).toBe(1);

    act(() => resolveDelete(json({ sites: [{ domain: "b.example", count: 1 }], removed: 3 })));
    await flush();
    expect(listed()).toEqual(["b.example"]);
  });

  it("keeps initial load alive when an import fails while sites are still loading", async () => {
    const getRequests: { signal?: AbortSignal | null; resolve: (resp: Response) => void }[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub");
      if (url.pathname !== "/api/v1/machines/mac/browser/cookies") return Promise.resolve(json({ error: "not found" }, 404));
      if (init?.method === "POST") {
        return Promise.resolve(json({ error: "import failed" }, 500));
      }
      return new Promise<Response>((resolve, reject) => {
        const onAbort = () => reject(new DOMException("aborted", "AbortError"));
        if (init?.signal?.aborted) {
          onAbort();
          return;
        }
        init?.signal?.addEventListener("abort", onAbort, { once: true });
        getRequests.push({ signal: init?.signal, resolve });
      });
    }));

    render();
    await flush();
    expect(getRequests).toHaveLength(1);
    expect(listed()).toEqual([]);

    // Pick a cookie file while the initial GET is still in flight.
    const fileInput = host.querySelector<HTMLInputElement>('input[type="file"]')!;
    const cookieJson = JSON.stringify([{ name: "sid", value: "v1", domain: "imported.example", path: "/" }]);
    const file = new File([cookieJson], "cookies.json", { type: "application/json" });
    Object.defineProperty(file, "text", { value: async () => cookieJson });
    Object.defineProperty(fileInput, "files", { configurable: true, value: [file] });
    act(() => {
      fileInput.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    // Tick the site in the import dialog and submit; POST fails with 500.
    const importCheckbox = document.body.querySelector<HTMLInputElement>('[role="dialog"] input[type="checkbox"]')!;
    act(() => importCheckbox.click());
    await flush();
    const importBtn = [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.includes("导入 1"));
    expect(importBtn).toBeTruthy();
    act(() => importBtn!.click());
    await flush();

    expect(toasts.at(-1)?.tone).toBe("error");

    // The active GET (either the still-running initial read or a restarted read) must be able to finish and populate sites.
    const activeGet = [...getRequests].reverse().find((req) => !req.signal?.aborted);
    expect(activeGet).toBeTruthy();
    act(() => activeGet!.resolve(json({ sites: [{ domain: "existing.example", count: 2 }] })));
    await flush();
    expect(listed()).toEqual(["existing.example"]);
  });

  it("aborts a stale initial read when an import succeeds and keeps the authoritative post-import list", async () => {
    let initialGetSignal: AbortSignal | null | undefined;
    let resolveInitialGet!: (resp: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub");
      if (url.pathname !== "/api/v1/machines/mac/browser/cookies") return Promise.resolve(json({ error: "not found" }, 404));
      if (init?.method === "POST") {
        return Promise.resolve(json({ sites: [{ domain: "imported.example", count: 1 }], imported: 1 }));
      }
      initialGetSignal = init?.signal;
      return new Promise<Response>((resolve) => {
        resolveInitialGet = resolve;
      });
    }));

    render();
    await flush();
    expect(initialGetSignal?.aborted).toBe(false);

    const fileInput = host.querySelector<HTMLInputElement>('input[type="file"]')!;
    const cookieJson = JSON.stringify([{ name: "sid", value: "v1", domain: "imported.example", path: "/" }]);
    const file = new File([cookieJson], "cookies.json", { type: "application/json" });
    Object.defineProperty(file, "text", { value: async () => cookieJson });
    Object.defineProperty(fileInput, "files", { configurable: true, value: [file] });
    act(() => {
      fileInput.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const importCheckbox = document.body.querySelector<HTMLInputElement>('[role="dialog"] input[type="checkbox"]')!;
    act(() => importCheckbox.click());
    await flush();
    const importBtn = [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.includes("导入 1"));
    act(() => importBtn!.click());
    await flush();

    expect(initialGetSignal?.aborted).toBe(true);
    expect(listed()).toEqual(["imported.example"]);

    // Even if the stale initial GET resolves afterwards, it must not clobber the post-import sites.
    act(() => resolveInitialGet(json({ sites: [{ domain: "stale.example", count: 1 }] })));
    await flush();
    expect(listed()).toEqual(["imported.example"]);
  });

  it("clears a prior load error when a subsequent import succeeds", async () => {
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub");
      if (url.pathname !== "/api/v1/machines/mac/browser/cookies") return Promise.resolve(json({ error: "not found" }, 404));
      if (init?.method === "POST") {
        return Promise.resolve(json({ sites: [{ domain: "imported.example", count: 1 }], imported: 1 }));
      }
      return Promise.resolve(json({ error: "browser busy" }, 503));
    }));

    render();
    await flush();
    expect(host.textContent).toContain("browser busy");

    const fileInput = host.querySelector<HTMLInputElement>('input[type="file"]')!;
    const cookieJson = JSON.stringify([{ name: "sid", value: "v1", domain: "imported.example", path: "/" }]);
    const file = new File([cookieJson], "cookies.json", { type: "application/json" });
    Object.defineProperty(file, "text", { value: async () => cookieJson });
    Object.defineProperty(fileInput, "files", { configurable: true, value: [file] });
    act(() => {
      fileInput.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const importCheckbox = document.body.querySelector<HTMLInputElement>('[role="dialog"] input[type="checkbox"]')!;
    act(() => importCheckbox.click());
    await flush();
    const importBtn = [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.includes("导入 1"));
    act(() => importBtn!.click());
    await flush();

    expect(host.textContent).not.toContain("browser busy");
    expect(listed()).toEqual(["imported.example"]);
  });
});

describe("BrowserLogins remote browser profiles", () => {
  type Seen = { method: string; path: string; search: string; body?: Record<string, unknown> };
  const legacyPath = "/api/v1/machines/mac/browser/cookies";
  const expectedPath = (profile: string) => profile ? `/api/v1/machines/mac/browser/profiles/${profile}/cookies` : legacyPath;
  const selectProfile = (value: string) => {
    const select = host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")!;
    const set = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
    set.call(select, value);
    select.dispatchEvent(new Event("change", { bubbles: true }));
  };
  const pickCookieFile = async () => {
    const fileInput = host.querySelector<HTMLInputElement>('input[type="file"]')!;
    const cookieJson = JSON.stringify([{ name: "sid", value: "v1", domain: "imported.example", path: "/" }]);
    const file = new File([cookieJson], "cookies.json", { type: "application/json" });
    Object.defineProperty(file, "text", { value: async () => cookieJson });
    Object.defineProperty(fileInput, "files", { configurable: true, value: [file] });
    act(() => { fileInput.dispatchEvent(new Event("change", { bubbles: true })); });
    await flush();
    const importCheckbox = document.body.querySelector<HTMLInputElement>('[role="dialog"] input[type="checkbox"]')!;
    act(() => importCheckbox.click());
    await flush();
    const importBtn = [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.includes("导入 1"));
    expect(importBtn).toBeTruthy();
    act(() => importBtn!.click());
    await flush();
  };
  const clearImportedSite = async () => {
    act(() => host.querySelector<HTMLButtonElement>('button[aria-label="imported.example 的更多操作"]')!.click());
    await flush();
    const item = [...document.body.querySelectorAll<HTMLElement>("[role=menuitem]")].find((e) => e.textContent?.includes("清除登录"));
    act(() => item!.click());
    await flush();
    act(() => button("清除")!.click());
    await flush();
  };

  it("hides the profile selector and keeps legacy routes for machines without the capability", async () => {
    const seen: Seen[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub");
      seen.push({ method: init?.method ?? "GET", path: url.pathname, search: url.search, body: init?.body ? JSON.parse(String(init.body)) : undefined });
      if (url.pathname !== legacyPath) return Promise.resolve(json({ error: "not found" }, 404));
      if (init?.method === "POST") return Promise.resolve(json({ sites: [{ domain: "imported.example", count: 1 }], imported: 1 }));
      return Promise.resolve(json({ sites: [{ domain: "a.example", count: 1 }] }));
    }));
    act(() => root.render(<BrowserLogins mid="mac" online initialProfile="remote_strict" />));
    await flush();
    expect(host.querySelector("select[data-browser-logins-profile-select]")).toBeNull();
    expect(seen[0]).toMatchObject({ method: "GET", path: legacyPath, search: "" });
    await pickCookieFile();
    const post = seen.find((r) => r.method === "POST")!;
    expect(post.path).toBe(legacyPath);
    expect(Object.keys(post.body ?? {})).toEqual(["cookies"]);
    expect(post.body?.profile).toBeUndefined();
  });

  it("shows the selector only with the capability and loads each profile's cookie list", async () => {
    const seen: Seen[] = [];
    const byPath: Record<string, CookieSiteNow[]> = {
      [legacyPath]: [{ domain: "assistant.example", count: 1 }],
      "/api/v1/machines/mac/browser/profiles/remote_strict/cookies": [{ domain: "strict.example", count: 2 }],
      "/api/v1/machines/mac/browser/profiles/remote_private_allowed/cookies": [{ domain: "private.example", count: 3 }],
    };
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://hub");
      seen.push({ method: "GET", path: url.pathname, search: url.search });
      return Promise.resolve(byPath[url.pathname] ? json({ sites: byPath[url.pathname] }) : json({ error: "not found" }, 404));
    }));
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies />));
    await flush();
    const select = host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")!;
    expect(select).toBeTruthy();
    expect([...select.options].map((o) => o.value)).toEqual(["", "remote_strict", "remote_private_allowed"]);
    expect(select.value).toBe("");
    expect(listed()).toEqual(["assistant.example"]);
    const hint = () => host.querySelector("[data-browser-logins-profile-hint]")?.textContent ?? "";
    expect(hint()).toBe("");
    act(() => selectProfile("remote_strict"));
    await flush();
    expect(select.value).toBe("remote_strict");
    expect(seen.at(-1)?.path).toBe("/api/v1/machines/mac/browser/profiles/remote_strict/cookies");
    expect(seen.at(-1)?.search).toBe("");
    expect(listed()).toEqual(["strict.example"]);
    const strictHint = hint();
    expect(strictHint).not.toBe("");
    act(() => selectProfile("remote_private_allowed"));
    await flush();
    expect(seen.at(-1)?.path).toBe("/api/v1/machines/mac/browser/profiles/remote_private_allowed/cookies");
    expect(listed()).toEqual(["private.example"]);
    expect(hint()).not.toBe(strictHint);
    expect(seen.filter((r) => r.path.includes("/profiles/")).every((r) => r.search === "")).toBe(true);
  });

  it("opens directly on a preselected remote profile and ignores it on older nodes", async () => {
    const seen: Seen[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://hub");
      seen.push({ method: "GET", path: url.pathname, search: url.search });
      return Promise.resolve(json({ sites: [] }));
    }));
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies initialProfile="remote_private_allowed" />));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("remote_private_allowed");
    expect(seen.at(-1)?.path).toBe("/api/v1/machines/mac/browser/profiles/remote_private_allowed/cookies");
    expect(host.textContent).toContain("这个浏览器中尚无已登录的网站");
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies={false} initialProfile="remote_private_allowed" />));
    await flush();
    expect(host.querySelector("select[data-browser-logins-profile-select]")).toBeNull();
    expect(seen.at(-1)?.path).toBe(legacyPath);
    expect(host.textContent).toContain("ego lite 中尚无已登录的网站");
  });

  it.each(["", "remote_strict", "remote_private_allowed"] as const)("imports and clears through the %s profile contract", async (profile) => {
    const seen: Seen[] = [];
    const path = expectedPath(profile);
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub");
      seen.push({ method: init?.method ?? "GET", path: url.pathname, search: url.search, body: init?.body ? JSON.parse(String(init.body)) : undefined });
      if (url.pathname !== path) return Promise.resolve(json({ error: "not found" }, 404));
      if (init?.method === "POST") return Promise.resolve(json({ sites: [{ domain: "imported.example", count: 1 }], imported: 1 }));
      if (init?.method === "DELETE") return Promise.resolve(json({ sites: [], removed: 1 }));
      return Promise.resolve(json({ sites: [] }));
    }));
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies initialProfile={profile || undefined} />));
    await flush();
    expect(seen[0]).toMatchObject({ method: "GET", path, search: "" });
    await pickCookieFile();
    const post = seen.find((r) => r.method === "POST")!;
    expect(post.path).toBe(path);
    expect(post.body?.cookies).toMatchObject([{ name: "sid", value: "v1", domain: "imported.example" }]);
    if (profile) {
      expect(post.body?.profile).toBe(profile);
    } else {
      expect(Object.keys(post.body ?? {})).toEqual(["cookies"]);
    }
    expect(listed()).toEqual(["imported.example"]);
    await clearImportedSite();
    if (profile) expect(document.body.textContent).not.toContain("ego lite");
    const del = seen.find((r) => r.method === "DELETE")!;
    expect(del.path).toBe(path);
    expect(del.search).toBe("?site=imported.example");
  });

  it("defaults to remote_strict without the assistant browser and never calls the legacy route", async () => {
    const seen: Seen[] = [];
    const strictPath = "/api/v1/machines/mac/browser/profiles/remote_strict/cookies";
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://hub");
      seen.push({ method: "GET", path: url.pathname, search: url.search });
      if (url.pathname === strictPath) return Promise.resolve(json({ sites: [{ domain: "strict-only.example", count: 2 }] }));
      return Promise.resolve(json({ error: "not found" }, 404));
    }));
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies assistantAvailable={false} />));
    await flush();
    const select = host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")!;
    expect([...select.options].map((o) => o.value)).toEqual(["remote_strict", "remote_private_allowed"]);
    expect(select.value).toBe("remote_strict");
    expect(seen).toEqual([{ method: "GET", path: strictPath, search: "" }]);
    expect(seen.some((r) => r.path === legacyPath)).toBe(false);
    expect(listed()).toEqual(["strict-only.example"]);
    expect(host.querySelector("[data-browser-logins-profile-hint]")?.textContent).not.toBe("");
  });

  it("honors a preselected private remote profile without the assistant browser", async () => {
    const seen: Seen[] = [];
    const privatePath = "/api/v1/machines/mac/browser/profiles/remote_private_allowed/cookies";
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://hub");
      seen.push({ method: "GET", path: url.pathname, search: url.search });
      return Promise.resolve(json({ sites: url.pathname === privatePath ? [{ domain: "private-only.example", count: 1 }] : [] }));
    }));
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies assistantAvailable={false} initialProfile="remote_private_allowed" />));
    await flush();
    const select = host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")!;
    expect(select.value).toBe("remote_private_allowed");
    expect(seen[0]).toEqual({ method: "GET", path: privatePath, search: "" });
    expect(seen.some((r) => r.path === legacyPath)).toBe(false);
    expect(listed()).toEqual(["private-only.example"]);
  });

  it("keeps a manually selected remote profile, search query and open import dialog when assistant availability changes", async () => {
    const seen: Seen[] = [];
    const privateSites = ["private-a", "private-b", "private-c", "private-d"].map((w) => ({ domain: `${w}.example`, count: 1 }));
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://hub");
      seen.push({ method: "GET", path: url.pathname, search: url.search });
      return Promise.resolve(json({ sites: url.pathname.includes("/profiles/remote_private_allowed/") ? privateSites : [] }));
    }));
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies assistantAvailable={false} />));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("remote_strict");
    act(() => selectProfile("remote_private_allowed"));
    await flush();
    act(() => summary()!.click());
    await flush();
    const search = host.querySelector<HTMLInputElement>("[data-browser-logins] input:not([type])")!;
    act(() => typeIn(search, "private-a"));
    await settle();
    expect(listed()).toEqual(["private-a.example"]);
    const fileInput = host.querySelector<HTMLInputElement>('input[type="file"]')!;
    const cookieJson = JSON.stringify([{ name: "sid", value: "v1", domain: "imported.example", path: "/" }]);
    const file = new File([cookieJson], "cookies.json", { type: "application/json" });
    Object.defineProperty(file, "text", { value: async () => cookieJson });
    Object.defineProperty(fileInput, "files", { configurable: true, value: [file] });
    act(() => { fileInput.dispatchEvent(new Event("change", { bubbles: true })); });
    await flush();
    expect(document.body.querySelector('[role="dialog"]')?.textContent).toContain("cookies.json");
    const callsBefore = seen.length;

    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies assistantAvailable />));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("remote_private_allowed");
    expect(host.querySelector<HTMLInputElement>("[data-browser-logins] input:not([type])")?.value).toBe("private-a");
    expect(listed()).toEqual(["private-a.example"]);
    expect(document.body.querySelector('[role="dialog"]')?.textContent).toContain("cookies.json");
    expect(seen).toHaveLength(callsBefore);
  });

  it("keeps a manually chosen remote_strict profile across assistant availability changes", async () => {
    const seen: Seen[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://hub");
      seen.push({ method: "GET", path: url.pathname, search: url.search });
      return Promise.resolve(json({ sites: [] }));
    }));
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies />));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("");
    act(() => selectProfile("remote_strict"));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("remote_strict");
    const callsBefore = seen.length;

    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies assistantAvailable={false} />));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("remote_strict");
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies assistantAvailable />));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("remote_strict");
    expect(seen).toHaveLength(callsBefore);
  });

  it("falls back from the default assistant profile to remote_strict when the assistant becomes unavailable", async () => {
    const seen: Seen[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://hub");
      seen.push({ method: "GET", path: url.pathname, search: url.search });
      return Promise.resolve(json({ sites: [] }));
    }));
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies />));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("");
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies assistantAvailable={false} />));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("remote_strict");
    expect(seen.at(-1)?.path).toBe("/api/v1/machines/mac/browser/profiles/remote_strict/cookies");
  });

  it("applies a requested remote profile when the capability arrives before a manual switch and keeps later picks", async () => {
    const seen: Seen[] = [];
    const privatePath = "/api/v1/machines/mac/browser/profiles/remote_private_allowed/cookies";
    const strictPath = "/api/v1/machines/mac/browser/profiles/remote_strict/cookies";
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://hub");
      seen.push({ method: "GET", path: url.pathname, search: url.search });
      return Promise.resolve(json({ sites: url.pathname === privatePath ? [{ domain: "private-only.example", count: 1 }] : [] }));
    }));
    act(() => root.render(<BrowserLogins mid="mac" online initialProfile="remote_private_allowed" />));
    await flush();
    expect(host.querySelector("select[data-browser-logins-profile-select]")).toBeNull();
    expect(seen.at(-1)?.path).toBe(legacyPath);

    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies initialProfile="remote_private_allowed" />));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("remote_private_allowed");
    expect(seen.at(-1)?.path).toBe(privatePath);
    expect(listed()).toEqual(["private-only.example"]);

    act(() => selectProfile("remote_strict"));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("remote_strict");
    expect(seen.at(-1)?.path).toBe(strictPath);
    const callsBefore = seen.length;

    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies assistantAvailable={false} initialProfile="remote_private_allowed" />));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("remote_strict");
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies initialProfile="remote_private_allowed" />));
    await flush();
    expect(host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]")?.value).toBe("remote_strict");
    expect(seen).toHaveLength(callsBefore);
  });

  it("renders and requests the profile selector without feature modules (core-only compatible)", async () => {
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://hub");
      return Promise.resolve(json({ sites: url.pathname.includes("/profiles/remote_strict/") ? [{ domain: "core.example", count: 1 }] : [] }));
    }));
    act(() => root.render(<BrowserLogins mid="mac" online remoteBrowserCookies initialProfile="remote_strict" />));
    await flush();
    expect(host.querySelector("select[data-browser-logins-profile-select]")).toBeTruthy();
    expect(listed()).toEqual(["core.example"]);
  });
});

describe("browser cookie profiles", () => {
  it("keeps the assistant browser on the legacy route and sends remote profiles to the profiles route", () => {
    expect(browserCookiesPath("mac", "")).toBe("/machines/mac/browser/cookies");
    expect(browserCookiesPath("mac", "remote_strict")).toBe("/machines/mac/browser/profiles/remote_strict/cookies");
    expect(browserCookiesPath("mac", "remote_private_allowed")).toBe("/machines/mac/browser/profiles/remote_private_allowed/cookies");
    expect(browserCookiesPath("my mac", "remote_strict")).toBe("/machines/my%20mac/browser/profiles/remote_strict/cookies");
  });

  it("omits the profile in the assistant import body and names it for remote profiles", () => {
    const cookies = [{ name: "sid", value: "v", domain: "example.com" }];
    expect(browserCookieImportBody("", cookies)).toEqual({ cookies });
    expect(browserCookieImportBody("remote_strict", cookies)).toEqual({ profile: "remote_strict", cookies });
    expect(browserCookieImportBody("remote_private_allowed", cookies)).toEqual({ profile: "remote_private_allowed", cookies });
  });

  it("accepts only the closed remote profile set", () => {
    expect(isRemoteBrowserCookieProfile("remote_strict")).toBe(true);
    expect(isRemoteBrowserCookieProfile("remote_private_allowed")).toBe(true);
    for (const bad of ["", "assistant", "remote_strict ", "REMOTE_STRICT", null, undefined, 1]) {
      expect(isRemoteBrowserCookieProfile(bad)).toBe(false);
    }
  });

  it("links to the machine page with a remote profile preselected and parses only that hash", () => {
    expect(browserSigninsPath("mac", "remote_strict")).toBe("/machines/mac/management#browser-signins=remote_strict");
    expect(browserSigninsPath("mac", "remote_private_allowed")).toBe("/machines/mac/management#browser-signins=remote_private_allowed");
    expect(parseBrowserSigninsHash("#browser-signins=remote_strict")).toBe("remote_strict");
    expect(parseBrowserSigninsHash("#browser-signins=remote_private_allowed")).toBe("remote_private_allowed");
    for (const bad of ["", "#agy-accounts", "#browser-signins=", "#browser-signins=assistant", "#browser-signins=remote_strict "]) {
      expect(parseBrowserSigninsHash(bad)).toBeUndefined();
    }
  });
});

describe("MachineDetail remote browser sign-ins without the assistant browser", () => {
  type Seen = { method: string; path: string; search: string };
  const legacyPath = "/api/v1/machines/mac/browser/cookies";
  const strictPath = "/api/v1/machines/mac/browser/profiles/remote_strict/cookies";
  const privatePath = "/api/v1/machines/mac/browser/profiles/remote_private_allowed/cookies";
  const browserInfo = { enabled: true, installed: true, set_up: true, ready: true, version: "0.6.2", imported: false, analytics: "off" };
  let seen: Seen[] = [];
  const machineSelect = () => host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]");
  const optionValues = () => [...(machineSelect()?.options ?? [])].map((o) => o.value);
  function serveBrowser(browser = browserInfo) {
    seen = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://hub");
      const method = init?.method ?? "GET";
      seen.push({ method, path: url.pathname, search: url.search });
      if (url.pathname === strictPath) return Promise.resolve(json({ sites: [{ domain: "strict.example", count: 2 }] }));
      if (url.pathname === privatePath) return Promise.resolve(json({ sites: [{ domain: "private.example", count: 1 }] }));
      if (url.pathname === legacyPath) return Promise.resolve(json({ sites: [{ domain: "assistant.example", count: 1 }] }));
      if (url.pathname === "/api/v1/machines/mac/browser") return Promise.resolve(json(browser));
      if (url.pathname.endsWith("/launchers")) return Promise.resolve(json({ launchers: [] }));
      if (url.pathname.includes("/execution/health")) return Promise.resolve(json({ records: [] }));
      return Promise.resolve(json({}));
    }));
  }

  it("mounts #browser-signins and defaults to remote_strict with only remote profiles", async () => {
    fake.machines = [{ id: "mac", name: "Demo Mac", online: true, remote_browser_cookies: true }];
    serveBrowser();
    window.history.replaceState(null, "", "/machines/mac/management");
    act(() => root.render(<MachineDetail mid="mac" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector("#browser-signins")).not.toBeNull();
    expect(host.querySelector('[data-testid="browser-section"]')).toBeNull();
    expect(optionValues()).toEqual(["remote_strict", "remote_private_allowed"]);
    expect(machineSelect()?.value).toBe("remote_strict");
    expect(host.querySelectorAll("[data-browser-logins-site]")).toHaveLength(1);
    expect(seen).toContainEqual({ method: "GET", path: strictPath, search: "" });
    expect(seen.some((r) => r.path === legacyPath)).toBe(false);
    expect(seen.some((r) => r.method === "GET" && r.path === "/api/v1/machines/mac/browser")).toBe(false);
  });

  it("opens the hash-targeted strict profile and scrolls it into view", async () => {
    fake.machines = [{ id: "mac", name: "Demo Mac", online: true, remote_browser_cookies: true }];
    serveBrowser();
    window.history.replaceState(null, "", "/machines/mac/management#browser-signins=remote_strict");
    act(() => root.render(<MachineDetail mid="mac" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector("#browser-signins")).not.toBeNull();
    expect(machineSelect()?.value).toBe("remote_strict");
    expect(optionValues()).toEqual(["remote_strict", "remote_private_allowed"]);
    expect(scrollIntoView).toHaveBeenCalled();
    expect(seen).toContainEqual({ method: "GET", path: strictPath, search: "" });
    expect(seen.some((r) => r.path === legacyPath)).toBe(false);
  });

  it("opens a hash-targeted private-network profile without falling back to the assistant route", async () => {
    fake.machines = [{ id: "mac", name: "Demo Mac", online: true, remote_browser_cookies: true }];
    serveBrowser();
    window.history.replaceState(null, "", "/machines/mac/management#browser-signins=remote_private_allowed");
    act(() => root.render(<MachineDetail mid="mac" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(machineSelect()?.value).toBe("remote_private_allowed");
    expect(seen).toContainEqual({ method: "GET", path: privatePath, search: "" });
    expect(seen.some((r) => r.path === legacyPath)).toBe(false);
  });

  it("hides the unavailable assistant profile when the browser exists but setup is not done", async () => {
    fake.machines = [{ id: "mac", name: "Demo Mac", online: true, remote_browser_cookies: true, browser: { ...browserInfo, set_up: false, ready: false } }];
    serveBrowser({ ...browserInfo, set_up: false, ready: false });
    window.history.replaceState(null, "", "/machines/mac/management");
    act(() => root.render(<MachineDetail mid="mac" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector("#browser-signins")).not.toBeNull();
    expect(optionValues()).toEqual(["remote_strict", "remote_private_allowed"]);
    expect(machineSelect()?.value).toBe("remote_strict");
    expect(seen).toContainEqual({ method: "GET", path: strictPath, search: "" });
    expect(seen.some((r) => r.path === legacyPath)).toBe(false);
  });

  it("keeps all three profiles with the assistant default when the browser is set up and remote profiles exist", async () => {
    fake.machines = [{ id: "mac", name: "Demo Mac", online: true, remote_browser_cookies: true, browser: browserInfo }];
    serveBrowser(browserInfo);
    window.history.replaceState(null, "", "/machines/mac/management");
    act(() => root.render(<MachineDetail mid="mac" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector('[data-testid="browser-section"]')).not.toBeNull();
    expect(optionValues()).toEqual(["", "remote_strict", "remote_private_allowed"]);
    expect(machineSelect()?.value).toBe("");
    expect(seen).toContainEqual({ method: "GET", path: legacyPath, search: "" });
    expect(seen.some((r) => r.path.startsWith("/api/v1/machines/mac/browser/profiles/"))).toBe(false);
  });
});
