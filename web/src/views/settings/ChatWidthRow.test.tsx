// @vitest-environment jsdom
// Settings › Appearance › Chat width: the three reading widths, their live stream/dock sketch, and the choice kept
// for this browser (ui/look.ts, styles.css --chat-stream-max / --chat-composer-max).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it } from "vitest";
import { t } from "../../i18n";
import { CHAT_WIDTH_KEY } from "../../ui/look";
import { ChatWidthRow } from "./LookSettings";
import { CompactRowHints } from "./SettingsParts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const row = () => host.querySelector<HTMLElement>('[data-settings-row="chat-width"]')!;
const preview = () => host.querySelector<HTMLElement>('[data-appearance-preview="chat-width"]')!;
const radios = () => [...row().querySelectorAll<HTMLButtonElement>('[role="radio"]')];
const bar = (part: "stream" | "composer") => Number.parseFloat(preview().querySelector<HTMLElement>(`[data-preview-chat-${part}]`)!.style.width);

beforeEach(async () => {
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root.render(
      <CompactRowHints.Provider value={true}>
        <ChatWidthRow />
      </CompactRowHints.Provider>,
    );
  });
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  localStorage.clear();
});

it("offers Focus, Comfort and Wide with Comfort chosen and nothing saved", () => {
  expect(radios().map((button) => button.textContent)).toEqual([
    t("ui-look.chat_width_focus"), t("ui-look.chat_width_comfort"), t("ui-look.chat_width_wide"),
  ]);
  expect(radios().map((button) => button.getAttribute("aria-checked"))).toEqual(["false", "true", "false"]);
  expect(localStorage.getItem(CHAT_WIDTH_KEY)).toBeNull();
  const hint = row().querySelector<HTMLElement>("[data-row-hint]")!;
  expect(hint.textContent).toBe(t("ui-look.chat_width_hint"));
  expect(hint.classList.contains("truncate")).toBe(false);
});

it("draws the stream and the wider dock, and follows each choice at once", async () => {
  // Comfort: 880 / 1160 for the stream, 944 / 1160 for the dock.
  expect([bar("stream"), bar("composer")]).toEqual([75.86, 81.38]);
  const [focus, , wide] = radios();
  await act(async () => focus.click());
  expect(localStorage.getItem(CHAT_WIDTH_KEY)).toBe("focus");
  expect(document.documentElement.dataset.chatWidth).toBe("focus");
  expect([bar("stream"), bar("composer")]).toEqual([65.52, 71.03]);
  await act(async () => wide.click());
  expect(localStorage.getItem(CHAT_WIDTH_KEY)).toBe("wide");
  expect(document.documentElement.dataset.chatWidth).toBe("wide");
  // Wide caps the dock below the stream: 1160 / 1160 and 1080 / 1160.
  expect([bar("stream"), bar("composer")]).toEqual([100, 93.1]);
});
