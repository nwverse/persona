import { useEffect, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { Spinner } from "../../../ui/atoms";
import { ListError } from "../../../ui/ListError";
import { loadJourneyGraph } from "./journey-graph-loader";
import { TodoTraceFlowSection } from "./TodoTraceFlowSection";
import type { TodoJourneyGraph } from "./traceflow-types";

type LoadState = { todoId: string; graph?: TodoJourneyGraph; error?: string };

/** Temporary standalone data wrapper; VisualCanvas can instead pass its already-loaded graph to TodoTraceFlowSection. */
export function TodoTraceFlowLoader({ todoId }: { todoId: string }) {
  const [attempt, setAttempt] = useState(0);
  const [loaded, setLoaded] = useState<LoadState>({ todoId });

  useEffect(() => {
    let live = true;
    setLoaded({ todoId });
    loadJourneyGraph(todoId).then(
      (graph) => { if (live) setLoaded({ todoId, graph }); },
      (error) => { if (live) setLoaded({ todoId, error: errorText(error) }); },
    );
    return () => { live = false; };
  }, [todoId, attempt]);

  const state: LoadState = loaded.todoId === todoId ? loaded : { todoId };
  if (state.error) {
    return (
      <div className="rounded-control bg-canvas">
        <ListError
          text={t("todo-traceflow.load_failed", { error: state.error })}
          action={t("todo-traceflow.retry")}
          onRetry={() => {
            setLoaded({ todoId });
            setAttempt((value) => value + 1);
          }}
        />
      </div>
    );
  }
  if (!state.graph) {
    return (
      <div role="status" data-testid="todo-traceflow-loading" className="flex items-center gap-2 rounded-control bg-canvas p-4 text-meta text-ink-3">
        <Spinner size={12} />
        <span>{t("todo-traceflow.loading")}</span>
      </div>
    );
  }
  return <TodoTraceFlowSection graph={state.graph} todoId={todoId} />;
}
