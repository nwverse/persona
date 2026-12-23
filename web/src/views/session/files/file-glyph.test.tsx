// @vitest-environment jsdom
// The table of file icons loads after the first screen (#39882): until it is in, a file's icon is an empty frame that
// already takes its place, and then it is drawn without the page being drawn again.
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";

afterEach(() => {
  vi.doUnmock("./file-kinds");
  vi.unstubAllGlobals();
});

it("holds a file icon's place until the table is in, and draws a folder at once", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.resetModules();
  const kinds = await vi.importActual<typeof import("./file-kinds")>("./file-kinds");
  let arrive = () => {};
  const arrival = new Promise<void>((resolve) => (arrive = resolve));
  vi.doMock("./file-kinds", async () => {
    await arrival;
    return kinds;
  });
  const { FileGlyph, fileKinds } = await import("./file-glyph");
  await (await import("../../../ui/icon-library/Icon")).loadLaterIcons();
  const host = document.createElement("div");
  const root = createRoot(host);
  const icons = () => [...host.querySelectorAll("svg")].map((svg) => ({ frame: [svg.getAttribute("width"), svg.getAttribute("height"), svg.getAttribute("class")], drawn: svg.childElementCount > 0 }));
  await act(async () => root.render(<><FileGlyph name="clip.mp4" inline /><FileGlyph name="notes.md" size={14} /><FileGlyph name="src" dir size={14} /></>));
  const before = icons();
  expect(before.map((icon) => icon.drawn)).toEqual([false, false, true]);
  await act(async () => {
    arrive();
    await fileKinds.load();
  });
  expect(icons()).toEqual(before.map((icon) => ({ ...icon, drawn: true })));
  act(() => root.unmount());
});
