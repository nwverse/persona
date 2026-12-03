// @vitest-environment jsdom
// ui/use-panel-motion.ts: an opening per panel shown, never another for a panel already in its place whose motion was
// turned off and on again (the session overview hidden while a detail it opened takes the side panel).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const calls = vi.hoisted(() => ({ open: 0, close: 0, closed: [] as (() => void)[] }));
vi.mock("./panel-motion", () => ({
  canMove: () => true,
  panelMotion: () => ({
    open: () => { calls.open++; },
    close: (done: () => void) => { calls.close++; calls.closed.push(done); },
    stop: () => {},
  }),
}));
import { usePanelMotion } from "./use-panel-motion";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  calls.open = 0;
  calls.close = 0;
  calls.closed = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

function Panel({ value, enabled }: { value: string | null; enabled: boolean }) {
  const p = usePanelMotion(value, { enabled, side: "right", push: true, page: () => null, float: () => {} });
  return p.shown == null ? null : <aside ref={p.ref}>{p.shown}</aside>;
}
const show = (value: string | null, enabled = true) => act(() => root.render(<Panel value={value} enabled={enabled} />));

it("opens a panel once, and not again when its motion is turned off and on while it stays", () => {
  show("files");
  expect(calls.open).toBe(1);
  show("files", false); // hidden from motion (another panel took its place for a while)
  show("files", true);
  expect(calls.open).toBe(1);
});

it("opens again after it went, and turns back when opened while it goes", () => {
  show("files");
  show(null);
  expect(calls.close).toBe(1);
  show("files"); // opened again before the closing ended
  expect(calls.open).toBe(2);
  show(null);
  act(() => calls.closed.at(-1)!());
  show("files");
  expect(calls.open).toBe(3);
});
