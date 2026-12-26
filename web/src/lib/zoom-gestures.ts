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
  // Two fingers on an iPad's screen send these too, beside the pointer events that already zoom there. One finger does
  // not, and its end may never come here: a swipe to the next picture takes away what it touched.
  let touching = false,
    scale = 1;
  const touch = (e: TouchEvent) => {
    touching = e.touches.length > 1;
  };
  const pinch = (e: Event) => {
    if (touching) return;
    e.preventDefault();
    const now = (e as PinchEvent).scale;
    if (e.type === "gesturechange" && now > 0) zoom(now / scale, e as PinchEvent);
    scale = e.type === "gesturechange" && now > 0 ? now : 1;
  };
  el.addEventListener("wheel", wheel, { passive: false });
  for (const type of TOUCH) el.addEventListener(type, touch, { passive: true });
  for (const type of PINCH) el.addEventListener(type, pinch);
  return () => {
    el.removeEventListener("wheel", wheel);
    for (const type of TOUCH) el.removeEventListener(type, touch);
    for (const type of PINCH) el.removeEventListener(type, pinch);
  };
}

const TOUCH = ["touchstart", "touchend", "touchcancel"] as const;
const PINCH = ["gesturestart", "gesturechange"] as const;
