// The review meeting under the presenter's pages (docs/assistant/weekly-review.md "Meeting", #19126): the times the hub
// offers as buttons, "Just the document" and "Skip this week"; once booked, the time and Change. A pick is one tap: the
// hub books (or moves) the meeting's to-do and answers the review, which replaces the one shown.
import { useEffect, useRef, useState } from "react";
import { formatLocale, t } from "../../i18n";
import { credentialOwner, errorText } from "../../lib/api";
import { Button } from "../../ui/atoms";
import { parseWeeklyReviewMeetingState, type WeeklyReview, type WeeklyReviewMeetingPick } from "../../lib/weekly-review-wire";
import { pickMeeting } from "./api";

/** A meeting time as the owner reads it: the weekday, the date and the time, in the interface language. */
export function meetingTime(at: string): string {
  const d = new Date(at);
  if (Number.isNaN(d.getTime())) return at;
  return new Intl.DateTimeFormat(formatLocale(), { weekday: "short", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }).format(d);
}

export function MeetingBar({ review, onReview, onStale }: { review: WeeklyReview; onReview: (r: WeeklyReview) => void; onStale: () => void }) {
  const [busyState, setBusyState] = useState<{ id: string; key: string } | null>(null);
  const [failedState, setFailedState] = useState<{ id: string; message: string } | null>(null);
  const [changingId, setChangingId] = useState<string | null>(null);
  const epochRef = useRef(0);
  const sendingRef = useRef(false);
  useEffect(() => {
    const epoch = ++epochRef.current;
    sendingRef.current = false;
    return () => {
      if (epochRef.current === epoch) epochRef.current++;
      sendingRef.current = false;
    };
  }, [review.id]);
  const busy = busyState?.id === review.id ? busyState.key : null;
  const failed = failedState?.id === review.id ? failedState.message : null;
  const changing = changingId === review.id;
  const m = review.meeting;
  if (!m) return null;
  const state = parseWeeklyReviewMeetingState(m.state);
  if (typeof state !== "string") return null; // a newer state: nothing this app can offer
  const slots = m.slots ?? [];
  const send = (key: string, pick: WeeklyReviewMeetingPick) => {
    if (sendingRef.current) return;
    const reviewId = review.id;
    const epoch = epochRef.current;
    const owner = credentialOwner();
    const current = () => epochRef.current === epoch && credentialOwner() === owner;
    sendingRef.current = true;
    setBusyState({ id: reviewId, key });
    setFailedState(null);
    pickMeeting(reviewId, pick).then((r) => {
      if (!current()) return;
      onReview(r);
      setChangingId(null);
    }, (e: unknown) => {
      if (!current()) return;
      setFailedState({ id: reviewId, message: errorText(e) });
      onStale(); // a time taken meanwhile: read the times free now
    }).finally(() => {
      if (epochRef.current === epoch) {
        sendingRef.current = false;
        setBusyState((cur) => (cur?.id === reviewId ? null : cur));
      }
    });
  };
  const picking = state !== "booked" || changing;
  const lead = state === "booked" && m.at ? t("weekly-review.meeting_booked", { time: meetingTime(m.at) })
    : state === "document" ? t("weekly-review.meeting_document_lead")
    : state === "skipped" ? t("weekly-review.meeting_skipped_lead")
    : slots.length > 0 ? t("weekly-review.meeting_offer") : t("weekly-review.meeting_none");
  return (
    <section aria-label={t("weekly-review.meeting")} className="shrink-0 px-5 pb-2 sm:px-12" data-testid="weekly-review-meeting">
      <div className="mx-auto flex w-full max-w-3xl flex-wrap items-center gap-2 rounded-2xl border border-line bg-surface px-4 py-3">
        <p className="mr-1 text-meta text-ink-2">{changing ? t("weekly-review.meeting_offer") : lead}</p>
        {picking && slots.map((at) => (
          <Button key={at} size="sm" busy={busy === at} disabled={busy !== null} onClick={() => send(at, { choice: "slot", at })}>
            {meetingTime(at)}
          </Button>
        ))}
        {state === "booked" && !changing && slots.length > 0 && (
          <Button size="sm" tone="quiet" onClick={() => setChangingId(review.id)}>{t("weekly-review.meeting_change")}</Button>
        )}
        {(state === "offered" || state === "booked") && picking && (
          <>
            <Button size="sm" tone="quiet" busy={busy === "document"} disabled={busy !== null} onClick={() => send("document", { choice: "document" })}>
              {t("weekly-review.meeting_document")}
            </Button>
            <Button size="sm" tone="quiet" busy={busy === "skip"} disabled={busy !== null} onClick={() => send("skip", { choice: "skip" })}>
              {t("weekly-review.meeting_skip")}
            </Button>
          </>
        )}
        {changing && <Button size="sm" tone="quiet" onClick={() => setChangingId(null)}>{t("weekly-review.meeting_keep")}</Button>}
        {failed && <p role="alert" className="w-full text-meta text-danger">{failed}</p>}
      </div>
    </section>
  );
}
