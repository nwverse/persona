// An opened outermost work summary keeps its header at the top of the chat while its steps scroll under it, and the
// header leaves with the summary's last step (#32808; `[data-work-group][data-pin]` in styles.css, WorkGroup.tsx). It is
// stuck there while a 1 px mark at the summary's top is above the chat's view: one IntersectionObserver per scroller
// says so, with no layout read or React state on scroll. Stuck, the header spans its row with Collapse at its end and
// an edge under it, and a long code block inside the summary keeps its own sticky title bar under it (`--sticky-top`,
// #25165).

/** The edge drawn under a stuck header (styles.css `[data-work-group][data-stuck] > button`). */
const EDGE = 7;

const watchers = new WeakMap<Element, IntersectionObserver>();
const reports = new WeakMap<Element, (stuck: boolean) => void>();

const headOf = (group: Element) => group.querySelector<HTMLElement>(":scope > button");

/** Marks `group` stuck (`data-stuck`) while `mark`, at its top, is above the chat's view. */
export function watchWorkHead(mark: Element, group: HTMLElement): () => void {
  const scroller = mark.closest("[data-chat-scroll]");
  if (!scroller || typeof IntersectionObserver === "undefined") return () => {};
  let watcher = watchers.get(scroller);
  if (!watcher) {
    watcher = new IntersectionObserver((entries) => {
      for (const e of entries) reports.get(e.target)?.(!e.isIntersecting && !!e.rootBounds && e.boundingClientRect.top < e.rootBounds.top);
    }, { root: scroller });
    watchers.set(scroller, watcher);
  }
  reports.set(mark, (stuck) => {
    group.toggleAttribute("data-stuck", stuck);
    // read once as it sticks, not on scroll: a code block's title can reach the top only while the header is stuck
    const head = stuck && headOf(group);
    if (head) group.style.setProperty("--sticky-top", `${head.offsetHeight + EDGE}px`);
  });
  watcher.observe(mark);
  const w = watcher;
  return () => {
    reports.delete(mark);
    w.unobserve(mark);
    group.removeAttribute("data-stuck");
    group.style.removeProperty("--sticky-top");
  };
}

/** How far down from the chat's top the stuck header of an opened summary holding `row` reaches (0 for none): a jump
 *  to a row inside an opened summary lands below that header, not under it. */
export function workHeadCover(row: Element): number {
  let cover = 0;
  for (let g = row.closest("[data-work-group]"); g; g = g.parentElement?.closest("[data-work-group]") ?? null) {
    const head = g.hasAttribute("data-pin") ? headOf(g) : null;
    if (head && !head.contains(row)) cover = head.offsetHeight + EDGE;
  }
  return cover;
}
