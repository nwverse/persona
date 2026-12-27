// A trackpad pinch (or ⌘ / Ctrl + wheel) on an image in the file panel zooms the picture, not the page (#23169), with the
// chat viewer's zoom model (lib/image-zoom.ts: 1–6× at the pointer, never pulled off an edge) and its gestures
// (lib/zoom-gestures.ts). At fit a scroll is the panel's. Once zoomed a scroll or a drag moves the picture, and a double
// click or 0 goes back to fit.
import { useEffect, useRef, useState, type CSSProperties, type KeyboardEvent, type PointerEvent, type RefObject } from "react";
import { clampView, IDENTITY, isZoomed, panView, zoomAt, type Point, type Rect, type Size, type View } from "../../../lib/image-zoom";
import { listenZoomGestures } from "../../../lib/zoom-gestures";

/** Where the picture sits at 1× in the canvas, from its on-screen box drawn under `v`, and the canvas's size. */
export function fittedIn(picture: DOMRect, canvas: DOMRect, v: View): { fit: Rect; area: Size } {
  return {
    fit: { x: picture.left - canvas.left - v.x, y: picture.top - canvas.top - v.y, width: picture.width / v.scale, height: picture.height / v.scale },
    area: { width: canvas.width, height: canvas.height },
  };
}

/** The CSS that draws `v` on the picture (its origin is the fitted top-left, as lib/image-zoom.ts counts). Without a
 *  transition: Reduce Motion gives every element a 1 ms one, and the box read for the next step would be a step behind. */
export function viewStyle(v: View): CSSProperties {
  return { transform: isZoomed(v) ? `translate(${v.x}px, ${v.y}px) scale(${v.scale})` : undefined, transition: "none" };
}

export function useImagePinch(canvas: RefObject<HTMLElement | null>, picture: RefObject<HTMLElement | null>, key: string) {
  const [view, setView] = useState<View>(IDENTITY);
  const viewRef = useRef(view);
  viewRef.current = view;
  const drag = useRef<Point | null>(null);
  const [dragging, setDragging] = useState(false);
  // another picture (a fallback, another file) starts at fit
  useEffect(() => setView(IDENTITY), [key]);

  const geometry = () => {
    const c = canvas.current,
      p = picture.current;
    return c && p ? fittedIn(p.getBoundingClientRect(), c.getBoundingClientRect(), viewRef.current) : null;
  };

  // React's wheel listener is passive, so it could not keep the browser from zooming the page
  useEffect(() => {
    const el = canvas.current;
    if (!el) return;
    /** A change from the latest view (several events can land before a render). */
    const update = (f: (v: View, fit: Rect, area: Size) => View) => {
      const g = geometry();
      if (g && g.fit.width > 0 && g.fit.height > 0) setView((v) => f(clampView(v, g.fit, g.area), g.fit, g.area));
    };
    return listenZoomGestures(el, {
      pan: (dx, dy) => {
        if (!isZoomed(viewRef.current)) return false;
        update((v, fit, area) => panView(v, dx, dy, fit, area));
      },
      zoom: (factor, at) => {
        const r = el.getBoundingClientRect();
        const p = { x: at.clientX - r.left, y: at.clientY - r.top };
        update((v, fit, area) => zoomAt(v, factor, p, fit, area));
      },
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const zoomed = isZoomed(view);
  const reset = () => setView(IDENTITY);
  const handlers = {
    onPointerDown: (e: PointerEvent<HTMLElement>) => {
      if (!zoomed || e.button !== 0) return;
      drag.current = { x: e.clientX, y: e.clientY };
      e.currentTarget.setPointerCapture?.(e.pointerId);
      setDragging(true);
    },
    onPointerMove: (e: PointerEvent<HTMLElement>) => {
      const last = drag.current,
        g = geometry();
      if (!last || !g) return;
      drag.current = { x: e.clientX, y: e.clientY };
      setView((v) => panView(clampView(v, g.fit, g.area), e.clientX - last.x, e.clientY - last.y, g.fit, g.area));
    },
    onPointerUp: () => {
      drag.current = null;
      setDragging(false);
    },
    onPointerCancel: () => {
      drag.current = null;
      setDragging(false);
    },
    onDoubleClick: () => {
      if (zoomed) reset();
    },
    onKeyDown: (e: KeyboardEvent<HTMLElement>) => {
      if (zoomed && e.key === "0" && !e.metaKey && !e.ctrlKey && !e.altKey) {
        e.preventDefault();
        reset();
      }
    },
  };
  return { view, zoomed, dragging, handlers };
}
