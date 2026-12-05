// A live card pinned to the top of its conversation (#23000), drawn as the owner chose it (option B, 12-05): a card at
// the top of the chat column, in the assistant's bubble gray with the cards' radius. Folded it is its count row: the
// card's title with its status under it, its counts (the hub's `View.counts`, at most four, each a number in its color
// over its label) and a chevron, all one button. Open, the card grows in place under the count row, which stays on top
// as its index; the card is in the page's flow, so the conversation under it moves down and nothing is drawn over it
// (no dim, no shadow, no line, no fade). The body takes at most 60% of the page's height and ends between two of its
// blocks, so no row is cut in half; past that it scrolls. Loaded by PinnedCardSlot.tsx only when there is one. The
// iPhone's is apple/Persona/Views/Chat/PinnedCard.swift.
import { useLayoutEffect, useRef, useState, type RefObject } from "react";
import { formatList, formatNumber, t } from "../../i18n";
import type { AssistantView, View, ViewCount } from "../../lib/extension-wire";
import { LiveCard } from "../../ui/AssistantCard";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { PINNED_BREAK, pinnedInk } from "../extensions/pinned-look";

/** What a pinned card says under its title: the text of its leading section keyed `status` (the progress card's update
 *  time), which its open body leaves out; "" without one. The hub's words, never a line of its fallback. */
export function pinnedStatus(view: View): string {
  const first = view.sections?.[0];
  if (first?.key !== "status") return "";
  for (const it of first.items ?? []) if (it?.type === "text" && typeof it.text === "string" && it.text) return it.text;
  return "";
}

/** The counts the count row shows: the hub's, in its order, at most four; never counted from the card's rows. */
export function pinnedCounts(view: View): ViewCount[] {
  const counts: unknown[] = Array.isArray(view.counts) ? view.counts : [];
  return counts.filter((c): c is ViewCount => !!c && typeof (c as ViewCount).label === "string" && Number.isFinite((c as ViewCount).count)).slice(0, 4);
}

// A block whose last few pixels pass the limit still fits: they are its own padding (a row's is 6 px, a button's 8),
// and the limit itself is a fraction of the window's height, rounded.
const SLACK = 4;

/**
 * The open body's height: none of its own (all of it shows) when it fits in `most`; else the lowest bottom of one of its
 * blocks that fits, so its edge falls between two rows; none (the limit cuts it) when not even the first block fits.
 */
export function snappedHeight(full: number, most: number, breaks: number[]): number | undefined {
  if (full <= most) return undefined;
  let best = 0;
  for (const b of breaks) if (b <= most + SLACK && b > best) best = b;
  return best > 0 ? Math.min(best, most) : undefined;
}

/** Where an element ends inside a box around it (positioned), by layout alone: a transform (a block fading in) never
 *  moves it, and the box's scrolling neither. */
function bottomIn(el: HTMLElement, box: HTMLElement): number {
  let top = 0;
  for (let at: HTMLElement | null = el; at && at !== box; at = at.offsetParent as HTMLElement | null) top += at.offsetTop;
  return top + el.offsetHeight;
}

/** While open, keeps the body's height at `snappedHeight` of what it holds: as it opens, as the card changes or its
 *  renderer loads (its size), and as the window does (the 60% limit). */
function useSnappedHeight(scroller: RefObject<HTMLDivElement | null>, content: RefObject<HTMLDivElement | null>, open: boolean) {
  useLayoutEffect(() => {
    const el = scroller.current;
    const inner = content.current;
    if (!open || !el || !inner) return;
    const snap = () => {
      el.style.height = "";
      // without a height of its own the body is as tall as the limit (max-h-[60vh]) lets it be
      const most = el.clientHeight;
      const breaks = Array.from(inner.querySelectorAll<HTMLElement>(`[${PINNED_BREAK}]`), (b) => bottomIn(b, el));
      const height = snappedHeight(el.scrollHeight, most, breaks);
      if (height !== undefined) el.style.height = `${Math.floor(height)}px`;
    };
    snap();
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(snap);
    sizes?.observe(inner);
    window.addEventListener("resize", snap);
    return () => {
      sizes?.disconnect();
      window.removeEventListener("resize", snap);
    };
  }, [scroller, content, open]);
}

export default function PinnedCard({ conversation, card }: { conversation: string; card: AssistantView }) {
  const [open, setOpen] = useState(false);
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  useSnappedHeight(scroller, content, open);
  const title = card.view.title || t("chat-pinnedcard.title_fallback");
  const status = pinnedStatus(card.view);
  const counts = pinnedCounts(card.view);
  const panel = `pinned-card-${card.id}`;
  // one button: its name says what it does, the status and each count ("1 Your call"), as the row shows them
  const name = formatList(
    [t(open ? "chat-pinnedcard.collapse" : "chat-pinnedcard.expand", { title }), status, ...counts.map((c) => `${formatNumber(c.count)} ${c.label}`)].filter(Boolean),
    { type: "conjunction", style: "narrow" },
  );
  return (
    <section aria-label={title} data-testid="pinned-card" className="shrink-0 py-2">
      <div className="mx-auto w-full max-w-[880px] px-5 sm:px-8">
        <div className="overflow-hidden rounded-card bg-neutral-bubble">
          <button
            type="button"
            aria-expanded={open}
            aria-controls={open ? panel : undefined}
            aria-label={name}
            data-testid="pinned-card-toggle"
            onClick={() => setOpen((v) => !v)}
            className="flex w-full items-center gap-2 py-2.5 pr-3 pl-4 text-left transition-colors hover:bg-hover focus-visible:-outline-offset-2"
          >
            {/* narrow, the counts take what their words need and the title the rest; wide, the counts half the row,
                evenly */}
            <span className="flex min-w-0 flex-1 flex-col">
              <span className="line-clamp-2 text-meta leading-snug font-semibold break-words text-ink">{title}</span>
              {status && <span data-testid="pinned-card-status" className="mt-0.5 truncate text-label text-ink-2 tabular-nums">{status}</span>}
            </span>
            {counts.length > 0 && (
              <span className="flex shrink-0 items-start sm:flex-1">
                {counts.map((c, i) => (
                  <span key={i} data-testid="pinned-card-count" className="flex min-w-11 flex-col items-center px-1.5 sm:flex-1">
                    <span className="text-xl leading-tight font-semibold tabular-nums" style={{ color: pinnedInk(c.color) }}>{formatNumber(c.count)}</span>
                    <span className="max-w-24 truncate text-label text-ink-2">{c.label}</span>
                  </span>
                ))}
              </span>
            )}
            <Icon name="chevron" size={14} stroke={2} className={cx("shrink-0 text-ink-3 transition-transform duration-150", open && "rotate-180")} />
          </button>
          {open && (
            // in the page's flow under the count row: the conversation under the card moves down to leave it room
            <div id={panel} ref={scroller} data-testid="pinned-card-panel" className="relative max-h-[60vh] overflow-y-auto overscroll-contain scrollbar-thin">
              <div ref={content}>
                <LiveCard conversation={conversation} id={card.id} first={card} pinned />
              </div>
            </div>
          )}
        </div>
      </div>
    </section>
  );
}
