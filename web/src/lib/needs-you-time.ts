// The time line of a Needs you row (#18758): when it started waiting for the owner and, when it has one, its deadline.
import { formatDate, t } from "../i18n";
import { decisionRound, type NeedsYouItem } from "./assistant-entries";
import { ago, clock } from "./format";
import { reviewState } from "./supervision";
import { openAsk } from "./todos";

/** When a row started waiting (`since`), whether that was a question being asked (`asked`), and its deadline with whether
 *  it keeps waiting past it (`holds`: a decision whose recommendation is never taken by default). */
export interface NeedsYouTime {
  since?: string;
  asked: boolean;
  deadline?: string;
  holds: boolean;
}

/** The times a Needs you row shows; none when it has nothing to tell. A task's card asks first (the row shows that
 *  card), with its own deadline when it has one; then its open ask: an expired ask_user's own `asked_at` (the
 *  question's time, not the to-do's), a decision's round. A task waiting for the owner's check goes by its latest
 *  review, else its Pass round. */
export function needsYouTime(item: NeedsYouItem): NeedsYouTime | undefined {
  let time: NeedsYouTime | undefined;
  if (item.kind === "plan") time = { since: item.plan.created_at, asked: false, holds: false };
  else if (item.kind === "message") time = { since: item.item.at, asked: false, holds: false };
  else if (item.asks.length) {
    // its deadline as the hub gave it: an ask_user's own, a terminal dialog's countdown end, or the deadline of a question
    // the assistant left to the owner (the one its expanded card shows); never guessed from the card's expiry here
    const ix = item.asks[0];
    const deadline = ix.deadline ?? ix.dialog?.deadline_at ?? ix.delegate?.deadline;
    time = { since: ix.created_at, asked: ix.kind === "question", deadline, holds: !!ix.deadline && ix.reversible === false };
  } else if (item.kind === "task") {
    const ask = openAsk(item.todo);
    const review = item.todo.supervision?.reviews?.at(-1)?.at;
    if (reviewState(item.todo) === "user_check") {
      // a verification goes by its latest review, as the row's round does: an unanswered Pass ask can outlive newer
      // reviews that asked again (askAcceptanceRound keeps it)
      time = { since: review || ask?.asked_at, asked: false, deadline: ask?.deadline, holds: ask?.default === "never" };
    } else if (ask) {
      time = { since: ask.asked_at, asked: ask.outcome === "decide", deadline: ask.deadline, holds: ask.default === "never" };
    } else if (item.todo.supervision?.state === "needs_user") {
      // a decision raised by a review without a structured ask: its round, as the decision row reads it
      time = { since: decisionRound(item.todo), asked: true, holds: false };
    }
  }
  if (!time || (!valid(time.since) && !valid(time.deadline))) return undefined;
  return { ...time, since: valid(time.since) ? time.since : undefined, deadline: valid(time.deadline) ? time.deadline : undefined };
}

function valid(iso?: string): iso is string {
  return !!iso && Number.isFinite(Date.parse(iso)) && Date.parse(iso) > 86400_000;
}

/** One part of the time line and how it reads: `soon` under an hour before the deadline, `overdue` past it. */
export interface TimePart { text: string; tone?: "soon" | "overdue"; title?: string }

const HOUR = 3600_000;
const DAY = 24 * HOUR;

/** "12 minutes ago" within a day, the month, day and time past it ("11/28 14:05" in Chinese). */
function when(iso: string, now: number): string {
  const ts = Date.parse(iso);
  if (now - ts < DAY) return ago(iso, now);
  return formatDate(ts, { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
}

/** A span in its largest whole unit: minutes, hours, days (at least one minute). */
function span(ms: number): string {
  const minutes = Math.max(1, Math.round(ms / 60_000));
  if (minutes < 60) return t("assistant-tasks.time_minutes", { count: minutes });
  const hours = Math.round(ms / HOUR);
  if (hours < 24) return t("assistant-tasks.time_hours", { count: hours });
  return t("assistant-tasks.time_days", { count: Math.round(ms / DAY) });
}

function full(iso: string): string {
  return formatDate(Date.parse(iso), { year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
}

/** The parts of a row's time line, in order: when it started waiting, then its deadline. */
export function needsYouTimeParts(time: NeedsYouTime, now = Date.now()): TimePart[] {
  const parts: TimePart[] = [];
  if (time.since) {
    const at = when(time.since, now);
    parts.push({ text: time.asked ? t("assistant-tasks.time_asked", { when: at }) : at, title: full(time.since) });
  }
  if (time.deadline) {
    const left = Date.parse(time.deadline) - now;
    const title = full(time.deadline);
    if (left <= 0) {
      parts.push({ text: t("assistant-tasks.time_overdue", { span: span(-left) }), tone: "overdue", title });
      if (time.holds) parts.push({ text: t("assistant-tasks.time_still_waiting"), tone: "overdue" });
    } else if (left < HOUR) {
      parts.push({ text: t("assistant-tasks.time_left", { span: span(left) }), tone: "soon", title });
    } else {
      parts.push({ text: t("assistant-tasks.time_due", { time: clock(time.deadline) }), title });
    }
  }
  return parts;
}
