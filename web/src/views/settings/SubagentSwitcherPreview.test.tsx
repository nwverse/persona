// @vitest-environment jsdom
// Settings › Labs "Subagent switcher bar" Before / After miniature (#33014).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it } from "vitest";
import { SubagentSwitcherPreview } from "./SubagentSwitcherPreview";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

it("highlights the matching Before or After miniature as the switch changes", () => {
  act(() => root.render(<SubagentSwitcherPreview on={false} />));
  const box = host.querySelector<HTMLElement>('[data-settings-preview="subagent-switcher"]')!;
  expect(box.getAttribute("data-preview-value")).toBe("off");
  const sidesOff = [...box.querySelectorAll<HTMLElement>("[aria-current]")];
  expect(sidesOff).toHaveLength(1);
  expect(sidesOff[0].getAttribute("data-preview-side")).toBe("current");

  act(() => root.render(<SubagentSwitcherPreview on={true} />));
  expect(box.getAttribute("data-preview-value")).toBe("on");
  const sidesOn = [...box.querySelectorAll<HTMLElement>("[aria-current]")];
  expect(sidesOn).toHaveLength(1);
  expect(sidesOn[0]).not.toBe(sidesOff[0]);
});
