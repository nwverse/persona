// @vitest-environment jsdom
// @vitest-environment-options {"url":"http://p-0123456789abcdef0123456789abcdef.persona.localhost:32123/work"}
import { afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { installSpaceProFileInput } from "./spacepro-file-input";

const prefix = "application/x-persona-pick-";
const confirm = (id: string, finish: boolean) => window.__personaSpaceProFileInput?.(id, finish);

function input(accept?: string): HTMLInputElement {
  const element = document.createElement("input");
  element.type = "file";
  if (accept !== undefined) element.accept = accept;
  document.body.append(element);
  return element;
}

function click(element: HTMLInputElement): string {
  element.click();
  return element.accept.split(",").find((type) => type.startsWith(prefix))?.slice(prefix.length) ?? "";
}

describe("PICO workspace document chooser", () => {
  beforeAll(installSpaceProFileInput);
  beforeEach(() => { Object.defineProperty(navigator, "userActivation", { configurable: true, value: { isActive: true } }); });
  afterEach(() => {
    document.body.replaceChildren();
    history.replaceState(null, "", "/work");
  });

  it("binds one native request and result to the same input and restores its accepted types", async () => {
    const field = input(".pdf,image/*");
    field.multiple = true;
    const id = click(field);
    expect(id).toMatch(/^[a-f0-9]{32}$/);
    expect(confirm(id, true)).toBe(false);
    expect(confirm(id, false)).toBe(true);
    expect(confirm(id, false)).toBe(false);
    expect(confirm(id, true)).toBe(true);
    expect(confirm(id, true)).toBe(false);
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(field.accept).toBe(".pdf,image/*");
  });

  it("rejects previews, clicks without user activation, and fabricated chooser parameters", () => {
    const frame = document.createElement("iframe");
    document.body.append(frame);
    const nested = frame.contentDocument!.createElement("input");
    nested.type = "file";
    frame.contentDocument!.body.append(nested);
    expect(click(nested)).toBe("");
    expect(confirm("a".repeat(32), false)).toBe(false);
    Object.defineProperty(navigator, "userActivation", { configurable: true, value: { isActive: false } });
    expect(click(input())).toBe("");
  });

  it("does not deliver a late result after a route change or input replacement", () => {
    const field = input();
    const first = click(field);
    expect(confirm(first, false)).toBe(true);
    history.pushState(null, "", "/another");
    expect(confirm(first, true)).toBe(false);
    const second = click(input());
    expect(confirm(second, false)).toBe(true);
    document.body.replaceChildren();
    expect(confirm(second, true)).toBe(false);
    expect(confirm(first, true)).toBe(false);
  });

  it("invalidates selections on back navigation even when the input survives", () => {
    const id = click(input());
    expect(confirm(id, false)).toBe(true);
    window.dispatchEvent(new PopStateEvent("popstate"));
    expect(confirm(id, true)).toBe(false);
  });
});
