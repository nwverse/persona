// @vitest-environment jsdom
// The whole stylesheet cannot be had while the owner stays in the main conversation, then opens a page or a dialog:
// a deploy took the file away (404), the network is gone, nothing answers. Each with and without a part of the drawn
// chat that loads on demand: that one waited for the file, so the chat went away with it (#39902).
import { act, Suspense, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PART, stylesServer } from "../lib/rest-styles.test-fixture";
import type { Route } from "../lib/router";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type How = "404" | "offline" | "no answer";
const CHAT: Route = { name: "persona" };
const SETTINGS: Route = { name: "settings" };

let host: HTMLElement;
let root: Root;
let show: (route: Route, dialog?: boolean) => Promise<void>;

let server: ReturnType<typeof stylesServer>;

const text = () => host.textContent;
const later = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

/** Until the file is asked for again. */
async function asked() {
  for (let s = 0; !server.out() && s <= 60; s++) await later(1_000);
  expect(server.out()).toBeDefined();
}

/** The request that is out, or the next one, brings the file. */
async function comes() {
  await asked();
  server.out()!.answers().end();
  await later(0);
  await act(async () => server.applies());
}

/** The request that is out, or the next one, ends the way `how` says. */
async function fails(how: How) {
  await asked();
  const request = server.out()!;
  if (how === "404") request.answers(404);
  else if (how === "offline") request.fails();
  await later(how === "no answer" ? 20_000 : 0);
  expect(server.link()).toBeNull();
}

/** Every request fails until the page that waits says that it did not load. */
async function saysSo(how: How) {
  expect(text()).toBe("loading");
  for (let n = 0; text() === "loading" && n < 4; n++) await fails(how);
  expect(text()).toContain("This page didn't load");
}

/** The main conversation as App.tsx draws it, its first messages in, with a `piece` of its own from another chunk. */
async function start(piece: boolean) {
  history.replaceState(null, "", "/");
  document.head.innerHTML = PART;
  const { startI18n, i18nRest } = await import("../i18n");
  const { deferMainRestCatalog, openFirstScreenGate } = await import("../lib/first-screen-gate");
  const { lazyPage } = await import("../lib/lazy-page");
  const { lazyDialog } = await import("./LazyOverlay");
  const { PageBoundary } = await import("./PageBoundary");
  // as hold-lazy-imports.ts wraps every import in the build
  const chunk = <T,>(it: T) => () => Promise.resolve(i18nRest()).then(() => it);
  const Piece = lazyPage(chunk(() => <p>piece</p>));
  const Settings = lazyPage(chunk(() => <p>settings</p>), { routes: ["settings"] });
  const Dialog = lazyDialog(chunk(({ open }: { open: boolean; onClose: () => void }) => (open ? <p>dialog</p> : null)));
  await startI18n("en", deferMainRestCatalog);
  const main = (route: Route): ReactNode =>
    route.name === "settings" ? <Settings /> : <div>chat{piece && <Suspense fallback={null}><Piece /></Suspense>}</div>;
  show = (route, dialog = false) => act(async () => root.render(
    <>
      <PageBoundary page={route.name}>
        <Suspense fallback={<p>loading</p>}>{main(route)}</Suspense>
      </PageBoundary>
      <Dialog open={dialog} onClose={() => {}} />
    </>,
  ));
  await show(CHAT);
  expect(server.asked).toEqual([]); // not before the first messages
  await act(async () => openFirstScreenGate());
  await vi.waitFor(() => expect(server.asked).toHaveLength(1));
  await act(async () => void (await import("../i18n/locales/en/_meta.json?catalog=client-rest" as string))); // the words are in
}

beforeEach(() => {
  vi.resetModules();
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  vi.spyOn(console, "error").mockImplementation(() => {}); // React names the error a boundary caught
  vi.stubGlobal("caches", undefined);
  server = stylesServer();
  sessionStorage.clear();
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  if (server.out()) await comes(); // the module's listeners go with its part
  host.remove();
  document.head.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe.each<How>(["404", "offline", "no answer"])("the whole stylesheet: %s", (how) => {
  describe.each([["without", false], ["with", true]])("%s a part of the chat that loads on demand", (_, piece) => {
    const chat = piece ? "chatpiece" : "chat";

    it("leaves the chat drawn, and is had later without a reload", async () => {
      await start(piece);
      await fails(how);
      await later(3_000);
      expect(text()).toBe(chat);
      await fails(how);
      expect(text()).toBe(chat);
      expect(sessionStorage.length).toBe(0); // no reload by itself (lib/chunk-recovery.ts)
      await comes();
      expect(document.head.querySelectorAll("link")).toHaveLength(1);
      expect(text()).toBe(chat);
    });

    it("a page that needs it says so in its own place; the chat is still there after, and the page opens once it can", async () => {
      await start(piece);
      await fails(how);
      await show(SETTINGS);
      await saysSo(how);
      await show(CHAT);
      await later(3_000);
      expect(text()).toBe(chat);
      await show(SETTINGS);
      expect(text()).toBe("loading"); // opened again, it tries again
      await comes();
      expect(text()).toBe("settings");
      expect(sessionStorage.length).toBe(0);
    });

    it("a page that said so is drawn once the file comes after all", async () => {
      await start(piece);
      await show(SETTINGS);
      await saysSo(how);
      await comes();
      expect(text()).toBe("settings");
    });

    it("a dialog opens all the same", async () => {
      await start(piece);
      await show(CHAT, true);
      await fails(how);
      await later(3_000);
      expect(text()).toBe(`${chat}dialog`);
    });
  });
});

it("a page whose file comes in the moment it gives up is drawn", async () => {
  await start(false);
  await later(3_000);
  await show(SETTINGS);
  const body = server.out()!.answers();
  await later(10_000);
  body.more(); // slow, so the request goes on for longer than the page waits
  body.end();
  await later(9_999);
  expect(text()).toBe("loading");
  await act(async () => {
    vi.advanceTimersByTime(1); // the page gives up
    server.applies();
  });
  expect(document.head.querySelectorAll("link")).toHaveLength(1);
  expect(text()).toBe("settings");
});
