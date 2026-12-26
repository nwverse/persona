// What a task asks of its owner, for cards, trays and task pages, which load on demand.
// Kept apart so that the first screen, which reads only the other file, does not carry it.
import { reviewState } from "./supervision";
import { openAsk, type TodoAsk, type Todo, type AskTake } from "./todos";

/** True when an ask carries any renderable visual evidence (screenshots, metrics, or links). */
export function hasVisualEvidence(ask?: Pick<TodoAsk, "visual_evidence"> | null): boolean {
  const ve = ask?.visual_evidence;
  if (!ve) return false;
  return Boolean(
    ve.screenshots?.length
    || ve.metrics?.some((m) => m && typeof m.metric === "string" && m.metric.trim())
    || ve.links?.some((l) => l && typeof l.url === "string" && l.url.trim()),
  );
}

/** Compact actions cannot accept a writable continuation without showing its execution permissions. */
export function hasExecutionOffer(ask?: TodoAsk | null): boolean {
  return ask?.outcome === "decide" && Array.isArray(ask.options) && ask.options.some((option) => option?.execution_permission);
}

/** The current Pass round of a task its supervisor explicitly asked the owner to verify. */
export function personalVerificationAsk(todo: Todo): TodoAsk | undefined {
  const ask = openAsk(todo);
  return reviewState(todo) === "user_check" && ask && !ask.outcome ? ask : undefined;
}

/** What the ask's button does; none for a decision that recommends nothing: nothing for one tap to take, so it is
 *  answered in its conversation (or on its Lark card). */
export function askTake(ask: TodoAsk): AskTake | undefined {
  if (ask.outcome === "decide") return ask.recommend || hasExecutionOffer(ask) ? "take" : undefined;
  return ask.outcome ? "ack" : "accept";
}

/** The tone of an ask's verdict: a decision waits on the user, what cannot be done is red, done (or deployed) is green. */
export function askTone(ask: TodoAsk): "attention" | "red" | "green" {
  return ask.outcome === "decide" ? "attention" : ask.outcome === "cannot" ? "red" : "green";
}

/** Why a stopped task is still open, from its completion check (#3180): the reason ("" when the judge gave none) while
 *  the task is neither working nor done and its check, newer than its latest reopen, found it not done; else undefined
 *  (no check, or one that says done or unsure). `state` is the row's task state. */
export function stoppedReason(todo: Pick<Todo, "check" | "done_at" | "reopened_at"> | undefined, state: string | undefined): string | undefined {
  const check = todo?.check;
  if (!todo || !check?.verdict || todo.done_at) return undefined;
  if (state === "working" || state === "done" || state === "accepted" || state === "cancelled") return undefined;
  if (check.verdict === "done" || check.verdict === "unsure") return undefined;
  if (todo.reopened_at && !(Date.parse(check.at) >= Date.parse(todo.reopened_at))) return undefined;
  return check.reason?.trim() ?? "";
}
