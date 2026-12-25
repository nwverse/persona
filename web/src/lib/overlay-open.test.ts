// @vitest-environment jsdom
// Subject-aware overlay detection: a target inside the narrow side panel's own dialog keeps its keys; a distinct
// dialog, menu or the palette above it (or earlier overlays such as the sidebar drawer behind it) follow the DOM order.
import { afterEach, describe, expect, it, vi } from "vitest";
import { overlayAbove, overlayOpen } from "./overlay-open";

afterEach(() => {
  document.body.innerHTML = "";
});

function panel(content: string): HTMLElement {
  document.body.innerHTML = `<aside data-side-panel role="dialog" aria-modal="true" aria-label="Agent">${content}</aside>`;
  return document.querySelector<HTMLElement>("[data-side-panel]")!;
}

describe("overlayAbove", () => {
  it("is false with no overlay and ignores a closing or inert one", () => {
    document.body.innerHTML = '<button id="card">Card</button>';
    const card = document.getElementById("card")!;
    expect(overlayAbove(card)).toBe(false);
    expect(overlayOpen()).toBe(false);
    document.body.innerHTML += '<div data-closing><div role="dialog"></div></div><div inert><div role="menu"></div></div>';
    expect(overlayAbove(card)).toBe(false);
    expect(overlayOpen()).toBe(false);
  });

  it("ignores the dialog that hosts the subject and an earlier overlay behind it", () => {
    const aside = panel('<div data-card-keys><button data-permission-action="allow">Allow</button></div>');
    document.body.insertAdjacentHTML("afterbegin", '<div role="dialog" aria-modal="true" aria-label="Sidebar" data-earlier-dialog></div>');
    const earlier = document.querySelector("[data-earlier-dialog]");
    expect(earlier).not.toBeNull();
    expect(earlier!.compareDocumentPosition(aside) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const card = aside.querySelector("[data-card-keys]")!;
    expect(overlayAbove(card)).toBe(false);
    expect(overlayOpen()).toBe(true);
  });

  it("blocks for a distinct dialog, menu, palette or bare aria-modal later in DOM order", () => {
    const aside = panel('<div data-card-keys><button data-permission-action="allow">Allow</button></div>');
    const card = aside.querySelector("[data-card-keys]")!;
    for (const markup of [
      '<div role="dialog" aria-modal="true"></div>',
      '<div role="menu"></div>',
      '<div role="alertdialog"></div>',
      '<div aria-modal="true"></div>',
      "<dialog open></dialog>",
      '<div data-shortcut-layer></div>',
    ]) {
      document.body.insertAdjacentHTML("beforeend", markup);
      expect(overlayAbove(card), markup).toBe(true);
      document.body.lastElementChild!.remove();
      expect(overlayAbove(card), markup).toBe(false);
    }
  });

  it("blocks for an overlay nested in the hosting panel and ignores nested hosting ancestors", () => {
    const aside = panel("<div data-card-keys></div>");
    const card = aside.querySelector("[data-card-keys]")!;
    aside.insertAdjacentHTML("beforeend", '<div role="menu"></div>');
    expect(overlayAbove(card)).toBe(true);
    aside.querySelector('[role="menu"]')!.remove();

    const inner = document.createElement("div");
    inner.setAttribute("role", "dialog");
    inner.setAttribute("aria-modal", "true");
    card.replaceWith(inner);
    inner.append(card);
    expect(overlayAbove(card)).toBe(false);
  });

  it("treats any overlay as above a subject on the page with no hosting dialog", () => {
    document.body.innerHTML = '<div role="dialog" aria-modal="true"></div><button id="page">Page</button>';
    expect(overlayAbove(document.getElementById("page"))).toBe(true);
    expect(overlayAbove(null)).toBe(true);
  });

  it("fails closed for a detached subject in a detached host while the page has an open overlay", () => {
    document.body.innerHTML = '<div role="dialog" aria-modal="true"></div>';
    const host = document.createElement("div");
    host.setAttribute("role", "dialog");
    host.setAttribute("aria-modal", "true");
    const subject = document.createElement("div");
    host.append(subject);
    expect(host.isConnected).toBe(false);
    // Disconnected compareDocumentPosition direction is implementation-specific; pin the PRECEDING form so removing
    // the isConnected guard fails this test instead of passing on engines that report FOLLOWING.
    const ordering = vi.spyOn(host, "compareDocumentPosition").mockReturnValue(
      Node.DOCUMENT_POSITION_DISCONNECTED | Node.DOCUMENT_POSITION_IMPLEMENTATION_SPECIFIC | Node.DOCUMENT_POSITION_PRECEDING,
    );
    expect(overlayAbove(subject)).toBe(true);
    expect(ordering).not.toHaveBeenCalled();
    // With no open overlay in the document there is still nothing above the subject.
    document.body.innerHTML = "";
    expect(overlayAbove(subject)).toBe(false);
    ordering.mockRestore();
  });
});
