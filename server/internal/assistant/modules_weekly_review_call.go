package assistant

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The weekly review meeting's call (#19127, docs/assistant/urgent-call.md "Review meeting calls"): at the time the owner
// booked, the weekly-review module has Persona ring their iPhone through the urgent calls' ring. Booking the time was
// the owner's consent, so the call needs no rule or quote and is not counted toward the urgent calls' daily limit; it
// rings once, never again on its own, and the module, not this manager, tells the owner when nobody answered. The
// phone walks the review page by page; what the owner asks goes to the call's own conversation, which holds the review.

const (
	// urgentWhyReview is a review meeting's call (urgent_calls.why).
	urgentWhyReview = "review"
	// reviewCallBusy is how long a call that rang still counts as on while it says ringing or answered: one older than
	// this is a call no phone reported the end of.
	reviewCallBusy = 15 * time.Minute
	// reviewCallReuse is how far back a call about the same review is looked for, so its conversation is used again.
	reviewCallReuse = 14 * 24 * time.Hour
	// reviewCallMaxSeconds is how long the phone lets a review call last (the owner's choice, 2026-12-02): Persona
	// wraps up and hangs up then.
	reviewCallMaxSeconds = 600
	// reviewMatterPrefix starts a review call's matter; the review's id follows.
	reviewMatterPrefix = "review:"
)

// urgentCounted: c counts as an urgent matter (the day's limit, the spacing between calls): a test call, a review
// meeting's call and one that could not ring do not.
func urgentCounted(c db.UrgentCall) bool {
	return c.Why != urgentWhyTest && c.Why != urgentWhyReview && c.State != callFailed
}

// reviewOfCall is the weekly review a review meeting's call is about ("" for any other call).
func reviewOfCall(c db.UrgentCall) assistantwire.WeeklyReviewID {
	if c.Why != urgentWhyReview {
		return ""
	}
	return assistantwire.WeeklyReviewID(strings.TrimPrefix(c.Matter, reviewMatterPrefix))
}

// CallMeeting rings the owner's iPhone for the review meeting now (modapi.WeeklyReviewPort).
func (p weeklyReviewPort) CallMeeting(ctx context.Context, c modapi.WeeklyReviewCall) (modapi.WeeklyReviewCallResult, error) {
	return p.s.callReviewMeeting(ctx, c, time.Now())
}

// MeetingCall is where a review meeting's call stands, in the review's words: a call that was declined, could not
// ring or was cancelled is missed as well.
func (p weeklyReviewPort) MeetingCall(ctx context.Context, id assistantwire.UrgentCallID) (assistantwire.WeeklyReviewMeetingCall, bool, error) {
	st := p.s.urgentStore()
	if st == nil {
		return "", false, errors.New("urgent calls have no store")
	}
	c, ok, err := st.UrgentCall(ctx, id.String())
	if err != nil || !ok || c.Why != urgentWhyReview {
		return "", false, err
	}
	switch c.State {
	case callRinging:
		return assistantwire.WeeklyReviewMeetingCallRinging, true, nil
	case callAnswered:
		return assistantwire.WeeklyReviewMeetingCallAnswered, true, nil
	case callEnded:
		return assistantwire.WeeklyReviewMeetingCallEnded, true, nil
	}
	return assistantwire.WeeklyReviewMeetingCallMissed, true, nil
}

// FinishMeeting marks the meeting's to-do done, as the owner's tick does (editTodo).
func (p weeklyReviewPort) FinishMeeting(ctx context.Context, id wireids.TodoID) error {
	if id == "" {
		return nil
	}
	if err := p.s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	t, ok := p.s.todoNow(string(id))
	if !ok || t.DoneAt != nil {
		return nil
	}
	done := true
	if _, err := p.s.editTodo(ctx, string(id), db.TodoEdit{Done: &done}); err != nil && !errors.Is(err, db.ErrTodoNotFound) {
		return err
	}
	return nil
}

// callReviewMeeting rings for review meeting c unless it is inside the urgent calls' quiet hours or another call rings
// or is on. The call's conversation is the one an earlier call about the same review had, else a new one that starts
// with the review.
func (s *Service) callReviewMeeting(ctx context.Context, c modapi.WeeklyReviewCall, now time.Time) (modapi.WeeklyReviewCallResult, error) {
	st := s.urgentStore()
	if st == nil {
		return modapi.WeeklyReviewCallResult{}, errors.New("urgent calls have no store")
	}
	if c.Review == "" || strings.TrimSpace(c.Title) == "" {
		return modapi.WeeklyReviewCallResult{}, errors.New("a review meeting's call needs its review and title")
	}
	set, err := s.urgentSettings(ctx)
	if err != nil {
		return modapi.WeeklyReviewCallResult{}, err
	}
	matter := reviewMatterPrefix + string(c.Review)
	if set.Quiet.inQuiet(now.In(s.location(ctx))) {
		s.workEvent("", "", urgentSkippedEvent, map[string]any{"reason": skipQuiet, "why": urgentWhyReview})
		return modapi.WeeklyReviewCallResult{Quiet: true}, nil
	}
	calls, err := st.UrgentCallsSince(ctx, now.Add(-reviewCallReuse))
	if err != nil {
		return modapi.WeeklyReviewCallResult{}, err
	}
	var machine, conversation string
	for _, x := range calls {
		if (x.State == callRinging || x.State == callAnswered) && x.RangAt != nil && now.Sub(*x.RangAt) < reviewCallBusy {
			s.workEvent(x.MachineID, x.Conversation, urgentSkippedEvent, map[string]any{"reason": "busy", "why": urgentWhyReview})
			return modapi.WeeklyReviewCallResult{}, nil
		}
		if x.Matter == matter && x.Conversation != "" {
			machine, conversation = x.MachineID, x.Conversation // oldest first: the latest wins
		}
	}
	if conversation == "" {
		machine, conversation = s.startReviewConversation(ctx, c, now)
	}
	row := db.UrgentCall{ID: "call_" + randomHex(8), MachineID: machine, Conversation: conversation, Matter: matter,
		Title: clipRunesTo(strings.Join(strings.Fields(c.Title), " "), urgentTitleMax), Body: c.Topic, Why: urgentWhyReview,
		State: callRinging, Attempt: 1, CreatedAt: now}
	res, err := s.ringNew(ctx, st, &row, now)
	if err != nil {
		return modapi.WeeklyReviewCallResult{}, err
	}
	if res.Devices == 0 {
		return modapi.WeeklyReviewCallResult{}, nil // no iPhone took it: ringNew left the row failed
	}
	return modapi.WeeklyReviewCallResult{ID: assistantwire.UrgentCallID(row.ID)}, nil
}

// startReviewConversation starts the review meeting's conversation: its first message is the review (the module's
// brief, marked as the review's, not the owner's words), and it is named for the meeting. It rings without one when the
// conversation cannot start (the assistant's computer is offline): the call still walks the review, and the phone says
// it cannot look anything up.
func (s *Service) startReviewConversation(ctx context.Context, c modapi.WeeklyReviewCall, now time.Time) (string, string) {
	if strings.TrimSpace(c.Brief) == "" {
		return "", ""
	}
	sess, err := s.startConversation(ctx, startParams{Text: c.Brief, Origin: OriginWeeklyReview, OriginRef: string(c.Review),
		Source: &proto.MessageSource{Kind: proto.SourceWeeklyReview, Title: c.Topic}})
	if err != nil {
		s.logf("assistant: the review meeting's conversation for %s: %v", c.Review, err)
		return "", ""
	}
	s.titleFixed(sess.MachineID, sess.SessionID, now, titleReview, c.Topic)
	return sess.MachineID, sess.SessionID
}
