import { useEffect, useState, type ReactNode } from "react";
import { t } from "../../../i18n";
import { Dialog, IconButton, cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type { TodoJourney } from "./journey-client";
import { isMinimalJourney } from "./journey-model";
import { TodoJourneyTimeline } from "./TodoJourneyTimeline";

export type VisualCanvasMode = "facts" | "relationships" | "adaptive";

/** Shared bounded visual surface: T1 supplies facts; later relation/adaptive views reuse the same shell and mode slot. */
export function VisualCanvas({
  journey,
  personal,
  mode = "facts",
  adaptiveVisual = false,
  children,
}: {
  journey: TodoJourney;
  personal: boolean;
  mode?: VisualCanvasMode;
  adaptiveVisual?: boolean;
  children?: ReactNode;
}) {
  const [collapsed, setCollapsed] = useState(false);
  const [zoomed, setZoomed] = useState(false);
  useEffect(() => {
    setCollapsed(false);
    setZoomed(false);
  }, [journey.todo_id]);
  if (isMinimalJourney(journey, personal, adaptiveVisual) || mode !== "facts" && !children) return null;
  const content = mode === "facts" ? <TodoJourneyTimeline events={journey.events} /> : children;
  return (
    <>
      <section data-testid="todo-visual-canvas" data-mode={mode} aria-label={t("todo-journey.canvas_title")} className="mt-3 overflow-hidden rounded-control border border-line bg-canvas">
        <div className="flex h-8 items-center gap-1 border-b border-line/60 px-2">
          <button
            type="button"
            data-testid="todo-visual-canvas-toggle"
            aria-expanded={!collapsed}
            onClick={() => setCollapsed((value) => !value)}
            className="flex min-w-0 flex-1 items-center gap-1.5 text-left text-submeta font-medium text-ink-2 focus-visible:outline-2 focus-visible:outline-accent"
          >
            <Icon name="chevron" size={11} className={cx("shrink-0 text-ink-3 transition-transform", collapsed && "-rotate-90")} />
            <span className="truncate">{t("todo-journey.canvas_title")}</span>
            <span className="shrink-0 font-normal text-ink-3">· {t("todo-journey.canvas_facts")}</span>
          </button>
          <IconButton icon="expand" label={t("todo-journey.canvas_expand")} onClick={() => setZoomed(true)} size={24} iconSize={12} />
          <IconButton icon="collapse" label={t("todo-journey.canvas_collapse")} onClick={() => setCollapsed(true)} size={24} iconSize={12} />
        </div>
        {!collapsed && <div data-testid="todo-visual-canvas-body" className="max-h-[280px] overflow-y-auto overscroll-contain">{content}<p data-testid="todo-journey-history-note" className="border-t border-line/60 px-3 py-2 text-submeta leading-relaxed text-ink-3">{t("todo-journey.history_note")}</p></div>}
      </section>
      <Dialog open={zoomed} onClose={() => setZoomed(false)} title={t("todo-journey.canvas_title")} width={1100} closeOnBack>
        {mode === "facts" ? <TodoJourneyTimeline events={journey.events} full /> : children}
      </Dialog>
    </>
  );
}
