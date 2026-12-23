package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The owner-visible transport states of an answer already recorded for one ask round (decisionAnswerReceipt.Delivery).
// They are plain strings: application code adds no named primitive types (TestDomainLayers, app-named-primitive).
const (
	decisionAnswerPending = "pending"
	decisionAnswerSent    = "sent"
	decisionAnswerNone    = "none"
	decisionAnswerBlocked = "blocked"
)

type decisionAnswerReceipt = agentdelivery.DecisionAnswerReceipt

// answerBlocked: a's recorded answer was refused by the Agent's computer before anything was typed (#25490).
func answerBlocked(a *acceptAsk) bool {
	return a.Answer != nil && a.Answer.Delivery == decisionAnswerBlocked
}

// answerRecorded refuses any other answer to a blocked round (#25534): only its recorded answer can be sent again.
type answerRecorded struct{ error }

func (e answerRecorded) Unwrap() error { return e.error }

func errAnswerRecorded(a *acceptAsk) error {
	return errRecordedChoice(a.Answer.Choice)
}

func errRecordedChoice(choice string) error {
	return answerRecorded{i18n.Err("assistant-reports.answer_recorded", i18n.Args{"answer": clip(oneLine(choice), 80)})}
}

// blockedDecisionAnswer is round asked of task id when its recorded answer is blocked, else nil.
func (s *Service) blockedDecisionAnswer(ctx context.Context, id, asked string) (*acceptAsk, error) {
	a, err := s.storedDecisionAnswer(ctx, id, asked)
	if err != nil || a == nil || !answerBlocked(a) {
		return nil, err
	}
	return a, nil
}

// handBlockedAnswer is Don't handle on a blocked round (#25534): the supervisor passes its recorded answer on, as one
// no Agent could take (delivered none), and the round leaves the owner's asks. errAskStale once it is not blocked.
func (s *Service) handBlockedAnswer(ctx context.Context, id, asked string) (acceptResult, error) {
	at, err := time.Parse(timeKeyLayout, asked)
	if err != nil || !s.beginDecisionAnswerSend(decisionAnswerSendKey(id, at)) {
		return acceptResult{}, errAskStale // a resend of it is on its way
	}
	defer s.endDecisionAnswerSend(decisionAnswerSendKey(id, at))
	a, err := s.blockedDecisionAnswer(ctx, id, asked)
	if err != nil || a == nil {
		return acceptResult{}, cmp.Or(err, errAskStale)
	}
	receipt := *a.Answer
	if err := receipt.RequestHandback(receipt.LastError, s.decisionWriter(ctx, id, at)); err != nil {
		return acceptResult{}, err
	}
	return s.recordedDeliveryFailure(ctx, id, at, receipt, errors.New(receipt.LastError))
}

func decisionReceiptKey(askedAt time.Time) string {
	return "todo:decision@" + askedAt.UTC().Format(timeKeyLayout)
}

func decisionAnswerResult(a *acceptAsk) acceptResult {
	if a == nil || a.Answer == nil {
		return acceptResult{}
	}
	delivery, err := a.Answer.Outcome()
	return acceptResult{taken: true, delivery: delivery, undelivered: err}
}

// storedDecisionAnswer returns the receipt for asked, even though the round is no longer open. A matching round with
// no receipt is an old answer and keeps the legacy already-handled behavior.
func (s *Service) storedDecisionAnswer(ctx context.Context, id, asked string) (*acceptAsk, error) {
	at, err := time.Parse(timeKeyLayout, asked)
	if err != nil {
		return nil, nil
	}
	a, readable, ok := s.askCopyReadable(id)
	if !readable {
		return nil, errAcceptStore
	}
	if !ok || a.Answer == nil || !a.AskedAt.Equal(at) {
		return nil, nil
	}
	if !a.Answer.MatchesAsk(at) {
		return &a, errAskStale
	}
	var valid bool
	if a.Answer, valid = a.Answer.Replay(a.Chosen, a.Recommend, a.TextDelivery == decisionTextAgent); !valid {
		return &a, errAnswerRecorded(&a)
	}
	return &a, nil
}

func (s *Service) replayDecisionAnswer(ctx context.Context, id, asked, choice string) (acceptResult, bool, error) {
	a, err := s.storedDecisionAnswer(ctx, id, asked)
	if err != nil || a == nil {
		return acceptResult{}, a != nil, err
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return acceptResult{}, true, err
	}
	choice = cmp.Or(choice, a.Recommend) // one-click accept omits the option
	if err := permconfirm.CheckReplayExecutionMode(ctx, a.Answer.ExecutionMode); err != nil {
		return acceptResult{}, true, err
	}
	if a.Answer.Choice != choice && answerBlocked(a) {
		return acceptResult{}, true, errAnswerRecorded(a)
	} else if a.Answer.Choice != choice {
		return acceptResult{}, true, errDecisionOption
	}
	if a.Answer.Unsettled() || answerBlocked(a) {
		key := decisionAnswerSendKey(id, a.AskedAt)
		if !s.beginDecisionAnswerSend(key) {
			return decisionAnswerResult(a), true, nil
		}
		defer s.endDecisionAnswerSend(key)
		if a.Answer.Delivery != agentdelivery.Verifying {
			if err := s.userDecided(ctx, id, a.AskedAt); err != nil && !errors.Is(err, db.ErrTodoStateConflict) {
				return acceptResult{}, true, err
			}
		}
		result, err := s.reconcileDecisionAnswer(ctx, id, a)
		return result, true, err
	}
	s.resumeRolePipelineForDecisionReceipt(ctx, id, *a)
	return decisionAnswerResult(a), true, nil
}

// Callers that do not write a receipt cannot safely finish an interrupted answer.
func (s *Service) requireUnrecordedDecision(ctx context.Context, id string, at time.Time) error {
	return agentdelivery.RequireUnrecorded(ctx, s.todoDB(), id, decisionReceiptKey(at), errRecordedChoice, errAcceptStore)
}

// Store the pending answer before exposing it to replay or to any recipient.
func (s *Service) saveAnsweredDecision(ctx context.Context, at time.Time, row db.TodoDecisionRow, receipt *decisionAnswerReceipt) (acceptAsk, db.TodoDecisionRow, bool, error) {
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadAcceptLocked(ctx) {
		return acceptAsk{}, row, false, errAcceptStore
	}
	cur := b.asks[row.TodoID]
	if cur == nil || !cur.AskedAt.Equal(at) || !cur.AcceptedAt.IsZero() || cur.Answer != nil {
		return acceptAsk{}, row, false, errAskStale
	}
	next := *cur
	next.AcceptedAt, next.Chosen, next.OptionTaken = row.CreatedAt, row.Choice, receipt.Answer != ""
	next.Response, next.TextDelivery, next.Answer, next.prepared = "", "", receipt, nil
	row, first, err := agentdelivery.CommitAnswer(ctx, s.todoDB(), row, &next, func() error {
		b.asks[row.TodoID] = &next
		err := s.saveAcceptErrLocked(ctx)
		b.asks[row.TodoID] = cur
		return err
	}, errAcceptStore)
	switch {
	case errors.Is(err, db.ErrDecisionRecorded):
		return acceptAsk{}, row, false, errRecordedChoice(row.Choice)
	case errors.Is(err, db.ErrTodoStateConflict):
		return acceptAsk{}, row, false, errAskStale
	case errors.Is(err, db.ErrTodoNotFound):
		return acceptAsk{}, row, false, err
	}
	if err != nil {
		s.logf("task %s: save answered decision: %v", row.TodoID, err)
		return acceptAsk{}, row, false, fmt.Errorf("%w: %w", errAcceptStore, err)
	}
	b.asks[row.TodoID] = &next
	return next, row, first, nil
}

type supervisorDecisionSettlementKey struct{}

func (s *Service) takeRecordedDecisionAnswer(ctx context.Context, id string, t Todo, a *acceptAsk, row db.TodoDecisionRow, relayText, answer string) (acceptResult, string, error) {
	// Perform the potentially slow Agent lookup before committing, then re-read the round: the owner may have closed
	// or reopened the to-do while the lookup was in flight, so a stale answer is not inserted and only then refused.
	s.taskAgents(ctx, t)
	cur, ok := s.todoNow(id)
	if !ok {
		return acceptResult{}, "", db.ErrTodoNotFound
	}
	if acceptAskStale(a, cur) || cur.DoneAt != nil && cur.DoneBy != db.DoneByAuto && cur.DoneBy != db.DoneByReview {
		return acceptResult{}, "", db.ErrTodoCompleted
	}
	if index := slices.IndexFunc(a.Options, func(option DecisionOption) bool { return answer == option.Label }); answer != "" && index >= 0 {
		if a.Options[index].ExecutionPermission != nil && ctx.Value(ownerDecisionCardKey{}) == true {
			var err error
			ctx, err = s.checkExecutionMode(ctx, cur, a, index)
			if err != nil {
				return acceptResult{}, "", err
			}
		}
		row = ownerDecisionProvenance(ctx, cur, *a, a.Options[index], row)
	}
	if err := permconfirm.CheckReplayExecutionMode(ctx, row.ExecutionMode); err != nil {
		return acceptResult{}, "", err
	}
	askID := decisionReceiptKey(a.AskedAt)
	at := decisionNow()
	if row.ID == "" {
		row.ID = "dec_" + randomHex(8)
	}
	row.TodoID, row.CreatedAt, row.AskID = id, at, askID
	if row.SourceMessage == "" {
		row.SourceMessage = askID
	}
	receipt := &decisionAnswerReceipt{Choice: row.Choice, RelayText: relayText, Answer: answer, ExecutionMode: row.ExecutionMode,
		SourceReason: row.Reason, SourceMessage: row.SourceMessage, SourceMachine: row.SourceMachine, SourceSession: row.SourceSession,
		Delivery: decisionAnswerPending, UpdatedAt: at, DecisionAskedAt: a.AskedAt, Attestation: s.attestationForAnswer(ctx, cur, a, answer, row.ID)}
	receipt.SuccessorRuntime, _ = ctx.Value(successorRuntimeKey{}).(string)
	receipt.DecisionBlock = rolepipeline.BindDecision(ctx, rolePipelineStoreHost{s}, id)
	// Reserve before the receipt becomes visible to a sweep or a retry.
	key := decisionAnswerSendKey(id, a.AskedAt)
	if !s.beginDecisionAnswerSend(key) {
		return acceptResult{}, "", errAskStale
	}
	defer s.endDecisionAnswerSend(key)
	recorded, row, first, err := s.saveAnsweredDecision(ctx, a.AskedAt, row, receipt)
	if err != nil {
		return acceptResult{}, "", err
	}
	if first && s.todoDB() != nil {
		s.decisionInserted(ctx, row)
	}
	s.askChanged(ctx)
	s.todoPushOver(id)
	s.updateAskCards(ctx, id, recorded)
	if err := s.userDecided(ctx, id, a.AskedAt); err != nil && !errors.Is(err, db.ErrTodoStateConflict) {
		return acceptResult{}, "", err
	}
	if first {
		s.ownerDecided(id, row.ID, a.WhyOwner)
		s.decisionsChanged(ctx, id, at)
	}
	result, err := s.deliverDecisionAnswerOnce(ctx, id, a.AskedAt)
	return result, row.ID, err
}

func (s *Service) takeRecordedRecommendation(ctx context.Context, id string, t Todo, a *acceptAsk, row db.TodoDecisionRow, msg string) (acceptResult, error) {
	result, decisionID, err := s.takeRecordedDecisionAnswer(ctx, id, t, a, row, msg, a.Recommend)
	if err == nil {
		if idx := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == a.Recommend }); idx >= 0 {
			s.issueCompositeOneShot(ctx, t, a, idx, decisionID)
		}
	}
	return result, err
}

// deliverDecisionAnswerOnce performs the request's first attempt and translates every outcome into a recorded
// receipt. Only supervision/check state errors return an error; transport failures never undo the answer.
func (s *Service) deliverDecisionAnswerOnce(ctx context.Context, id string, askedAt time.Time) (acceptResult, error) {
	a, err := s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout))
	if err != nil || a == nil || a.Answer == nil {
		return acceptResult{}, cmp.Or(err, errAskStale)
	}
	if a.Answer.Delivery != decisionAnswerPending && !answerBlocked(a) {
		s.resumeRolePipelineForDecisionReceipt(ctx, id, *a)
		return decisionAnswerResult(a), nil // another attempt finished before we acquired the send lock
	}
	t, ok := s.todoNow(id)
	if !ok {
		return acceptResult{}, db.ErrTodoNotFound
	}
	receipt := *a.Answer
	if receipt.Attestation != nil { // acceptance attestation feeds the gate, not the worker (#33743)
		return s.finishAcceptanceAttestation(ctx, id, askedAt, a, receipt)
	}
	return s.submitDecision(ctx, t, a, receipt)
}

func (s *Service) confirmDecision(ctx context.Context, id string, a *acceptAsk, r decisionAnswerReceipt) (acceptResult, error) {
	if err := r.Confirm(s.decisionWriter(ctx, id, a.AskedAt)); err != nil {
		return acceptResult{}, err
	}
	if r.Observed != nil {
		return s.finishObservedDecision(ctx, id, a, r, nil)
	}
	r.Delivery, r.NeedsReconcile, r.LastError = decisionAnswerSent, false, ""
	if err := s.updateDecisionAnswerDelivery(ctx, id, a.AskedAt, r); err != nil {
		return acceptResult{}, err
	}
	return acceptSucceeded(), nil
}

func (s *Service) recordedDeliveryFailure(ctx context.Context, id string, askedAt time.Time, receipt decisionAnswerReceipt, sendErr error) (acceptResult, error) {
	s.logf("task %s: conclusion to agent after recorded answer: %v", id, sendErr)
	if receipt.HandbackPending() {
		result, err := s.decisionNotDelivered(ctx, id, askedAt, receipt.Choice, sendErr)
		if err != nil {
			return acceptResult{}, err
		}
		receipt.Delivery, receipt.NeedsReconcile = decisionAnswerNone, false
		receipt.LastError = decisionNotDeliveredReason(result.undelivered, s.botLang(ctx))
		return result, s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt)
	}
	// A coded terminal refusal stays actionable. It does not auto-retry behind the owner's back: after the terminal is
	// free, repeating this same round resumes the already-recorded answer with the same client message id.
	if receipt.Rejected() || !receipt.FeishuReply() && nodeRefusal(sendErr) && writeDelivered(sendErr) == "none" {
		receipt.Delivery = decisionAnswerBlocked
		receipt.LastError = decisionNotDeliveredReason(sendErr, s.botLang(ctx))
		if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
			return acceptResult{}, err
		}
		return acceptResult{taken: true, delivery: "blocked", undelivered: sendErr}, nil
	}
	receipt.LastError = clip(oneLine(i18n.Localize(sendErr, s.botLang(ctx))), 300)
	receipt.NeedsReconcile = receipt.ProbeID != "" || writeDelivered(sendErr) != "none"
	if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
		return acceptResult{}, err
	}
	// The answer and supervision are already committed. Do not immediately replay an uncertain transport result: the
	// periodic recovery scan and an explicit repeat both reconcile the stable client message id before trying again.
	return decisionAnswerResult(&acceptAsk{Answer: &receipt}), nil
}

type decisionAnswerSendBook struct{ running sync.Map }

func (s *Service) scheduleDecisionAnswer(id string, askedAt time.Time) {
	key := decisionAnswerSendKey(id, askedAt)
	if !s.beginDecisionAnswerSend(key) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		defer s.endDecisionAnswerSend(key)
		if err := s.deliverRecordedDecision(ctx, id, askedAt); err != nil {
			s.logf("task %s: recorded decision delivery: %v", id, err)
		}
	}()
}

func (s *Service) beginDecisionAnswerSend(key string) bool {
	_, busy := s.decisionSends.running.LoadOrStore(key, true)
	return !busy
}

func (s *Service) endDecisionAnswerSend(key string) {
	s.decisionSends.running.Delete(key)
}

func decisionAnswerSendKey(id string, askedAt time.Time) string {
	return id + "@" + askedAt.UTC().Format(time.RFC3339Nano)
}

// deliverRecordedDecision retries the exact committed answer through the same route as the first attempt. In
// particular, free-text answers use the direct owner route; they must not become hub-relayed capsules on retry.
func (s *Service) deliverRecordedDecision(ctx context.Context, id string, askedAt time.Time) error {
	a, err := s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout))
	if err != nil || a == nil || !a.Answer.Sweepable() {
		return err
	}
	_, err = s.reconcileDecisionAnswer(ctx, id, a)
	return err
}

// Restarts and explicit retries use the same receipt and echo policy.
func (s *Service) reconcileDecisionAnswer(ctx context.Context, id string, a *acceptAsk) (acceptResult, error) {
	r := *a.Answer
	if !r.MatchesAsk(a.AskedAt) || r.Delivery == agentdelivery.Verifying && !r.ValidFor(id, decisionReceiptKey(a.AskedAt)) {
		return acceptResult{}, errAskStale
	}
	if local, ok := r.LocalConfirmation(ctx); ok {
		return s.confirmDecision(local, id, a, r)
	}
	if r.Delivery != agentdelivery.Verifying && !r.NeedsReconcile && r.ProbeID == "" {
		return s.deliverDecisionAnswerOnce(ctx, id, a.AskedAt)
	}
	if cause := r.HandbackCause(s.botLang(ctx)); cause != nil {
		if r.Observed != nil {
			return s.finishObservedDecision(ctx, id, a, r, cause)
		}
		return s.recordedDeliveryFailure(ctx, id, a.AskedAt, r, cause)
	}
	t, ok := s.todoNow(id)
	if ok && r.NeedsReconcile && r.ProbeID == "" {
		for _, agent := range t.Agents {
			if agent.LinkedAt.After(a.AcceptedAt) || agent.ReleasedAt != nil && agent.ReleasedAt.Before(a.AcceptedAt) {
				continue
			}
			key := decisionSendClientMsgID(id, a.AskedAt, agent.SessionID, r.RelayText)
			if err := r.ConfirmLegacy(ctx, agent.MachineID, agent.SessionID, key, s.call, s.decisionWriter(ctx, id, a.AskedAt)); err != nil {
				return acceptResult{}, err
			}
		}
	}
	if r.RequiresRecipientCheck() {
		if _, found := s.decisionRecipient(ctx, id, r); !found {
			return decisionAnswerResult(a), nil
		}
	}
	confirmed, retry := r.Observation(ctx, s.call)
	if confirmed {
		return s.confirmDecision(ctx, id, a, r)
	}
	if retry && ok {
		if r.FeishuReply() && r.ProbePhase != proto.SessionDeliveryPrepared {
			cause := i18n.Err("rpc-errors.not_delivered")
			if err := r.RequestHandback(decisionNotDeliveredReason(cause, s.botLang(ctx)), s.decisionWriter(ctx, id, a.AskedAt)); err != nil {
				return acceptResult{}, err
			}
			return s.recordedDeliveryFailure(ctx, id, a.AskedAt, r, cause)
		}
		return s.submitDecision(ctx, t, a, r)
	}
	return decisionAnswerResult(a), nil
}

func (s *Service) updateDecisionAnswerDelivery(ctx context.Context, id string, askedAt time.Time, receipt decisionAnswerReceipt) error {
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		b.mu.Unlock()
		return errAcceptStore
	}
	cur := b.asks[id]
	if cur == nil || !cur.AskedAt.Equal(askedAt) || cur.Answer == nil {
		b.mu.Unlock()
		return nil
	}
	prior := *cur
	settled := cur.Answer.Delivery == decisionAnswerPending // a write may have been answered pending: tell the hub (#25289)
	cur.TextDelivery = agentdelivery.RecordedDelivery(cur.Answer, &receipt, time.Now().UTC(), decisionTextAgent, decisionTextRecorded)
	cur.Answer = &receipt
	if err := s.saveAcceptErrLocked(ctx); err != nil {
		*cur = prior
		b.mu.Unlock()
		return err
	}
	cp := *cur
	b.mu.Unlock()
	s.askChanged(ctx)
	s.updateAskCards(ctx, id, cp)
	s.resumeRolePipelineForDecisionReceipt(ctx, id, cp)
	if settled {
		s.tellAnswerDelivery(id, askedAt, receipt.Delivery)
	}
	return nil
}

// tellAnswerDelivery tells a hub whose hello takes it how the way to its Agent ended for the answer to task id's round
// asked at askedAt (#25289), so it settles the receipts of the writes that were answered pending. Telling it again
// changes nothing there.
func (s *Service) tellAnswerDelivery(id string, askedAt time.Time, delivery string) {
	if d, handed, ok := agentdelivery.AnswerDelivered(delivery); ok && s.hello(context.Background()).TodoAnswerDelivery {
		_ = s.hub.Tell(assistantwire.EventTodoAnswerDelivery, assistantwire.TodoAnswerDelivery{Ref: decisionAnswerSendKey(id, askedAt), Delivered: d, Handed: handed})
	}
}

// replayPendingDecisionAnswers resumes durable sends and observed replies after a manager restart.
// Only rounds with an explicit receipt are eligible; historical asks and automatic defaults retain their old recovery paths. The receipts
// settled within retell are told to the hub again (#25289): one whose write it was still keeping as the delivery
// settled, or that it missed while away (a reconnect tells the last day's), settles now.
func (s *Service) replayPendingDecisionAnswers(ctx context.Context, retell time.Duration) {
	if s.hello(ctx).Assistant.DRQuarantine || s.ensureTodosLoaded(ctx) != nil {
		return
	}
	b := &s.accept
	b.mu.Lock()
	eligible := make(map[string]acceptAsk)
	if s.loadAcceptLocked(ctx) {
		for id, a := range b.asks {
			if a != nil && a.Answer != nil && (a.Answer.Unsettled() ||
				a.Answer.PipelineResumePending || time.Since(a.Answer.UpdatedAt) < retell) {
				eligible[id] = *a
			}
		}
	}
	b.mu.Unlock()
	for id, ask := range eligible {
		if ask.Answer.Sweepable() {
			s.scheduleDecisionAnswer(id, ask.AskedAt)
			continue
		}
		if time.Since(ask.Answer.UpdatedAt) < retell {
			s.tellAnswerDelivery(id, ask.AskedAt, ask.Answer.Delivery)
		}
		s.resumeRolePipelineForDecisionReceipt(ctx, id, ask)
	}
}

func (s *Service) decisionWriter(ctx context.Context, id string, at time.Time) func(*decisionAnswerReceipt, *decisionAnswerReceipt) error {
	return func(previous, next *decisionAnswerReceipt) error {
		return s.writeDecisionIntent(context.WithoutCancel(ctx), id, at, previous, next)
	}
}

func (s *Service) bindDecision(ctx context.Context, id string, a *acceptAsk, r *decisionAnswerReceipt, retry bool) bool {
	block, ok := rolepipeline.ResolveDecisionBlock(ctx, rolePipelineStoreHost{s}, id, r.DecisionBlock, a.AskedAt, r.AnsweredAt(a.AcceptedAt), retry)
	return ok && r.MatchesAsk(a.AskedAt) && r.Bind(block, s.decisionWriter(ctx, id, a.AskedAt))
}

func (s *Service) writeDecisionIntent(ctx context.Context, id string, at time.Time, previous, next *decisionAnswerReceipt) error {
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	cur := b.asks[id]
	if cur == nil || !cur.AskedAt.Equal(at) || previous == nil && !cur.AcceptedAt.IsZero() || !cur.Answer.SameAttempt(previous) {
		return errAskStale
	}
	prior := cur.Answer
	cur.Answer = next
	if err := s.saveAcceptErrLocked(ctx); err != nil {
		cur.Answer = next.AfterWriteFailure(prior)
		return fmt.Errorf("%w: %w", errAcceptStore, err)
	}
	return nil
}

// observeDecision retains the original answer and its block before relaying it
// or recording direct evidence that the Agent already has it.
func (s *Service) observeDecision(ctx context.Context, t Todo, a *acceptAsk, row db.TodoDecisionRow, option, text string, relay bool) (acceptResult, error) {
	id, key := t.ID, decisionAnswerSendKey(t.ID, a.AskedAt)
	if !s.beginDecisionAnswerSend(key) {
		return acceptResult{}, errAskStale
	}
	defer s.endDecisionAnswerSend(key)
	if a.Answer != nil {
		if a.Answer.Delivery == agentdelivery.Verifying && a.Answer.Choice == row.Choice {
			if !relay && a.Answer.NeedsReconcile {
				return decisionAnswerResult(a), nil // told_agent never submits the earlier relay
			}
			return s.reconcileDecisionAnswer(ctx, id, a)
		}
		return acceptResult{}, errAnswerRecorded(a)
	}
	if err := s.requireUnrecordedDecision(ctx, id, a.AskedAt); err != nil {
		return acceptResult{}, err
	}
	row.AskID = decisionReceiptKey(a.AskedAt)
	r := decisionAnswerReceipt{Choice: row.Choice, Answer: option, RelayText: text, Observed: &row, ExecutionMode: row.ExecutionMode,
		Delivery: agentdelivery.Verifying, NeedsReconcile: relay, UpdatedAt: row.CreatedAt, DecisionAskedAt: a.AskedAt}
	if relay {
		settlement, _ := ctx.Value(supervisorDecisionSettlementKey{}).(supervisorSettle)
		r.DecisionBlock = settlement.block
		return s.submitDecision(ctx, t, a, r)
	}
	r.DecisionBlock = rolepipeline.BindDecision(ctx, rolePipelineStoreHost{s}, id)
	if err := s.writeDecisionIntent(ctx, id, a.AskedAt, nil, &r); err != nil {
		return acceptResult{}, err
	}
	return s.finishObservedDecision(ctx, id, a, r, nil)
}

func (s *Service) decisionRecipient(ctx context.Context, id string, r decisionAnswerReceipt) (proto.Session, bool) {
	if r.NeedsLinkCheck() {
		t, _ := s.todoNow(id)
		if !decisionAddressLinked(t, proto.Session{SessionID: r.ProbeSession, MachineID: r.ProbeMachine}, r.MatchesLink) {
			return proto.Session{}, false
		}
	}
	return r.RetryTarget(s.decisionRecipientSessions(ctx, r.ProbeMachine))
}

func (s *Service) decisionRecipientSessions(ctx context.Context, machine string) []proto.Session {
	agents, _, complete, err := s.sessionsMutedWithCompleteness(ctx, machine)
	if err != nil || !complete || s.devs != nil && !s.machineFresh(machine) {
		return nil
	}
	return s.deletionRows(ctx, machine, agents, false)
}

// submitDecision uses one target and phase protocol for card answers, supervisor
// tools, and conversation replies. Retries never rerun recipient selection.
func (s *Service) submitDecision(ctx context.Context, t Todo, a *acceptAsk, r decisionAnswerReceipt) (acceptResult, error) {
	ctx = context.WithValue(ctx, successorRuntimeKey{}, r.SuccessorRuntime)
	writer := s.decisionWriter(ctx, t.ID, a.AskedAt)
	handback := func(cause error, phase proto.SessionDeliveryState) string {
		if r.MayHandBack(phase, decisionWaitsForSupervisor(cause)) {
			return decisionNotDeliveredReason(cause, s.botLang(ctx))
		}
		return ""
	}
	send := r.WithHandbackProbe(withTaskDecisionSend(ctx, a.AskedAt), writer, handback)
	guard := func(cur Todo) bool { return cur.DoneAt == nil && !acceptAskStale(a, cur) }
	relay := ""
	if r.Answer != "" {
		relay = routedRelay
	}
	var item FeedItem
	var err error
	if r.ProbeID == "" {
		item, err = s.routeToTaskAs(send, t.Origin, t.ID, r.RelayText, relay, r.Answer, guard)
	} else if r.Resume.Required {
		worker, found := s.decisionRecipient(ctx, t.ID, r)
		pinned := agentdelivery.PinDecisionSession(worker, r.ProbeSession)
		link, linked := ownerAnswerLink(t, pinned)
		if !found || !linked || link.SessionID != r.ProbeSession || !s.bindDecision(ctx, t.ID, a, &r, true) {
			return decisionAnswerResult(a), nil
		}
		ownerCtx := s.withDecisionLink(withOwnerDecisionAnswer(send), t.ID, pinned, link)
		if link.ReleasedAt == nil && !stoppedAgent(worker) && agentdelivery.CanReceiveOwnerAnswer(worker) {
			if err = agentdelivery.BindLiveDecisionResume(ownerCtx, worker); err == nil {
				item, err = s.sendToTaskAgent(ownerCtx, t.Origin, t.ID, pinned, r.RelayText, relay, r.Answer, guard)
			}
		} else if r.Resume.CanWake() {
			owner, _ := ownerAnswerContext(ownerCtx)
			owner.relay, owner.answer = relay, r.Answer
			item, _, err = s.resumeForOwnerAnswer(ownerCtx, t, pinned, r.RelayText, guard, owner)
			if answerResumeCanTakeOver(err) {
				err = agentUnavailable("assistant-tasks.route_agents_stopped")
			}
		} else {
			return decisionAnswerResult(a), nil
		}
	} else {
		live, _ := filterTaskRouteAgents(s.taskAgents(ctx, t), true)
		worker, ok := r.OriginalTarget(live)
		if !ok || !s.bindDecision(ctx, t.ID, a, &r, true) {
			return decisionAnswerResult(a), nil
		}
		item, err = s.sendToTaskAgent(send, t.Origin, t.ID, agentdelivery.PinDecisionSession(worker, r.ProbeSession), r.RelayText, relay, r.Answer, guard)
	}
	if _, unconfirmed := errors.AsType[*completedNodeWriteError](err); unconfirmed || errors.Is(err, agentdelivery.ErrDecisionResumePending) {
		return decisionAnswerResult(&acceptAsk{Answer: &r}), nil
	}
	if errors.Is(err, errAcceptStore) || errors.Is(err, errAskStale) {
		return acceptResult{}, err
	}
	if err == nil || writeDelivered(err) == "yes" {
		r.FeedItemID = item.ID
		return s.confirmDecision(ctx, t.ID, a, r)
	}
	if r.NotSent() && a.Answer != nil && a.Answer.ProbeID != "" {
		return decisionAnswerResult(&acceptAsk{Answer: &r}), nil
	}
	if r.HandbackPending() {
		if r.LastError == "" {
			err = r.HandbackCause(s.botLang(ctx))
		}
	} else if reason := handback(err, r.ProbePhase); reason != "" {
		if saveErr := r.RequestHandback(reason, writer); saveErr != nil {
			return acceptResult{}, saveErr
		}
	}
	if r.Observed == nil {
		return s.recordedDeliveryFailure(ctx, t.ID, a.AskedAt, r, err)
	}
	if !r.HandbackPending() {
		return acceptResult{}, err
	}
	return s.finishObservedDecision(ctx, t.ID, a, r, err)
}

func (s *Service) finishObservedDecision(ctx context.Context, id string, a *acceptAsk, r decisionAnswerReceipt, sendErr error) (acceptResult, error) {
	if t, ok := s.todoNow(id); !ok || t.DoneAt != nil || acceptAskStale(a, t) ||
		!r.ValidFor(id, decisionReceiptKey(a.AskedAt)) {
		return acceptResult{}, errAskStale
	}
	row := *r.Observed
	if first, err := agentdelivery.RecordObservation(ctx, s.todoDB(), row); err != nil {
		return acceptResult{}, err
	} else if first {
		s.decisionInserted(ctx, row)
		s.ownerDecided(id, row.ID, a.WhyOwner)
		s.decisionsChanged(ctx, id, row.CreatedAt)
	}
	result := acceptSucceeded()
	r.Delivery = decisionAnswerSent
	if sendErr != nil {
		var err error
		result, err = s.decisionNotDelivered(ctx, id, a.AskedAt, r.Choice, sendErr)
		if err != nil {
			return acceptResult{}, err
		}
		r.Delivery, r.LastError = decisionAnswerNone, decisionNotDeliveredReason(result.undelivered, s.botLang(ctx))
	} else if err := s.userDecided(ctx, id, a.AskedAt); err != nil {
		return acceptResult{}, err
	}
	chosen, delivery := agentdelivery.ObservedChoice(r, a.Recommend, decisionTextAgent, decisionTextRecorded)
	if err := s.endAskWithTextDelivery(ctx, id, a.AskedAt, "", chosen, delivery, &r); err != nil {
		return acceptResult{}, err
	}
	return result, nil
}
