// @vitest-environment jsdom
// Files dropped on the live screen's page (#49407): sent to the computer's receive folder, two at a time; a file over
// 2 GB, a switched-off or offline computer and a page left mid-way are each said or handled.
import { act, isValidElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import "../../lib/file-ops"; // loaded ahead: the queue imports it at the first drop, which a slow machine would outwait

const hub = vi.hoisted(() => ({ silent: false, machine: { id: "mac", name: "Studio", online: true, file_transfer: { enabled: true } } }));
const auth = vi.hoisted(() => ({ token: "tok" }));
vi.mock("../../lib/api", async (actual) => ({
  ...(await actual<typeof import("../../lib/api")>()),
  api: () => (hub.silent ? new Promise(() => {}) : Promise.resolve({ machines: [hub.machine] })),
  getToken: () => auth.token,
}));
vi.mock("./ScreenView", () => ({ ScreenView: () => null }));

import { FileDrop } from "./FileDrop";
import { MAX_DROP_BYTES } from "./drop-upload";
import { screenStandalone } from "./standalone";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeXHR {
  static sent: FakeXHR[] = [];
  url = "";
  status = 0;
  responseText = "";
  aborted = false;
  upload: { onprogress?: (e: { loaded: number; total: number; lengthComputable: boolean }) => void } = {};
  onload?: () => void;
  onerror?: () => void;
  onabort?: () => void;
  open(_method: string, url: string) { this.url = url; }
  setRequestHeader() {}
  getResponseHeader() { return null; }
  send() { FakeXHR.sent.push(this); }
  abort() { this.aborted = true; }
  answer(status: number, body: unknown) {
    this.status = status;
    this.responseText = JSON.stringify(body);
    this.onload?.();
  }
}

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const file = (name: string, size = 3) => {
  const f = new File(["abc"], name);
  Object.defineProperty(f, "size", { value: size });
  return f;
};
function drag(type: string, files: File[] = [], folders = 0) {
  const items = [
    ...files.map((f) => ({ kind: "file", getAsFile: () => f, webkitGetAsEntry: () => ({ isDirectory: false }) })),
    ...Array.from({ length: folders }, () => ({ kind: "file", getAsFile: () => file("dir"), webkitGetAsEntry: () => ({ isDirectory: true }) })),
  ];
  const e = new Event(type, { bubbles: true, cancelable: true });
  Object.defineProperty(e, "dataTransfer", { value: { types: ["Files"], files, items, dropEffect: "none" } });
  act(() => void window.dispatchEvent(e));
  return e;
}
const rows = () => [...host.querySelectorAll("li")].map((li) => [li.getAttribute("data-state"), li.textContent ?? ""]);
const target = { mid: "mac", token: "tok", embedded: false, name: "mac", keep: "", unlock: false } as const;
const mount = async () => {
  await act(async () => root.render(<FileDrop target={target}>screen</FileDrop>));
  await flush();
};

beforeEach(() => {
  FakeXHR.sent = [];
  auth.token = "tok";
  hub.silent = false;
  hub.machine = { id: "mac", name: "Studio", online: true, file_transfer: { enabled: true } };
  vi.stubGlobal("XMLHttpRequest", FakeXHR);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("files dropped on the live screen", () => {
  it("names the computer before the drop, and keeps the browser from opening the file", async () => {
    await mount();
    expect(drag("dragover").defaultPrevented).toBe(true);
    expect(host.textContent).toContain(t("screen-share-drop.drop_title", { name: "Studio" }));
    expect(drag("drop", [file("a.txt")]).defaultPrevented).toBe(true);
    expect(host.querySelector("[data-testid=drop-overlay]")).toBeNull();
    await flush();
  });

  it("sends at most two at once to the receive folder, naming no folder, and shows progress and success", async () => {
    await mount();
    drag("drop", [file("a.txt"), file("b.txt"), file("c.txt")]);
    await flush();
    expect(FakeXHR.sent.map((x) => x.url)).toEqual([
      "/api/v1/machines/mac/files?name=a.txt&dest=inbox",
      "/api/v1/machines/mac/files?name=b.txt&dest=inbox",
    ]);
    expect(rows().map((r) => r[0])).toEqual(["sending", "sending", "queued"]);
    act(() => FakeXHR.sent[0].upload.onprogress?.({ loaded: 1, total: 3, lengthComputable: true }));
    expect(host.querySelector("progress")!.value).toBe(1);
    await act(async () => FakeXHR.sent[0].answer(200, { name: "a 2.txt", path: "/home/me/Downloads/Persona/a 2.txt", size: 3 }));
    await flush();
    expect(rows()[0]).toEqual(["done", expect.stringContaining(t("screen-share-drop.saved_as", { file: "a 2.txt" }))]);
    expect(FakeXHR.sent).toHaveLength(3);
  });

  it("refuses a file over 2 GB before a byte goes, and leaves folders out", async () => {
    await mount();
    drag("drop", [file("big.iso", MAX_DROP_BYTES + 1), file("ok.bin", MAX_DROP_BYTES)], 1);
    await flush();
    expect(rows()[0]).toEqual(["failed", expect.stringContaining(t("screen-share-drop.too_large"))]);
    expect(FakeXHR.sent.map((x) => x.url)).toEqual(["/api/v1/machines/mac/files?name=ok.bin&dest=inbox"]);
    expect(host.textContent).toContain(t("screen-share-drop.no_folders"));
  });

  it("says the computer's file transfer switch is off", async () => {
    await mount();
    drag("drop", [file("a.txt")]);
    await flush();
    await act(async () => FakeXHR.sent[0].answer(403, { error: "off", code: "file_transfer_disabled" }));
    await flush();
    expect(rows()[0]).toEqual(["failed", expect.stringContaining(t("screen-share-drop.disabled", { name: "Studio" }))]);
  });

  it("says the computer is offline when the upload fails and the hub says so", async () => {
    await mount();
    drag("drop", [file("a.txt")]);
    await flush();
    hub.machine = { ...hub.machine, online: false };
    await act(async () => FakeXHR.sent[0].onerror?.());
    await flush();
    expect(rows()[0]).toEqual(["failed", expect.stringContaining(t("screen-share-drop.offline", { name: "Studio" }))]);
  });

  it("asks before leaving mid-way, and stops every upload when the page is left", async () => {
    await mount();
    const leave = () => {
      const e = new Event("beforeunload", { cancelable: true });
      window.dispatchEvent(e);
      return e.defaultPrevented;
    };
    expect(leave()).toBe(false);
    drag("drop", [file("a.txt"), file("b.txt"), file("c.txt")]);
    await flush();
    expect(leave()).toBe(true);
    await act(async () => void window.dispatchEvent(new Event("pagehide")));
    await flush();
    expect(FakeXHR.sent).toHaveLength(2); // the waiting one never starts
    expect(FakeXHR.sent.every((x) => x.aborted)).toBe(true);
    expect(rows()).toEqual([]);
    expect(leave()).toBe(false);
  });

  it("stops one upload on Cancel and starts the next", async () => {
    await mount();
    drag("drop", [file("a.txt"), file("b.txt"), file("c.txt")]);
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>("li button")!.click());
    await flush();
    expect(FakeXHR.sent[0].aborted).toBe(true);
    expect(FakeXHR.sent).toHaveLength(3);
    expect(rows()).toHaveLength(2);
  });

  it("takes no drop until the computer's name is known", async () => {
    hub.silent = true;
    await act(async () => root.render(<FileDrop target={target}>screen</FileDrop>));
    drag("dragover");
    expect(host.textContent).toContain(t("screen-share-drop.checking"));
    drag("drop", [file("a.txt")]);
    await flush();
    expect(FakeXHR.sent).toHaveLength(0);
  });

  it("never sends a waiting file under another sign-in", async () => {
    await mount();
    drag("drop", [file("a.txt"), file("b.txt"), file("c.txt")]);
    await flush();
    auth.token = "other";
    await act(async () => FakeXHR.sent[0].answer(200, { name: "a.txt", path: "/a.txt", size: 3 }));
    await flush();
    expect(FakeXHR.sent).toHaveLength(2);
    expect(rows()[2]).toEqual(["failed", expect.stringContaining(t("screen-share-drop.stopped"))]);
  });

  it("does not say nothing was saved when the answer is lost after the whole file went", async () => {
    await mount();
    drag("drop", [file("a.txt")]);
    await flush();
    act(() => FakeXHR.sent[0].upload.onprogress?.({ loaded: 3, total: 3, lengthComputable: true }));
    hub.machine = { ...hub.machine, online: false };
    await act(async () => FakeXHR.sent[0].onerror?.());
    await flush();
    expect(rows()[0]).toEqual(["failed", expect.stringContaining(t("screen-share-drop.unconfirmed", { name: "Studio" }))]);
  });

  it("offers no Cancel once every byte went, and says a refused one was not saved", async () => {
    await mount();
    drag("drop", [file("a.txt")]);
    await flush();
    act(() => FakeXHR.sent[0].upload.onprogress?.({ loaded: 3, total: 3, lengthComputable: true }));
    expect(host.querySelector("li button")).toBeNull();
    hub.machine = { ...hub.machine, online: false };
    await act(async () => FakeXHR.sent[0].answer(503, { error: "offline", code: "node_unreachable", delivered: "none" }));
    await flush();
    expect(rows()[0]).toEqual(["failed", expect.stringContaining(t("screen-share-drop.offline", { name: "Studio" }))]);
  });

  it("is not on in an app's web view or the side panel's frame", () => {
    const wraps = (hash: string) => {
      const page = screenStandalone(`http://localhost/screen/mac${hash}`);
      return isValidElement(page) && page.type === FileDrop;
    };
    expect(wraps("")).toBe(true);
    expect(wraps("#embed=1&token=tok")).toBe(false);
    expect(wraps("#panel=1")).toBe(false);
    expect(wraps("#token=someone-else")).toBe(false);
    vi.stubGlobal("personaScreenAndroid", {}); // an app's web view reloaded after #embed=1 left its address
    expect(wraps("")).toBe(false);
    vi.stubGlobal("personaScreenAndroid", undefined);
    vi.stubGlobal("top", {}); // a frame: the side panel's, reloaded after #panel=1 left its address
    expect(wraps("")).toBe(false);
  });
});
