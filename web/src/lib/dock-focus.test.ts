// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { COMPOSER_INPUT, focusTaken, isComposerTypingKey, lostWith } from "./dock-focus";

afterEach(() => {
  document.body.innerHTML = "";
});

describe("lostWith (#5154)", () => {
  it("is lost when the focused button left the page and the body has the focus", () => {
    const b = document.createElement("button");
    document.body.append(b);
    b.focus();
    b.remove();
    expect(lostWith(b, document.activeElement, document.body)).toBe(true);
  });

  it("is lost when the button was disabled while it sends", () => {
    const b = document.createElement("button");
    document.body.append(b);
    b.disabled = true;
    expect(lostWith(b, document.body, document.body)).toBe(true);
  });

  it("is lost when its fieldset was disabled", () => {
    const f = document.createElement("fieldset");
    const b = document.createElement("button");
    f.append(b);
    document.body.append(f);
    f.disabled = true;
    expect(lostWith(b, null, document.body)).toBe(true);
  });

  it("is not lost while something else has the focus", () => {
    const b = document.createElement("button");
    const other = document.createElement("textarea");
    document.body.append(other);
    expect(lostWith(b, other, document.body)).toBe(false);
  });

  it("is not lost when the button is still there and usable (a click on the page's text)", () => {
    const b = document.createElement("button");
    document.body.append(b);
    expect(lostWith(b, document.body, document.body)).toBe(false);
  });

  it("is not lost when nothing above the composer had the focus", () => {
    expect(lostWith(null, document.body, document.body)).toBe(false);
  });
});

describe("focusTaken (#11237)", () => {
  it("is taken by another field or a dialog, not by the body or the composer itself", () => {
    document.body.innerHTML = `<textarea id="own" data-composer-input></textarea><input id="other" /><div role="dialog"><button id="in-dialog">OK</button></div><button id="plain">Go</button>`;
    const own = document.getElementById("own");
    const at = (id: string) => document.getElementById(id);
    expect(focusTaken(document.body, own)).toBe(false);
    expect(focusTaken(own, own)).toBe(false);
    expect(focusTaken(at("other"), own)).toBe(true);
    expect(focusTaken(at("in-dialog"), own)).toBe(true);
    expect(focusTaken(at("plain"), own)).toBe(false);
    expect(document.querySelector(COMPOSER_INPUT)).toBe(own);
  });
});

describe("a chat hosted inside the narrow side panel dialog", () => {
  it("does not treat the hosting panel as an overlay above the composer, but yields to a nested menu or dialog above it", () => {
    document.body.innerHTML = `<aside data-side-panel role="dialog" aria-modal="true" aria-label="Agent">
      <div id="composer"><textarea id="own" data-composer-input></textarea><button id="panel-btn">Panel</button></div>
    </aside>`;
    const own = document.getElementById("own")!;
    const panelBtn = document.getElementById("panel-btn")!;
    const typingKey = () => new KeyboardEvent("keydown", { key: "a" });
    expect(isComposerTypingKey(typingKey(), own)).toBe(true);
    expect(focusTaken(panelBtn, own)).toBe(false);

    const menu = document.createElement("div");
    menu.setAttribute("role", "menu");
    const item = document.createElement("button");
    menu.append(item);
    own.parentElement!.append(menu);
    expect(isComposerTypingKey(typingKey(), own)).toBe(false);
    expect(focusTaken(item, own)).toBe(true);
    menu.remove();

    const above = document.createElement("div");
    above.setAttribute("role", "dialog");
    above.setAttribute("aria-modal", "true");
    const aboveBtn = document.createElement("button");
    above.append(aboveBtn);
    document.body.append(above);
    expect(isComposerTypingKey(typingKey(), own)).toBe(false);
    expect(focusTaken(aboveBtn, own)).toBe(true);
  });
});
