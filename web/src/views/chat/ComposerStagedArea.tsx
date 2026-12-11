// What waits above the composer's input (#29430), in the order the sent message reads it: attachments (pictures, then
// files), references (context chips, forwards, the quote, the comments), then pasted text. Past STAGED_MAX it scrolls
// inside, so the field keeps its room, and fades the edge that has more past it as a folded bubble does (fold-scroll.tsx).
// It clips only while it scrolls: under the cap a tile's corner ×, its touch area and focus rings reach past its edge
// as they do elsewhere.
import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { STAGED_MAX } from "./dock";
import { useFoldScroll } from "./fold-scroll";

export function ComposerStagedArea({ children }: { children: ReactNode }) {
  const outer = useRef<HTMLDivElement>(null);
  const inner = useRef<HTMLDivElement>(null);
  // whether it scrolls, and how tall its items are: a new item under a full area brings back the fade under it
  const [size, setSize] = useState({ scrolls: false, height: 0 });
  const { scrolls } = size;
  useLayoutEffect(() => {
    const box = outer.current;
    const list = inner.current;
    if (!box || !list || typeof ResizeObserver === "undefined") return;
    const measure = () => {
      const height = list.offsetHeight;
      const next = height > box.clientHeight + 1;
      setSize((cur) => (cur.scrolls === next && cur.height === height ? cur : { scrolls: next, height }));
    };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(box);
    ro.observe(list);
    return () => ro.disconnect();
  }, []);
  const { style: fade, ...fold } = useFoldScroll(outer, scrolls, [size.height]);
  return (
    <div
      ref={outer}
      data-composer-staged-area
      {...fold}
      className={scrolls ? "overflow-y-auto overscroll-contain" : undefined}
      style={{ maxHeight: STAGED_MAX, ...fade }}
    >
      <div ref={inner} className="flex flex-col gap-1.5">
        {children}
      </div>
    </div>
  );
}
