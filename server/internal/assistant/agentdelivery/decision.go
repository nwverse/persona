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
	// Observed records an answer that cannot be sent by a retry. For a relayed
	// supervisor choice, the original recipient must confirm the exact message.
	Observed              *db.TodoDecisionRow `json:"observed_decision,omitempty"`
	ProbeMachine          string              `json:"probe_machine,omitempty"`
	ProbeSession          string              `json:"probe_session,omitempty"`
	ProbeID               string              `json:"probe_id,omitempty"`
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
	// Attestation is the owner's acceptance/deployment confirmation bound to this round's snapshot (#33743).
	Attestation *assistantwire.TodoOwnerAttestation `json:"attestation,omitempty"`
}

// DecisionAnswerReceipt is persisted alongside its ask round.
type DecisionAnswerReceipt = decisionAnswerReceipt

// Verifying is intentionally distinct from the retryable send queue. A manager
// restoring this receipt may confirm it, but must never type its words again.
const Verifying = "verifying"

type probeKey struct{}

// WithDecisionProbe installs the persistence step for the final target selected by the task router.
func WithDecisionProbe(ctx context.Context, prepare func(machine, session, msgID string) error) context.Context {
	return context.WithValue(ctx, probeKey{}, prepare)
}

func PrepareDecisionProbe(ctx context.Context, machine, session, msgID string) error {
	if prepare, ok := ctx.Value(probeKey{}).(func(string, string, string) error); ok {
		if machine == "" || session == "" || msgID == "" {
			return errors.New("decision relay is missing its target or message ID")
		}
		return prepare(machine, session, msgID)
	}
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

// CanFinish fences the post-delivery write against another answer from this round.
func (r *decisionAnswerReceipt) CanFinish(next *decisionAnswerReceipt) bool {
	if r == nil {
		return next == nil || next.Delivery == "none"
	}
	return r.Delivery == Verifying && next != nil && r.Observed != nil && next.Observed != nil && r.Observed.ID == next.Observed.ID
}

func (r *decisionAnswerReceipt) Settled(at time.Time) *decisionAnswerReceipt {
	if r == nil {
		return nil
	}
	receipt := *r
	receipt.UpdatedAt, receipt.PipelineResumePending = at, receipt.Delivery == "sent" && receipt.Attestation == nil
	receipt.Observed, receipt.NeedsReconcile = nil, false
	receipt.ProbeMachine, receipt.ProbeSession, receipt.ProbeID = "", "", ""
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

// ConfirmedObservation accepts direct evidence from an already-told worker or
// a matching transcript receipt from the original supervisor relay target.
func (r decisionAnswerReceipt) ConfirmedObservation(ctx context.Context, call func(context.Context, string, string, any, any) error) bool {
	if !r.NeedsReconcile {
		return r.ProbeMachine == "" && r.ProbeSession == "" && r.ProbeID == ""
	}
	seen, _ := DecisionEcho(ctx, r.ProbeMachine, r.ProbeSession, r.ProbeID, call)
	return seen
}

// SendTaskMessage checks the node's delivery flags only for a prepared supervisor
// relay. A queued or held submission stays tied to its original transcript probe.
func SendTaskMessage(ctx context.Context, machine, method string, params map[string]any,
	call func(context.Context, string, string, any, any) error, afterWrite func(string, error) error,
) error {
	if ctx.Value(probeKey{}) == nil {
		return call(ctx, machine, method, params, nil)
	}
	var reply struct {
		OK      bool `json:"ok"`
		Queued  bool `json:"queued"`
		Held    bool `json:"held"`
		Waits   bool `json:"waits_on_computer"`
		Compact bool `json:"compact_after_turn"`
	}
	if err := call(ctx, machine, method, params, &reply); err != nil {
		return err
	}
	if !reply.OK || reply.Queued || reply.Held || reply.Waits || reply.Compact {
		return afterWrite(method, errors.New("decision relay awaits delivery confirmation"))
	}
	return nil
}
