// @vitest-environment jsdom
// What a wheel, a trackpad and Safari's pinch do over a picture (#42282).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { listenZoomGestures } from "./zoom-gestures";

let el: HTMLDivElement;
let stop: () => void;
const pan = vi.fn<(dx: number, dy: number) => boolean | void>();
const zoom = vi.fn<(factor: number, at: { clientX: number; clientY: number }) => void>();

beforeEach(() => {
  el = document.createElement("div");
  Object.defineProperty(el, "clientHeight", { value: 600 });
  stop = listenZoomGestures(el, { pan, zoom });
});
afterEach(() => {
  stop();
  pan.mockReset();
  zoom.mockReset();
});

const send = <E extends Event>(e: E): E => {
  el.dispatchEvent(e);
  return e;
};
const wheel = (init: WheelEventInit) => send(new WheelEvent("wheel", { cancelable: true, clientX: 30, clientY: 40, ...init }));
const pinch = (type: string, scale: number) => send(Object.assign(new Event(type, { cancelable: true }), { scale, clientX: 30, clientY: 40 }));
const touch = (type: string, fingers: number) => send(Object.assign(new Event(type), { touches: Array.from({ length: fingers }) }));

describe("a scroll", () => {
  it("moves the picture with the fingers, both ways at once, and keeps the page still", () => {
    expect(wheel({ deltaX: 7, deltaY: 12 }).defaultPrevented).toBe(true);
    expect(pan).toHaveBeenCalledExactlyOnceWith(-7, -12);
    expect(zoom).not.toHaveBeenCalled();
  });

  it("counts lines and pages as pixels", () => {
    wheel({ deltaY: 3, deltaMode: 1 });
    wheel({ deltaY: 1, deltaMode: 2 });
    expect(pan.mock.calls.map(([, dy]) => dy)).toEqual([-48, -600]);
  });

  it("goes sideways with Shift, also where the browser leaves that to the page", () => {
    wheel({ deltaY: 100, shiftKey: true });
    wheel({ deltaX: 100, shiftKey: true });
    for (const [dx, dy] of pan.mock.calls) {
      expect(dx).toBe(-100);
      expect(dy).toBeCloseTo(0);
    }
  });

  it("is the page's when the picture has nothing to move", () => {
    pan.mockReturnValue(false);
    expect(wheel({ deltaY: 12 }).defaultPrevented).toBe(false);
  });
});

describe("a pinch", () => {
  it.each(["ctrlKey", "metaKey"] as const)("zooms at the pointer with %s and a wheel, never the page", (key) => {
    expect(wheel({ deltaY: -10, [key]: true }).defaultPrevented).toBe(true);
    expect(zoom).toHaveBeenCalledOnce();
    expect(zoom.mock.calls[0][0]).toBeGreaterThan(1);
    expect(zoom.mock.calls[0][1]).toMatchObject({ clientX: 30, clientY: 40 });
    expect(pan).not.toHaveBeenCalled();
  });

  it("follows Safari's fingers, each pinch from where it starts", () => {
    expect(pinch("gesturestart", 1).defaultPrevented).toBe(true);
    expect(pinch("gesturechange", 1.5).defaultPrevented).toBe(true);
    pinch("gesturechange", 3);
    pinch("gestureend", 3);
    pinch("gesturestart", 1);
    pinch("gesturechange", 0.5);
    expect(zoom.mock.calls.map(([factor]) => factor)).toEqual([1.5, 2, 0.5]);
    expect(zoom.mock.calls[0][1]).toMatchObject({ clientX: 30, clientY: 40 });
  });

  it("leaves two fingers on a touch screen to the viewer's pointer events", () => {
    // iOS starts the gesture as the second finger lands, before that finger's touchstart
    touch("touchstart", 1);
    expect(pinch("gesturestart", 1).defaultPrevented).toBe(false);
    touch("touchstart", 2);
    expect(pinch("gesturechange", 2).defaultPrevented).toBe(false);
    expect(zoom).not.toHaveBeenCalled();
    touch("touchend", 0);
    // a trackpad again, also after one finger whose end was never heard
    touch("touchstart", 1);
    pinch("gesturestart", 1);
    pinch("gesturechange", 2);
    expect(zoom).toHaveBeenCalledOnce();
  });
});

it("stops listening", () => {
  stop();
  wheel({ deltaY: 12 });
  wheel({ deltaY: 12, ctrlKey: true });
  pinch("gesturechange", 2);
  expect(pan).not.toHaveBeenCalled();
  expect(zoom).not.toHaveBeenCalled();
});
