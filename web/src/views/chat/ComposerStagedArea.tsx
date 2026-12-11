// What waits above the composer's input (#29430), in the order the sent message reads it: attachments (pictures, then
// files), references (context chips, forwards, the quote, the comments), then pasted text. Past STAGED_MAX it scrolls
// inside, so the field keeps its room. It clips only while it scrolls: under the cap a tile's corner ×, its touch area
// and focus rings reach past its edge as they do elsewhere.
import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { STAGED_MAX } from "./dock";

export function ComposerStagedArea({ children }: { children: ReactNode }) {
  const outer = useRef<HTMLDivElement>(null);
  const inner = useRef<HTMLDivElement>(null);
  const [scrolls, setScrolls] = useState(false);
  useLayoutEffect(() => {
    const box = outer.current;
    const list = inner.current;
    if (!box || !list || typeof ResizeObserver === "undefined") return;
    const measure = () => setScrolls(list.offsetHeight > box.clientHeight + 1);
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(box);
    ro.observe(list);
    return () => ro.disconnect();
  }, []);
  return (
    <div
      ref={outer}
      data-composer-staged-area
      data-scroll-box={scrolls ? "" : undefined}
      className={scrolls ? "overflow-y-auto overscroll-contain" : undefined}
      style={{ maxHeight: STAGED_MAX }}
    >
      <div ref={inner} className="flex flex-col gap-1.5">
        {children}
      </div>
    </div>
  );
}
