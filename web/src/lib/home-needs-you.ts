import { decisionDismissed, latestReview, reviewState } from "./supervision";
import { byTime } from "./times";
import { isCancelled, openAsk, type Todo } from "./todos";

/** Open cross-direction to-do decisions waiting on the owner (`needs_user` / decide / cannot), longest waiting first. */
export function homeNeedsYouDecisions(todos: readonly Todo[]): Todo[] {
  const out: Todo[] = [];
  for (const todo of todos) {
    if (todo.done_at || isCancelled(todo) || decisionDismissed(todo)) continue;
    const review = reviewState(todo);
    const outcome = openAsk(todo)?.outcome;
    const isDecision = review === "needs_user" || outcome === "decide" || outcome === "cannot";
    if (todo.view) {
      if (todo.view.section !== "needs_you") continue;
      if (!isDecision && todo.view.reason !== "owner_decides") continue;
    } else if (!isDecision) {
      continue;
    }
    out.push(todo);
  }
  const since = (todo: Todo) => openAsk(todo)?.asked_at || latestReview(todo.supervision)?.at || todo.updated_at || todo.created_at;
  return out.sort((a, b) => byTime(since(a), since(b)) || a.id.localeCompare(b.id));
}
