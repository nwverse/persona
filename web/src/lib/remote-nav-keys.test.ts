import { expect, it } from "vitest";
import { remoteKey } from "./remote-nav-keys";

const ev = (key: string, more: object = {}) => ({ key, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, ...more });

it("reads the names one button has on different remotes", () => {
  for (const [key, code] of [["Enter", "Enter"], ["Enter", "NumpadEnter"], ["Select", ""], ["Accept", ""]] as const) expect(remoteKey(ev(key, { code }))).toBe("confirm");
  for (const key of ["Escape", "BrowserBack", "GoBack", "Backspace"]) expect(remoteKey(ev(key))).toBe("back");
  expect(remoteKey(ev("Unidentified", { keyCode: 461 }))).toBe("back");
  expect(remoteKey(ev("XF86Back", { keyCode: 10009 }))).toBe("back");
  expect(["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"].map((k) => remoteKey(ev(k)))).toEqual(["up", "down", "left", "right"]);
});

it("leaves typing, shortcuts and input methods alone", () => {
  for (const key of ["a", " ", "Tab", "1", "PageDown", "toString"]) expect(remoteKey(ev(key))).toBeNull();
  for (const mod of ["ctrlKey", "metaKey", "altKey", "shiftKey"]) expect(remoteKey(ev("Enter", { [mod]: true }))).toBeNull();
  expect(remoteKey(ev("Enter", { isComposing: true }))).toBeNull();
  expect(remoteKey(ev("Enter", { keyCode: 229 }))).toBeNull();
});
