// The file panel's image pinch (#23169): the same zoom model as the chat viewer. Its gestures: ImageView.test.tsx.
import { describe, expect, it } from "vitest";
import { IDENTITY } from "../../../lib/image-zoom";
import { fittedIn, viewStyle } from "./image-pinch";

const rect = (left: number, top: number, width: number, height: number) => ({ left, top, width, height, right: left + width, bottom: top + height, x: left, y: top, toJSON() {} }) as DOMRect;

describe("fittedIn", () => {
  it("reads the 1× box back from a picture drawn zoomed and moved", () => {
    const canvas = rect(100, 50, 400, 300);
    expect(fittedIn(rect(150, 100, 300, 200), canvas, IDENTITY)).toEqual({ fit: { x: 50, y: 50, width: 300, height: 200 }, area: { width: 400, height: 300 } });
    // drawn at 2× moved by (-100, -60): the same fitted box
    expect(fittedIn(rect(50, 40, 600, 400), canvas, { scale: 2, x: -100, y: -60 }).fit).toEqual({ x: 50, y: 50, width: 300, height: 200 });
  });
});

describe("viewStyle", () => {
  it("draws nothing at fit and the view once zoomed", () => {
    expect(viewStyle(IDENTITY).transform).toBeUndefined();
    expect(viewStyle({ scale: 2, x: -10, y: 5 })).toEqual({ transform: "translate(-10px, 5px) scale(2)", transition: "none" });
  });
});
