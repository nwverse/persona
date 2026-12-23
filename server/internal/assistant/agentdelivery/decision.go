package agentdelivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// decisionAnswerReceipt is the durable outbox entry embedded in the answered ask. The ask round is its idempotency
// key. RelayText and Answer are kept so a manager restart retries exactly the words the owner approved, not a newly
// localized rendering of them.
type decisionAnswerReceipt struct {
	// Observed is the original owner answer. A supervisor relay must be
	// reconciled against the recipient and key selected before the first send.
	Observed              *db.TodoDecisionRow `json:"observed_decision,omitempty"`
	ProbeMachine          string              `json:"probe_machine,omitempty"`
	ProbeSession          string              `json:"probe_session,omitempty"`
	ProbeID               string              `json:"probe_id,omitempty"`
	ProbePhase            string              `json:"probe_phase,omitempty"`
	DecisionBlock         string              `json:"decision_block,omitempty"`
	PipelineResumePending bool                `json:"pipeline_resume_pending,omitempty"`
	ExecutionMode         string              `json:"execution_mode,omitempty"`
	SuccessorRuntime      string              `json:"successor_runtime,omitempty"`
	Choice                string              `json:"choice"`
	Response              string              `json:"response,omitempty"`
	RelayText             string              `json:"relay_text"`
	Answer                string              `json:"answer"`
	SourceReason          string              `json:"source_reason,omitempty"`
	SourceMessage         string              `json:"source_message,omitempty"`
	SourceMachine         string              `json:"source_machine,omitempty"`
	SourceSession         string              `json:"source_session,omitempty"`
	FeedItemID            string              `json:"feed_item_id,omitempty"`
	Delivery              string              `json:"delivery"`
	LastError             string              `json:"last_error,omitempty"`
	// NeedsReconcile means the previous transport outcome may have reached the Agent. Replays must ask echo_status
	// before sending again; an unknown echo result leaves the answer pending rather than risking duplicate input.
	NeedsReconcile bool      `json:"needs_reconcile,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
	ConfirmedAt    time.Time `json:"confirmed_at,omitzero"`
	// Attestation is the owner's acceptance/deployment confirmation bound to this round's snapshot (#33743).
	Attestation *assistantwire.TodoOwnerAttestation `json:"attestation,omitempty"`
}

// DecisionAnswerReceipt is persisted alongside its ask round.
type DecisionAnswerReceipt = decisionAnswerReceipt

// Verifying holds either an answer the worker already has or a supervisor
// relay. Prepared has not called the node. Submitted requires node evidence
// for a retry, and accepted (including queued input) may only be confirmed.
const (
	Verifying = "verifying"
	prepared  = "prepared"
	submitted = "submitted"
	accepted  = "accepted"
	proven    = "confirmed"
)

type probeKey struct{}

type decisionProbe struct {
	receipt *decisionAnswerReceipt
	persist func(previous, next *DecisionAnswerReceipt) error
	retry   bool
}

// WithProbe installs the persistence step for the final target selected by the
// task router. A restored intent is never rebound to a different worker or key.
func (r *decisionAnswerReceipt) WithProbe(ctx context.Context, persist func(previous, next *DecisionAnswerReceipt) error) context.Context {
	return context.WithValue(ctx, probeKey{}, decisionProbe{receipt: r, persist: persist, retry: r.ProbeID != ""})
}

func PrepareDecisionProbe(ctx context.Context, machine, session, msgID string) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok {
		return nil
	}
	if machine == "" || session == "" || msgID == "" {
		return errors.New("decision relay is missing its target or message ID")
	}
	r := p.receipt
	if p.retry {
		if r.ProbePhase != prepared && r.ProbePhase != submitted || machine != r.ProbeMachine || session != r.ProbeSession || msgID != r.ProbeID {
			return errors.New("decision relay target changed")
		}
		return nil
	}
	intent := *r
	intent.ProbeMachine, intent.ProbeSession, intent.ProbeID, intent.ProbePhase = machine, session, msgID, prepared
	if err := p.persist(nil, &intent); err != nil {
		return err
	}
	*r = intent
	return nil
}

// advance persists a copy and only changes the local send after the CAS.
func (p decisionProbe) advance(phase string) error {
	next := *p.receipt
	next.ProbePhase = phase
	if phase == proven {
		next.ConfirmedAt = time.Now().UTC()
	}
	if err := p.persist(p.receipt, &next); err != nil {
		return err
	}
	*p.receipt = next
	return nil
}

// DecisionEcho never treats unavailable transcript evidence as a negative confirmation.
func DecisionEcho(ctx context.Context, machine, session, msgID string,
	call func(context.Context, string, string, any, any) error,
) (seen, unknown bool) {
	if machine == "" || session == "" || msgID == "" {
		return false, true
	}
	probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var receipt proto.SessionEchoStatus
	err := call(probe, machine, proto.MethodSessionEchoStatus,
		proto.SessionEchoParams{SessionID: wireids.SessionID(session), ClientMsgID: wireids.ClientMsgID(msgID)}, &receipt)
	if err != nil {
		return false, true
	}
	return receipt.State == proto.EchoSeen, receipt.State != proto.EchoSeen && receipt.State != proto.EchoKnownUnseen
}

// CommitAnswer keeps the ask and the ledger atomic when backed by Postgres.
// An in-memory store can only proceed after confirming its insert.
func CommitAnswer(ctx context.Context, store interface {
	InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error)
}, row db.TodoDecisionRow, answer any, fallback func() error, unavailable error) (db.TodoDecisionRow, bool, error) {
	if atomic, ok := store.(interface {
		CommitTodoDecisionAnswer(context.Context, db.TodoDecisionRow, any) (db.TodoDecisionRow, bool, error)
	}); ok {
		return atomic.CommitTodoDecisionAnswer(ctx, row, answer)
	}
	if store != nil {
		if first, err := store.InsertTodoDecision(ctx, row); err != nil || !first {
			return row, false, cmp.Or(err, unavailable)
		}
	}
	return row, true, fallback()
}

// RecordObservation retries only the original ledger insert. A conflict can be
// the result of the first insert succeeding before the receipt write failed.
func RecordObservation(ctx context.Context, store interface {
	InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error)
	ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
}, row db.TodoDecisionRow) (bool, error) {
	if store == nil {
		return false, nil
	}
	first, err := store.InsertTodoDecision(ctx, row)
	if first || err != nil {
		return first, err
	}
	rows, err := store.ListTodoDecisions(ctx, row.TodoID, true)
	if err != nil {
		return false, err
	}
	for _, prior := range rows {
		if prior.ID == row.ID && prior.AskID == row.AskID && prior.Choice == row.Choice && prior.SupersededBy == "" {
			return false, nil
		}
	}
	return false, db.ErrDecisionRecorded
}

func (r *decisionAnswerReceipt) Unsettled() bool {
	return r != nil && (r.Delivery == "pending" || r.Delivery == Verifying)
}

func (r decisionAnswerReceipt) ValidFor(id, ask string) bool {
	return r.Observed != nil && r.Observed.AskID == ask && r.Observed.TodoID == id && r.Observed.Choice == r.Choice
}

// CanFinish fences the post-delivery write against another answer from this round.
func (r *decisionAnswerReceipt) CanFinish(next *decisionAnswerReceipt) bool {
	if r == nil {
		return next == nil || next.Delivery == "none"
	}
	return r.Delivery == Verifying && next != nil && r.Observed != nil && next.Observed != nil && r.Observed.ID == next.Observed.ID &&
		r.ProbePhase == next.ProbePhase && r.ProbeMachine == next.ProbeMachine && r.ProbeSession == next.ProbeSession && r.ProbeID == next.ProbeID
}

// AnsweredAt preserves the original owner action even when its ledger entry
// can only be committed much later. ConfirmedAt records delivery confirmation.
func (r *decisionAnswerReceipt) AnsweredAt(now time.Time) time.Time {
	if r != nil && r.Observed != nil && !r.Observed.CreatedAt.IsZero() {
		return r.Observed.CreatedAt
	}
	return now
}

func (r *decisionAnswerReceipt) Settled(at time.Time) *decisionAnswerReceipt {
	if r == nil {
		return nil
	}
	receipt := *r
	receipt.UpdatedAt, receipt.PipelineResumePending = at, receipt.Delivery == "sent" && receipt.Attestation == nil
	if receipt.Delivery == "sent" && receipt.ConfirmedAt.IsZero() {
		receipt.ConfirmedAt = at
	}
	receipt.Observed, receipt.NeedsReconcile = nil, false
	receipt.ProbeMachine, receipt.ProbeSession, receipt.ProbeID, receipt.ProbePhase = "", "", "", ""
	return &receipt
}

// Replay repairs only a previously delivered receipt that stored the display
// choice alone. Never infer a resend payload or accept a mismatched pair.
func (r decisionAnswerReceipt) Replay(chosen, recommended string, text bool) (*decisionAnswerReceipt, bool) {
	if r.Delivery == "sent" && r.Attestation == nil && r.Answer == "" && r.RelayText == "" && r.Choice == chosen {
		if text {
			r.RelayText = r.Choice
		} else {
			r.Choice = cmp.Or(r.Choice, recommended)
			r.Answer = r.Choice
		}
	}
	return &r, r.Choice == cmp.Or(r.Answer, strings.TrimSpace(r.RelayText))
}

// RequireUnrecorded refuses a new delivery when the same ask is already in the ledger.
func RequireUnrecorded(ctx context.Context, st interface {
	ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
}, id, ask string, recorded func(string) error, unavailable error) error {
	if st == nil {
		return nil
	}
	rows, err := st.ListTodoDecisions(ctx, id, true)
	if err != nil {
		return fmt.Errorf("%w: %w", unavailable, err)
	}
	for _, row := range rows {
		if row.AskID == ask {
			return recorded(row.Choice)
		}
	}
	return nil
}

// CheckCurrentDecisionEcho uses one resolved Agent list for both guard and selection.
// A disappeared worker is an unknown echo and cannot authorize a second delivery.
func CheckCurrentDecisionEcho(ctx context.Context, agents []proto.Session, pick func([]proto.Session) proto.Session,
	identity func(string) string, call func(context.Context, string, string, any, any) error,
) (seen, unknown bool) {
	if len(agents) == 0 {
		return false, true
	}
	lead := pick(agents)
	return DecisionEcho(ctx, lead.MachineID, lead.SessionID, identity(lead.SessionID), call)
}

// Outcome maps an internal observation to the owner-visible delivery outcome.
func (r decisionAnswerReceipt) Outcome() (string, error) {
	switch r.Delivery {
	case "pending", Verifying:
		return "pending", nil
	case "blocked", "none":
		if r.LastError != "" {
			return r.Delivery, errors.New(r.LastError)
		}
		return r.Delivery, nil
	}
	return "", nil
}

// Observation distinguishes an accepted relay from an interrupted preparation.
// A prepared receipt is itself proof of no submission. The node legitimately
// has no record of a send interrupted before the submission transition.
func (r decisionAnswerReceipt) Observation(ctx context.Context, call func(context.Context, string, string, any, any) error) (confirmed, retry bool) {
	if !r.NeedsReconcile {
		return r.ProbeMachine == "" && r.ProbeSession == "" && r.ProbeID == "" && r.ProbePhase == "", false
	}
	if r.ProbeMachine == "" || r.ProbeSession == "" || r.ProbeID == "" {
		return false, false
	}
	if r.ProbePhase == proven {
		return true, false
	}
	if r.ProbePhase == prepared {
		return false, true
	}
	seen, unknown := DecisionEcho(ctx, r.ProbeMachine, r.ProbeSession, r.ProbeID, call)
	return seen, !seen && !unknown && r.ProbePhase == submitted
}

// Confirm persists an exact echo before the ledger write. A later failure
// must not require the same transcript entry to remain available.
func (r *decisionAnswerReceipt) Confirm(persist func(previous, next *DecisionAnswerReceipt) error) error {
	if !r.NeedsReconcile || r.ProbePhase == proven {
		return nil
	}
	return (decisionProbe{receipt: r, persist: persist}).advance(proven)
}

// OriginalTarget restricts a prepared retry to the worker still linked to the task.
func (r decisionAnswerReceipt) OriginalTarget(agents []proto.Session) (proto.Session, bool) {
	for _, worker := range agents {
		if worker.SessionID == r.ProbeSession && worker.MachineID == r.ProbeMachine {
			return worker, true
		}
	}
	return proto.Session{}, false
}

// SendTaskMessage checks the node's delivery flags only for a prepared supervisor
// relay. A queued or held submission stays tied to its original transcript probe.
func SendTaskMessage(ctx context.Context, machine, method string, params map[string]any,
	call func(context.Context, string, string, any, any) error, afterWrite func(string, error) error,
) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok {
		return call(ctx, machine, method, params, nil)
	}
	wireMethod := method
	if p.receipt.ProbePhase == submitted {
		// Have the node verify the same proof again at the write boundary.
		wireMethod = proto.MethodSessionSendUnseen
	}
	if err := p.advance(submitted); err != nil {
		return err
	}
	var reply struct {
		OK        bool   `json:"ok"`
		Queued    bool   `json:"queued"`
		Held      bool   `json:"held"`
		Waits     bool   `json:"waits_on_computer"`
		Compact   bool   `json:"compact_after_turn"`
		Duplicate bool   `json:"duplicate"`
		Delivered string `json:"delivered"`
	}
	if err := call(ctx, machine, wireMethod, params, &reply); err != nil {
		return err
	}
	phase := proven
	if !reply.OK || reply.Queued || reply.Held || reply.Waits || reply.Compact || reply.Duplicate || reply.Delivered != "" && reply.Delivered != "yes" {
		phase = accepted
	}
	if err := p.advance(phase); err != nil {
		return afterWrite(method, err)
	}
	if phase == accepted {
		return afterWrite(method, errors.New("decision relay awaits delivery confirmation"))
	}
	return nil
}
