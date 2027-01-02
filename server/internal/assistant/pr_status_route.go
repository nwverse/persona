package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/coalesce"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/work"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/proto"
)

// Opt-in routing of actionable PR events to an open to-do's bound Agent (#12607, #16782).
//
// When enabled, feedback is sent to an idle Agent, queued behind its current turn, or recorded for the
// supervisor if the Agent is stopped. Conflicts, CI failures, and changes-requested reviews can also resume it.

const (
	prEventKindConflict        = inboxcontext.PREventConflict
	prEventKindCIFailure       = inboxcontext.PREventCIFailure
	prEventKindReview          = inboxcontext.PREventReview
	prEventKindMerged          = inboxcontext.PREventMerged
	prEventKindClosed          = inboxcontext.PREventClosed
	prEventKindComment         = inboxcontext.PREventComment
	prEventKindBatch           = inboxcontext.PREventBatch
	prEventKindDiscussionBatch = inboxcontext.PREventDiscussionBatch
	prEventKindStale           = inboxcontext.PREventStale

	prEventRouteDedupKey = "assistant.pr_event_route_dedup"

	prEventBodyLimit = inboxcontext.UntrustedBodyLimit

	prEventNotice = inboxcontext.PREventNotice
)

type prRoutedEvent struct {
	Inbox       bool   `json:",omitempty"`
	ActivityKey string `json:",omitempty"`
	TodoID      string
	PRURL       string
	HeadSHA     string
	Kind        string
	EventID     string
	ReviewState string
	Author      string
	Body        string
	EventURL    string
	CheckName   string
	CheckCount  int
	Summary     string
	CheckedAt   time.Time // the observation that selected the feedback
	Feedback    []prFeedbackRecord
	ParkAt      time.Time `json:",omitzero"`
}

func parkedPREvent(held *todobook.TaskReview, status stages.TodoPRStatus) bool {
	return held != nil && !held.At.IsZero() && !status.CheckedAt.Before(held.At) &&
		(todobook.ParkWaitsOnPR(held, status.URL) || todobook.ExternalParkPRURL(held) == triageNormalizePRURL(status.URL))
}

func (ev prRoutedEvent) isFeedback() bool {
	return ev.followsPRDiscussion() || ev.Kind == prEventKindBatch || ev.Kind == prEventKindStale || ev.Kind == prEventKindReview && ev.ReviewState == "COMMENTED"
}
func (ev prRoutedEvent) followsPRDiscussion() bool {
	return ev.Kind == prEventKindComment || ev.Kind == prEventKindDiscussionBatch
}
func (ev prRoutedEvent) identityHead() string {
	if ev.followsPRDiscussion() {
		return "" // discussion already queued to the supervisor follows the entire PR
	}
	return ev.HeadSHA
}
func (ev prRoutedEvent) supervisorKey() string {
	return fmt.Sprintf("%s@%s:%s:%s", ev.PRURL, ev.identityHead(), ev.Kind, ev.EventID)
}

type prEventRouteRecord struct {
	FallbackPending bool   `json:"fallback_pending,omitempty"`
	NeedsUserRound  string `json:"needs_user_round,omitempty"`
}

func prEventDedupeKey(ev prRoutedEvent) string {
	raw, _ := json.Marshal([]string{ev.TodoID, cmp.Or(triageNormalizePRURL(ev.PRURL), strings.TrimSpace(ev.PRURL)), ev.identityHead(), ev.Kind, ev.EventID})
	return string(raw)
}

// extractPREvents returns actionable PR events observed on a PR an open to-do delivers, for the current status pass.
func extractPREvents(t todobook.Todo, cur stages.TodoStage, held *todobook.TaskReview, status stages.TodoPRStatus) []prRoutedEvent {
	// A parked PR's merge or close wakes the supervisor to accept, not the Agent that already reported; pr_merged / pr_closed envelopes #25098 queued still deliver.
	if !taskOpen(t) || status.State != "open" || status.HeadOID == "" || status.URL != cur.PR && !slices.Contains(cur.PRs, status.URL) {
		return nil
	}
	parked := parkedPREvent(held, status)
	var events []prRoutedEvent
	if status.Conflicts {
		events = append(events, prRoutedEvent{TodoID: t.ID, PRURL: status.URL, HeadSHA: status.HeadOID, Kind: prEventKindConflict, EventID: "conflict", EventURL: status.URL})
	}
	if (status.URL == cur.PR || parked) && status.Checks == "failure" {
		events = append(events, prFailureEvent(status, t.ID, parked, held))
	}
	if status.URL == cur.PR || todobook.ParkReviewChangeRequested(held, status) {
		switch {
		case status.ActionableReview.State == "CHANGES_REQUESTED":
			r := status.ActionableReview
			eventID := strings.ToLower(r.State)
			if r.ID > 0 {
				eventID = prReviewEventID(r.ID)
			} else if !r.SubmittedAt.IsZero() {
				eventID = eventID + ":" + r.SubmittedAt.UTC().Format(time.RFC3339Nano)
			}
			events = append(events, prRoutedEvent{TodoID: t.ID, PRURL: status.URL, HeadSHA: status.HeadOID, Kind: prEventKindReview, EventID: eventID, ReviewState: r.State, Author: r.Author, Body: r.Body, EventURL: cmp.Or(r.URL, status.URL)})
		case status.Review == "changes_requested" && status.ChangesRequestedAt != nil:
			events = append(events, prRoutedEvent{TodoID: t.ID, PRURL: status.URL, HeadSHA: status.HeadOID, Kind: prEventKindReview, EventID: "changes_requested:" + status.ChangesRequestedAt.UTC().Format(time.RFC3339Nano), ReviewState: "CHANGES_REQUESTED", EventURL: status.URL})
		}
	}
	if parked && status.SubmittedReview.ID > 0 && status.SubmittedReview.SubmittedAt.After(held.At) && !status.SubmittedReview.SubmittedAt.After(status.CheckedAt) &&
		!slices.ContainsFunc(events, func(ev prRoutedEvent) bool { return ev.EventID == prReviewEventID(status.SubmittedReview.ID) }) {
		events = append(events, prRoutedEvent{TodoID: t.ID, PRURL: status.URL, HeadSHA: status.HeadOID, Kind: prEventKindReview, EventID: prReviewEventID(status.SubmittedReview.ID), ReviewState: status.SubmittedReview.State, EventURL: status.URL})
	}
	for i := range events {
		events[i].CheckedAt = status.CheckedAt
		if parked {
			events[i].ParkAt = held.At
		}
	}
	return events
}

func (s *Service) prCoalesceVerdict(ev prRoutedEvent, parked bool) coalesce.Verdict {
	return s.prFeedback.prWindow.Decide(coalesce.NewPRObservation(coalesce.NewPRKey(ev.TodoID, triageNormalizePRURL(ev.PRURL)), ev.HeadSHA, coalesce.ClassifyPREvent(ev.Kind, ev.ReviewState), coalesce.PRSourceStatus, time.Now().UTC()).WithEventID(ev.EventID).WithParked(parked))
}

func (s *Service) inboxPRObservation(t todobook.Todo, canonicalURL string) coalesce.PRObservation {
	class, head := coalesce.PRClassFeedback, ""
	if f := todobook.PrFacts(t, canonicalURL); f != nil {
		head, class = f.HeadOID, coalesce.ClassifyInboxPR(f.State, f.Review, f.Checks, f.Conflicts)
	}
	return coalesce.NewPRObservation(coalesce.NewPRKey(t.ID, triageNormalizePRURL(canonicalURL)), head, class, coalesce.PRSourceInbox, time.Now().UTC()).WithParked(t.Supervision != nil && t.Supervision.Parking() != nil)
}

func (d prFeedbackDelivery) event(todoID string, status stages.TodoPRStatus) prRoutedEvent {
	first := d.Records[0]
	ev := prRoutedEvent{TodoID: todoID, PRURL: status.URL, HeadSHA: status.HeadOID, CheckedAt: status.CheckedAt, EventID: first.ID, EventURL: first.URL, Author: first.Author, Body: first.Preview, Kind: prEventKindComment}
	if !first.isIssueComment() {
		ev.Kind, ev.ReviewState = prEventKindReview, "COMMENTED"
	}
	if len(d.Records) == 1 && !d.Fallback {
		return ev
	}
	ev.Feedback, ev.EventURL, ev.Author, ev.Body, ev.ReviewState, ev.EventID = d.Records, status.URL, "", "", "", "batch:"+first.ID
	if slices.ContainsFunc(d.Records, func(r prFeedbackRecord) bool { return !r.isIssueComment() }) {
		ev.Kind = prEventKindBatch
		if slices.ContainsFunc(d.Records, prFeedbackRecord.isIssueComment) {
			ev.Kind = prEventKindDiscussionBatch
		}
	}
	if d.Fallback {
		ev.Kind, ev.EventID = prEventKindStale, "fallback:"+first.ID
	} else if d.HeadSHA != status.HeadOID && ev.Kind == prEventKindDiscussionBatch {
		ev.Feedback = slices.DeleteFunc(slices.Clone(d.Records), func(r prFeedbackRecord) bool { return !r.isIssueComment() })
	}
	return ev
}

func prEventFallbackSignal(todoID string, ev prRoutedEvent, cause error) supervisequeue.Signal {
	signal := supervisequeue.Signal{Todo: todoID, Kind: supervisequeue.SigPREvent, PRURL: ev.PRURL, Report: ev.Kind, Key: ev.supervisorKey(), Detail: ev.message().Fallback(cause)}
	if ev.isFeedback() {
		signal.PREventID = ev.EventID
		if ev.Kind == prEventKindReview {
			signal.Detail += " Review: " + ev.EventURL + "\n" + ev.feedbackContent()
		}
	}
	return signal
}

// prEventSignalStillHolds holds a queued PR event only for a PR the task still delivers, never one it only waits on.
func (s *Service) prEventSignalStillHolds(ctx context.Context, t todobook.Todo, g supervisequeue.Signal) bool {
	if !s.stagePRDelivers(ctx, t.ID, g.PRURL) {
		return false
	}
	ev := prRoutedEvent{PRURL: g.PRURL, Kind: g.Report, EventID: g.PREventID}
	if ev.followsPRDiscussion() {
		return g.PREventID != "" && g.Key == ev.supervisorKey() && s.prFeedbackBinding(t, g.PRURL) != nil && !needsUserWakeEligible(t)
	}
	if taskapp.PRAmong(append([]string{t.PRURL}, t.PRs...), g.PRURL) == "" {
		return false
	}
	if p := todobook.TodoParking(t); p != nil && todobook.ExternalParkPRURL(p) == triageNormalizePRURL(g.PRURL) && p.ExternalPR != nil {
		f := p.ExternalPR
		if strings.HasPrefix(g.Key, g.PRURL+"@"+f.HeadOID+":") && f.State == "open" && g.Report != prEventKindCIFailure {
			return g.Report == prEventKindReview
		}
	}
	p := todobook.PrFacts(t, g.PRURL)
	if p == nil || !strings.HasPrefix(g.Key, g.PRURL+"@"+p.HeadOID+":") {
		return false
	}
	if g.Report == prEventKindMerged || g.Report == prEventKindClosed {
		return g.Report == "pr_"+p.State
	}
	if p.State != "open" || p.HeadOID == "" {
		return false
	}
	switch g.Report {
	case prEventKindBatch, prEventKindStale:
		ev.HeadSHA = p.HeadOID
		return g.PREventID != "" && g.Key == ev.supervisorKey() && s.prFeedbackBinding(t, g.PRURL) != nil && !needsUserWakeEligible(t)
	case prEventKindCIFailure:
		if stands, known := s.ciStands(ctx, p.URL, p.HeadOID, strings.TrimPrefix(g.Key, g.PRURL+"@"+p.HeadOID+":"+g.Report+":")); known {
			return stands && p.Checks != "success"
		}
		_, at := todoruntime.CutActivityTime(g.Key)
		return p.CIMayGoOut(false, at)
	case prEventKindReview:
		if g.PREventID != "" || parkedPREvent(todobook.TodoParking(t), *p) {
			return t.PRURL == g.PRURL && s.stages().PR(t.ID) == g.PRURL && !needsUserWakeEligible(t)
		}
		return p.Review == "changes_requested"
	default:
		return false
	}
}

func (s *Service) deliverPREventToAgent(ctx context.Context, t todobook.Todo, ev prRoutedEvent, dedupeKey string, beforeSend func(string, string, string) error) (todoNodeReceipt, error) {
	cur, ok := s.book().Now(t.ID)
	if !ok || !taskOpen(cur) {
		return todoNodeReceipt{}, errors.New("task is no longer open")
	}
	if !slices.ContainsFunc(cur.Agents, func(a todobook.TodoAgent) bool { return a.ReleasedAt == nil && a.DismissedAt == nil }) {
		return todoNodeReceipt{}, errors.New("task has no bound agent")
	}
	var usable []proto.Session
	for _, c := range s.taskAgents(ctx, cur) {
		if !c.Assistant && (c.SourceKind == "" || c.Capabilities != nil && c.Capabilities.Send || stoppedAgent(c)) {
			usable = append(usable, c)
		}
	}
	if len(usable) == 0 {
		return todoNodeReceipt{}, errors.New("no reachable bound agent session")
	}
	live, lastStopped := liveTaskAgents(usable)
	prompt, msgID := formatPREventForAgent(cur, ev), namedClientID("pr_event\n"+dedupeKey)
	if len(live) > 0 {
		c := pickTaskAgent(live)
		am, lookupErr := s.taskDevice(ctx, c.MachineID)
		if lookupErr != nil {
			return todoNodeReceipt{}, lookupErr
		}
		params, wait := map[string]any{"session_id": c.SessionID, "text": prompt, "client_msg_id": msgID}, 90*time.Second
		if c.Status == proto.StatusOffline {
			wait = 5 * time.Minute
		}
		if contextFull(c) && compactable(c) {
			params["compact_if_full"], wait = true, compactSendWait
		}
		if err := beforeSend(am.ID, c.SessionID, msgID); err != nil {
			return todoNodeReceipt{}, err
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
		defer cancel()
		var sent todoNodeReceipt
		if err := s.call(sctx, am.ID, DeviceSessionSend, params, &sent); err != nil {
			return todoNodeReceipt{}, err
		}
		if !sent.OK && !sent.queued() {
			return todoNodeReceipt{}, &completedNodeWriteError{errors.New("the node did not confirm PR event delivery")}
		}
		s.progressMade(am.ID, c.SessionID, time.Now())
		verdict := s.prCoalesceVerdict(ev, !ev.ParkAt.IsZero())
		if cur.Origin != "" && verdict == coalesce.VerdictEmit {
			if _, err := s.appendFeedAt(sctx, cur.Origin, feedRouted, cur.ID, map[string]string{
				"text": prompt, "from": routedFromAssistant,
				"machine_id": am.ID, "session_id": c.SessionID,
			}, time.Now()); err != nil {
				s.logf("task %s: PR event delivery feed: %v", cur.ID, err)
			}
		}
		return sent, nil
	}

	if lastStopped.SessionID == "" {
		return todoNodeReceipt{}, errors.New("no usable bound agent")
	}
	if ev.ParkAt.IsZero() && (ev.isFeedback() || ev.Kind == prEventKindReview && !strings.EqualFold(ev.ReviewState, "CHANGES_REQUESTED")) {
		return todoNodeReceipt{}, errors.New("stopped agent is not resumed for PR discussion feedback")
	}
	am, lookupErr := s.taskDevice(ctx, lastStopped.MachineID)
	if lookupErr != nil {
		return todoNodeReceipt{}, lookupErr
	}
	self := cur.Origin
	if self == "" && cur.Supervision != nil {
		self = cur.Supervision.Supervisor
	}
	if err := eventMayResume(lastStopped); err != nil {
		return todoNodeReceipt{}, err
	}
	why := cleanWhy(fmt.Sprintf("PR %s on %s@%s", ev.Kind, ev.PRURL, shortSHA(ev.HeadSHA)))
	if err := s.resumeAllowed(ctx, self, am, lastStopped, why, nil, todobook.NewResumeReview()); err != nil {
		return todoNodeReceipt{}, err
	}
	params := map[string]any{"session_id": lastStopped.SessionID, "text": prompt, "client_msg_id": msgID}
	if err := beforeSend(am.ID, lastStopped.SessionID, msgID); err != nil {
		return todoNodeReceipt{}, err
	}
	if _, err := s.resumeAndSend(ctx, self, am, lastStopped, params, why, prompt, "", nil); err != nil {
		return todoNodeReceipt{}, err
	}
	return todoNodeReceipt{AgentSendReply: work.AgentSendReply{OK: true, Queued: contextFull(lastStopped)}}, nil
}

func (ev prRoutedEvent) message() inboxcontext.PREvent {
	msg := inboxcontext.NewPREvent(ev.Kind, ev.PRURL, ev.HeadSHA, ev.EventURL).Review(ev.ReviewState, ev.Author, ev.Body).Checks(ev.CheckName, ev.CheckCount, ev.Summary)
	for _, r := range ev.Feedback {
		msg.AddFeedback(r.isIssueComment(), r.Author, r.URL, r.Preview)
	}
	return msg
}
func (ev prRoutedEvent) feedbackContent() string { return ev.message().FeedbackContent() }
func formatPREventForAgent(t todobook.Todo, ev prRoutedEvent) string {
	return ev.message().ForAgent(t.Title, t.ID)
}
func prFailureEvent(status stages.TodoPRStatus, id string, parked bool, held *todobook.TaskReview) prRoutedEvent {
	ev := prRoutedEvent{TodoID: id, PRURL: status.URL, HeadSHA: status.HeadOID, Kind: prEventKindCIFailure, EventID: status.CIEventID(status.FailureEpisodeAt), EventURL: cmp.Or(status.FailingCheck.URL, status.URL), CheckName: status.FailingCheck.Name, CheckCount: status.FailingCheck.Count, Summary: status.FailingCheck.Summary, CheckedAt: status.CheckedAt}
	if parked {
		ev.ParkAt = held.At
	}
	return ev
}
func isPreMergePRSignal(g supervisequeue.Signal, prURL string) bool {
	return g.PRURL != "" && taskapp.SamePR(g.PRURL, prURL) && (g.Kind == supervisequeue.SigPRConflict || g.Kind == supervisequeue.SigPREvent && inboxcontext.IsPreMergePREventKind(g.Report))
}

func (s *Service) handleMergedDeliveryPR(ctx context.Context, todoID, prURL string) error {
	t, ok := s.book().Now(todoID)
	if !ok || !taskOpen(t) {
		return nil
	}
	delivery, err := s.todoDeliveryPRs(ctx, t)
	if err != nil || !inboxcontext.IsSoleOrLastOpenDeliveryPR(prURL, delivery, taskapp.SamePR, func(u string) (string, bool) { f, ok := todobook.TodoObservedPRState(t, u); return f.State, ok }) {
		return err
	}
	var dropErr error
	if box, ok := s.todoOutbox(); ok {
		dropErr = stages.DropMergedPRPending(ctx, box, t.ID, prURL, namedClientID, inboxcontext.IsPreMergePREventKind, func(raw json.RawMessage) bool {
			var g supervisequeue.Signal
			return json.Unmarshal(raw, &g) == nil && isPreMergePRSignal(g, prURL)
		}, func(machine, sid, clientMsgID string) (bool, error) {
			c, presence, err := s.sessionState(ctx, machine, sid)
			return inboxcontext.WithdrawNodeQueued(ctx, c, presence == sessionPresencePresent, presence == sessionPresenceUnknown, err, machine, sid, clientMsgID, s.call)
		}, func(round string) func() {
			s.prEventLocks.acquire(round)
			return func() { s.prEventLocks.release(round) }
		})
	}
	s.supervise.mu.Lock()
	var keys []string
	for id, g := range s.supervise.pending {
		if g.Todo == t.ID && isPreMergePRSignal(g, prURL) {
			keys = append(keys, id)
		}
	}
	forgetPendingLocked(s, keys...)
	s.supervise.mu.Unlock()
	if t.Supervision == nil {
		return dropErr
	}
	snapResumedAt, snapWorkAt := taskapp.CloneTime(t.Supervision.ResumedAt), s.tasks.work.WorkStarted(t.ID)
	snapUnconfKey, _ := s.tasks.turns.Unconfirmed(ctx, t.ID)
	roundMatches := func(cur todobook.Todo) bool {
		return cur.DoneAt == nil && cur.Supervision != nil && inboxcontext.SameResumedMark(snapResumedAt, cur.Supervision.ResumedAt) && !s.tasks.work.WorkStarted(t.ID).After(snapWorkAt)
	}
	agents, notice := s.taskAgents(ctx, t), inboxcontext.PRMergedStopReworkNotice(prURL)
	readTurn := func(i int) (string, string, bool) {
		items, ok := s.lastTurnItems(withLiveHistoryRead(ctx), agents[i].MachineID, agents[i].SessionID)
		if !ok {
			return "", "", false
		}
		return inboxcontext.LastActiveUserTurnItems(items)
	}
	stillSameTurn := func(i int, wantKey string) bool {
		cur, ok := s.book().Now(t.ID)
		if !ok || !roundMatches(cur) || s.a2aHop.A2AOwnerTurnActive(agents[i].SessionID, time.Now()) {
			return false
		}
		prompt, key, ok := readTurn(i)
		return ok && key == wantKey && inboxcontext.IsPreMergePREventPrompt(prompt, prURL, taskapp.SamePR)
	}
	noteFeed := func(payload map[string]any) {
		if t.Origin != "" {
			_, _ = s.appendFeedAt(ctx, t.Origin, feedRouted, t.ID, payload, time.Now())
		}
	}
	stopErr := inboxcontext.StopMergedPRRework(len(agents), prURL, taskapp.SamePR,
		func(i int) (bool, bool, bool, bool) {
			return inboxcontext.SessionReworkStopCaps(agents[i], s.todoHasDeliveryAgent(t, agents[i].MachineID, agents[i].SessionID))
		},
		func(i int) bool { return s.a2aHop.A2AOwnerTurnActive(agents[i].SessionID, time.Now()) },
		readTurn, stillSameTurn,
		func(i int) {
			c := agents[i]
			idleclose.CancelPendingConfirmations(s.pendingInteractions(), func(mid string) bool { return s.sameMachine(mid, c.MachineID) }, c.SessionID, s.resolve, func(id string, err error) {
				if !errors.Is(err, cardanswer.ErrNotPending) {
					s.logf("task %s: merged PR stop %s: reject pending card %s: %v", t.ID, short(c.SessionID), id, err)
				}
			})
		},
		func(i int) (bool, bool, error) {
			c, attempt := agents[i], s.tasks.quiet.NoteStop(agents[i].MachineID, agents[i].SessionID, s.taskStretch(t))
			confirmed, fallback, interrupted, err := inboxcontext.InterruptReworkWorker(ctx, c, deviceSessionInterrupt, notice, s.call, func(ictx context.Context, s0 proto.Session) bool { return s.interruptLanded(ictx, c.MachineID, s0) }, func() { s.tasks.quiet.ForgetAttempt(c.MachineID, c.SessionID, attempt) })
			if confirmed {
				noteFeed(map[string]any{"text": notice, "interrupted": interrupted, "from": routedFromAssistant, "machine_id": c.MachineID, "session_id": c.SessionID})
			}
			return confirmed, fallback, err
		},
		func(i int) error {
			c := agents[i]
			err := inboxcontext.NotifyMergedPRRework(ctx, c, DeviceSessionSend, t.Title, t.ID, prURL, namedClientID("pr_merged_stop\n"+t.ID+"\n"+taskapp.NormalizePRURL(prURL)+"\n"+c.SessionID), s.call)
			if err == nil {
				noteFeed(map[string]any{"text": notice, "from": routedFromAssistant, "machine_id": c.MachineID, "session_id": c.SessionID})
			}
			return err
		},
		func(stoppedKeys map[int]string) {
			for i, wantKey := range stoppedKeys {
				if !stillSameTurn(i, wantKey) {
					return
				}
			}
			if snapUnconfKey != "" {
				s.tasks.turns.ClearUnconfirmed(ctx, t.ID, snapUnconfKey)
			}
			if snapResumedAt != nil {
				clearSupervisionResumedWhen(ctx, s, t.ID, roundMatches, nil)
			}
		},
	)
	return errors.Join(dropErr, stopErr)
}
