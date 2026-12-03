// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { saveQR } from "./LoginSteps";

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("saves the QR as a PNG blob through the document's ordinary download link", () => {
  vi.useFakeTimers();
  const png = new Blob(["fixture"], { type: "image/png" });
  const url = "blob:http://localhost/fixture";
  const createObjectURL = vi.fn(() => url), revokeObjectURL = vi.fn();
  vi.stubGlobal("URL", { createObjectURL, revokeObjectURL });
  const fillRect = vi.fn();
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({ fillRect } as unknown as CanvasRenderingContext2D);
  const encode = vi.spyOn(HTMLCanvasElement.prototype, "toBlob").mockImplementation((done) => done(png));
  const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
    expect(this.isConnected).toBe(true);
    expect(this.getAttribute("href")).toBe(url);
    expect(this.download).toContain("示例");
    expect(this.download).toMatch(/\.png$/);
  });
  saveQR(["10", "01"], "示例");
  expect(fillRect.mock.calls).toEqual([[0, 0, 72, 72], [24, 24, 12, 12], [36, 36, 12, 12]]);
  expect(encode).toHaveBeenCalledWith(expect.any(Function), "image/png");
  expect(createObjectURL).toHaveBeenCalledWith(png);
  expect(click).toHaveBeenCalledTimes(1);
  expect(document.querySelector("a[download]")).toBeNull();
  expect(revokeObjectURL).not.toHaveBeenCalled();
  vi.runAllTimers();
  expect(revokeObjectURL).toHaveBeenCalledWith(url);
});
