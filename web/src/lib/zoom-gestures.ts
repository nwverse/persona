// How a mouse wheel and a trackpad move and zoom a picture (#42282), shared by the picture viewer
// (views/chat/ImageViewer.tsx), the enlarged diagram (ui/MermaidViewer.tsx) and pictures in the file panel
// (views/session/files/image-pinch.ts). As in macOS Preview: a scroll moves the picture, the system's own momentum
// included; a pinch, or ⌘ / Ctrl + wheel, zooms at the pointer. The page behind neither scrolls, zooms nor goes back.
// Fingers on a touch screen are each viewer's own pointer events.
import { wheelFactor } from "./image-zoom";

/** Where the pointer is, in the window's coordinates. */
export type At = { clientX: number; clientY: number };

/** Safari's own trackpad pinch: `scale` counts from where the fingers started. Other browsers send Ctrl + wheel. */
type PinchEvent = Event & At & { scale: number };

export interface ZoomGestures {
  /** Move the picture by this many pixels. False: it has nothing to move, and the scroll is the page's. */
  pan: (dx: number, dy: number) => boolean | void;
  /** Zoom by `factor`, keeping what is under the pointer there. */
  zoom: (factor: number, at: At) => void;
}

/** Listens on `el` until the returned function is called. Around a picture, callbacks that do nothing keep the page still. */
export function listenZoomGestures(el: HTMLElement, { pan, zoom }: ZoomGestures): () => void {
  const wheel = (e: WheelEvent) => {
    if (e.ctrlKey || e.metaKey) {
      e.preventDefault();
      zoom(wheelFactor(e), e);
      return;
    }
    const unit = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? el.clientHeight : 1;
    // Shift turns a mouse wheel sideways; some browsers leave that to the page
    const sideways = e.shiftKey && !e.deltaX;
    const dx = (sideways ? e.deltaY : e.deltaX) * unit,
      dy = (sideways ? 0 : e.deltaY) * unit;
    if (pan(-dx, -dy) !== false) e.preventDefault();
  };
  // Two fingers on an iPhone's or iPad's screen send these too, beside the pointer events that already zoom there: the
  // start while the first finger is down, before the second one's touchstart. One finger's end may never come here (a swipe
  // to the next picture takes away what it touched), so one alone does not keep a trackpad from zooming.
  let fingers = 0,
    scale = 1;
  const touch = (e: TouchEvent) => {
    fingers = e.touches.length;
  };
  const start = (e: Event) => {
    scale = 1;
    if (!fingers) e.preventDefault();
  };
  const change = (e: Event) => {
    const now = (e as PinchEvent).scale;
    if (fingers > 1) return;
    e.preventDefault();
    if (!(now > 0)) return;
    zoom(now / scale, e as PinchEvent);
    scale = now;
  };
  el.addEventListener("wheel", wheel, { passive: false });
  for (const type of TOUCH) el.addEventListener(type, touch, { passive: true });
  el.addEventListener("gesturestart", start);
  el.addEventListener("gesturechange", change);
  return () => {
    el.removeEventListener("wheel", wheel);
    for (const type of TOUCH) el.removeEventListener(type, touch);
    el.removeEventListener("gesturestart", start);
    el.removeEventListener("gesturechange", change);
  };
}

const TOUCH = ["touchstart", "touchend", "touchcancel"] as const;
