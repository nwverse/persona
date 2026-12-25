// @vitest-environment jsdom
// Shared narrow-overlay focus helpers (lib/page-focus.ts): the page opener is a connected control outside both
// overlays and dialogs, and the page fallback picks a visible non-text control or the page itself, never body.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { focusPageFallback, isTextField, pageOpener, visibleFocusables } from "./page-focus";

let shell: HTMLDivElement;
let main: HTMLElement;

beforeEach(() => {
  vi.spyOn(Element.prototype, "getClientRects").mockImplementation(function (this: Element) {
    return (this.matches(".hidden") ? [] : [{}]) as unknown as DOMRectList;
  });
  shell = document.createElement("div");
  shell.setAttribute("data-app-shell", "");
  main = document.createElement("main");
  shell.append(main);
  document.body.append(shell);
});

afterEach(() => {
  shell.remove();
  vi.restoreAllMocks();
});

describe("pageOpener", () => {
  it("accepts a connected page control outside both overlays and dialogs", () => {
    const button = document.createElement("button");
    main.append(button);
    expect(pageOpener(button)).toBe(button);
  });

  it("ignores only the supplied inert root, still rejecting a nested inert subtree", () => {
    const button = document.createElement("button");
    main.append(button);
    main.setAttribute("inert", "");
    try {
      expect(pageOpener(button)).toBeNull();
      expect(pageOpener(button, { ignoreInertRoot: main })).toBe(button);

      const nested = document.createElement("div");
      nested.setAttribute("inert", "");
      const nestedButton = document.createElement("button");
      nested.append(nestedButton);
      main.append(nested);
      expect(pageOpener(nestedButton, { ignoreInertRoot: main })).toBeNull();

      const hiddenButton = document.createElement("button");
      hiddenButton.hidden = true;
      const disabledButton = document.createElement("button");
      disabledButton.disabled = true;
      main.append(hiddenButton, disabledButton);
      expect(pageOpener(hiddenButton, { ignoreInertRoot: main })).toBeNull();
      expect(pageOpener(disabledButton, { ignoreInertRoot: main })).toBeNull();
    } finally {
      main.removeAttribute("inert");
    }
  });

  it("rejects an opener inside an inert ancestor outside the ignored inert root", () => {
    const button = document.createElement("button");
    main.append(button);
    main.setAttribute("inert", "");
    shell.setAttribute("inert", "");
    try {
      expect(pageOpener(button, { ignoreInertRoot: main })).toBeNull();
    } finally {
      shell.removeAttribute("inert");
      main.removeAttribute("inert");
    }
  });

  it("rejects body, disconnected controls and controls inside either overlay or a dialog", () => {
    expect(pageOpener(document.body)).toBeNull();
    expect(pageOpener(document.documentElement)).toBeNull();
    const gone = document.createElement("button");
    expect(pageOpener(gone)).toBeNull();
    const disabled = document.createElement("button");
    disabled.disabled = true;
    const hidden = document.createElement("button");
    hidden.hidden = true;
    const inHidden = document.createElement("button");
    const hiddenWrap = document.createElement("div");
    hiddenWrap.hidden = true;
    hiddenWrap.append(inHidden);
    const inert = document.createElement("button");
    const inertWrap = document.createElement("div");
    inertWrap.setAttribute("inert", "");
    inertWrap.append(inert);
    main.append(disabled, hidden, hiddenWrap, inertWrap);
    expect(pageOpener(disabled)).toBeNull();
    expect(pageOpener(hidden)).toBeNull();
    expect(pageOpener(inHidden)).toBeNull();
    expect(pageOpener(inert)).toBeNull();
    const inertButton = inertWrap.querySelector("button")!;
    expect(pageOpener(inertButton)).toBeNull();
    for (const attrs of [
      { "data-side-panel": "" },
      { "data-sidebar-column": "" },
      { role: "dialog" },
      { role: "alertdialog" },
      { role: "menu" },
    ]) {
      const host = document.createElement("div");
      for (const [k, v] of Object.entries(attrs)) host.setAttribute(k, v);
      const control = document.createElement("button");
      host.append(control);
      main.append(host);
      expect(pageOpener(control), JSON.stringify(attrs)).toBeNull();
      host.remove();
    }
  });
});

describe("focusPageFallback", () => {
  it("picks the first visible non-text control, skipping hidden and text controls", () => {
    main.innerHTML = '<button class="hidden">Hidden</button><input aria-label="Search"><button id="visible">Visible</button>';
    focusPageFallback();
    expect(document.activeElement).toBe(main.querySelector("#visible"));
  });

  it("focuses <main> with a temporary tabindex removed on blur when no non-text control is usable", () => {
    main.innerHTML = '<button class="hidden">Hidden</button><input aria-label="Search">';
    focusPageFallback();
    expect(document.activeElement).toBe(main);
    expect(main.getAttribute("tabindex")).toBe("-1");
    main.blur();
    expect(main.hasAttribute("tabindex")).toBe(false);
  });

  it("recognizes text fields and visible focusables", () => {
    main.innerHTML = '<input aria-label="Text"><input type="checkbox" aria-label="Box"><textarea aria-label="Area"></textarea><button class="hidden">Hidden</button><button>Go</button>';
    expect(isTextField(main.querySelector('input[aria-label="Text"]'))).toBe(true);
    expect(isTextField(main.querySelector('input[type="checkbox"]'))).toBe(false);
    expect(isTextField(main.querySelector("textarea"))).toBe(true);
    expect(visibleFocusables(main).map((el) => el.getAttribute("aria-label") ?? el.textContent)).toEqual(["Text", "Box", "Area", "Go"]);
  });
});
