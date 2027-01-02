package clientop_test

// Real-code JSONL trace emitter for spec/formal/clientop/ClientOpReceiptU1.tla.
//
// Each scenario drives deterministic operations through the real exported
// clientop production functions (Prepare, OwnedReceipt, State,
// MessageTypedNothing, Converge, IsTerminal, ReadView, RecordModelInput,
// WithModelInput, SendReceipt, ConvergeSendResult, BeginChannelSend,
// DeadlineDeliveredNone, ClassifyHeldStartNodeErr) and records one checkpoint
// per modeled call. The in-test op ledger mirrors the Hub/DB BeginClientOp,
// FinishClientOp, RecoverClientOps and ReopenClientOp contracts exactly as
// existing tests mirror FinishClientOp; sent_messages is the real
// clientoptest.SentMessages store. Setting PERSONA_CLIENTOP_TRACE_DIR writes
// one <scenario>.jsonl per scenario; unset writes nothing.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientopstore"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

type clientOpTraceState struct {
	Prepared       string `json:"prepared"`
	Digest         string `json:"digest"`
	ClientMsgID    string `json:"clientMsgID"`
	ReqOwner       string `json:"reqOwner"`
	OpState        string `json:"opState"`
	OpOwner        string `json:"opOwner"`
	ExecOwner      string `json:"execOwner"`
	ExecCount      int    `json:"execCount"`
	Reopened       bool   `json:"reopened"`
	Converged      bool   `json:"converged"`
	Retryable      bool   `json:"retryable"`
	Locked         string `json:"locked"`
	Age            string `json:"age"`
	Recovered      string `json:"recovered"`
	Terminal       bool   `json:"terminal"`
	ModelInput     string `json:"modelInput"`
	ModelProjected string `json:"modelProjected"`
	ProjectedFresh bool   `json:"projectedFresh"`
	SendTarget     string `json:"sendTarget"`
	SendState      string `json:"sendState"`
	Dispatches     int    `json:"dispatches"`
	ChannelClaim   string `json:"channelClaim"`
	HeldEvidence   string `json:"heldEvidence"`
	HeldOutcome    string `json:"heldOutcome"`
	Last           string `json:"last"`
}

type clientOpTraceRow struct {
	Scenario string             `json:"scenario"`
	Seq      int                `json:"seq"`
	Actions  []string           `json:"actions"`
	State    clientOpTraceState `json:"state"`
}

type traceManagerKey struct{}

// traceOpLedger mirrors the Hub/DB client_ops store contract (BeginClientOp,
// FinishClientOp, ReopenClientOp, RecoverClientOps, model-input proofs) so the
// real clientop functions can run against deterministic state.
type traceOpLedger struct {
	op          clientopstore.ClientOp
	present     bool
	owner       string
	executions  int
	finishCalls int
	now         time.Time
	modelInput  devicewire.ModelInputState
}

func (l *traceOpLedger) ClientOp(_ context.Context, id string) (*clientopstore.ClientOp, error) {
	if !l.present || id != l.op.ID {
		return nil, nil
	}
	copied := l.op
	return &copied, nil
}

func (l *traceOpLedger) FinishClientOp(_ context.Context, id, state string, result json.RawMessage) error {
	l.finishCalls++
	if !l.present || id != l.op.ID {
		return nil
	}
	unfinished := l.op.State == "pending" || (l.op.State == "unknown" && l.op.RecoveredAt != nil && len(l.op.Result) == 0)
	if !unfinished {
		return nil
	}
	l.op.State = state
	l.op.Result = append(json.RawMessage(nil), result...)
	l.op.RecoveredAt = nil
	l.op.UpdatedAt = l.now
	return nil
}

func (l *traceOpLedger) MessageModelInput(_ context.Context, machine, session, id string) (devicewire.ModelInputState, error) {
	if machine == "m1" && session == "s1" && id == "op1" && l.modelInput != "" {
		return l.modelInput, nil
	}
	return devicewire.ModelInputUnconfirmed, nil
}

func (l *traceOpLedger) RecordModelInput(_ context.Context, machine string, proof devicewire.ModelInputReport) error {
	if machine != "m1" || string(proof.ClientMsgID) != "op1" {
		return errors.New("unexpected model input target")
	}
	l.modelInput = proof.State
	return nil
}

func (l *traceOpLedger) begin(owner, kind, digest string) string {
	if !l.present {
		l.present = true
		l.owner = owner
		l.op = clientopstore.ClientOp{
			ID:        "op1",
			Kind:      kind,
			Target:    devicewire.ClientOpTarget("/api/v1/sessions/m1/s1/messages", ""),
			Digest:    digest,
			State:     "pending",
			CreatedAt: l.now,
			UpdatedAt: l.now,
		}
		l.executions++
		return "claimed"
	}
	if l.owner != owner || l.op.Digest != digest {
		return "reused"
	}
	return "replayed"
}

func (l *traceOpLedger) retry(owner string) string {
	if !l.present || l.op.State != "pending" || l.owner != owner {
		return "refused"
	}
	l.executions++
	return "re_executed"
}

func (l *traceOpLedger) recover() bool {
	if !l.present || l.op.State != "pending" {
		return false
	}
	l.op.State = "unknown"
	l.op.Result = nil
	recoveredAt := l.now
	l.op.RecoveredAt = &recoveredAt
	l.op.UpdatedAt = l.now
	return true
}

func (l *traceOpLedger) reopen() bool {
	if !l.present || (l.op.State != "failed" && l.op.State != "unknown") {
		return false
	}
	l.op.State = "pending"
	l.op.Result = nil
	l.op.RecoveredAt = nil
	l.op.UpdatedAt = l.now
	return true
}

func (l *traceOpLedger) snapshot() *clientopstore.ClientOp {
	if !l.present {
		return nil
	}
	copied := l.op
	return &copied
}

type clientOpTraceRecorder struct {
	t            *testing.T
	scenario     string
	state        clientOpTraceState
	ledger       *traceOpLedger
	sends        *clientoptest.SentMessages
	now          time.Time
	settle       func(error) error
	rows         []clientOpTraceRow
	seenActions  map[string]bool
	preparedKind string
	preparedRaw  string
	preparedJSON string
}

func traceTerminalNow(state, age, recovered string) bool {
	switch state {
	case "done", "failed":
		return true
	case "pending":
		return age == "stale"
	case "unknown":
		return recovered != "grace"
	default:
		return false
	}
}

func newClientOpTraceRecorder(t *testing.T, name string) *clientOpTraceRecorder {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	r := &clientOpTraceRecorder{
		t:        t,
		scenario: name,
		state: clientOpTraceState{
			Prepared:       "none",
			Digest:         "none",
			ClientMsgID:    "none",
			ReqOwner:       "none",
			OpState:        "none",
			OpOwner:        "none",
			ExecOwner:      "none",
			ExecCount:      0,
			Reopened:       false,
			Converged:      false,
			Retryable:      false,
			Locked:         "none",
			Age:            "fresh",
			Recovered:      "none",
			Terminal:       false,
			ModelInput:     "none",
			ModelProjected: "unconfirmed",
			ProjectedFresh: false,
			SendTarget:     "none",
			SendState:      "none",
			Dispatches:     0,
			ChannelClaim:   "none",
			HeldEvidence:   "none",
			HeldOutcome:    "none",
			Last:           "none",
		},
		ledger:      &traceOpLedger{now: now},
		sends:       &clientoptest.SentMessages{},
		now:         now,
		seenActions: map[string]bool{},
	}
	r.record()
	return r
}

func (r *clientOpTraceRecorder) record(actions ...string) {
	r.t.Helper()
	rowActions := make([]string, len(actions))
	copy(rowActions, actions)
	for _, action := range actions {
		r.seenActions[action] = true
	}
	r.rows = append(r.rows, clientOpTraceRow{
		Scenario: r.scenario,
		Seq:      len(r.rows),
		Actions:  rowActions,
		State:    r.state,
	})
}

func (r *clientOpTraceRecorder) syncClock() {
	r.ledger.now = r.now
}

func tracePrepareExpectation(kind, raw, action string) (wantID, wantModelState, wantLast string) {
	switch action {
	case "PrepareMessage":
		return "op1", "message", "prepared"
	case "PrepareClarify":
		return "approval-question-op1", "clarify", "prepared"
	case "PrepareClarifyKept":
		return "kept", "clarify_kept", "prepared"
	case "PrepareResolve":
		return "none", "resolve", "prepared"
	default:
		return "", "", ""
	}
}

func (r *clientOpTraceRecorder) prepare(action string) {
	r.t.Helper()
	var kind, raw string
	switch action {
	case "PrepareMessage":
		kind, raw = "message", `{"text":"hi","client_msg_id":"old"}`
	case "PrepareClarify":
		kind, raw = "clarify", `{}`
	case "PrepareClarifyKept":
		kind, raw = "clarify", `{"client_msg_id":"kept"}`
	case "PrepareResolve":
		kind, raw = "resolve", `{"allow":true,"values":{"password":"sample-secret"}}`
	default:
		r.t.Fatalf("unknown prepare action %q", action)
	}
	wantID, wantModelState, wantLast := tracePrepareExpectation(kind, raw, action)
	body, params := clientop.Prepare(kind, "op1", []byte(raw))
	if wantID == "none" {
		var sent map[string]any
		if err := json.Unmarshal(body, &sent); err != nil {
			r.t.Fatalf("%s body: %v", action, err)
		}
		if _, present := sent["client_msg_id"]; present {
			r.t.Fatalf("%s unexpectedly set client_msg_id: %s", action, body)
		}
	} else {
		var sent map[string]any
		if err := json.Unmarshal(body, &sent); err != nil || sent["client_msg_id"] != wantID {
			r.t.Fatalf("%s body = %s, want client_msg_id %q", action, body, wantID)
		}
		object, ok := params.(map[string]any)
		if !ok || object["client_msg_id"] != wantID {
			r.t.Fatalf("%s digest params = %#v, want client_msg_id %q", action, params, wantID)
		}
	}
	if action == "PrepareResolve" {
		// The forwarded body keeps the answers for the manager; only the receipt digest hides them.
		var sent map[string]any
		if err := json.Unmarshal(body, &sent); err != nil || sent["values"] == nil {
			r.t.Fatalf("%s body = %s, want forwarded resolve values", action, body)
		}
	}
	digestJSON, err := json.Marshal(params)
	if err != nil {
		r.t.Fatalf("%s digest params marshal: %v", action, err)
	}
	if action == "PrepareResolve" && bytes.Contains(digestJSON, []byte("sample-secret")) {
		r.t.Fatalf("%s digest params leaked the resolve value: %s", action, digestJSON)
	}
	r.preparedKind, r.preparedRaw, r.preparedJSON = kind, raw, string(digestJSON)
	r.state.Prepared = wantModelState
	r.state.Digest = "d1"
	r.state.ClientMsgID = wantID
	r.state.Last = wantLast
	r.record(action)
}

func (r *clientOpTraceRecorder) prepareReplay() {
	r.t.Helper()
	if r.state.Prepared == "none" || r.preparedKind == "" {
		r.t.Fatal("PrepareReplay without a prepared operation")
	}
	_, params := clientop.Prepare(r.preparedKind, "op1", []byte(r.preparedRaw))
	digestJSON, err := json.Marshal(params)
	if err != nil {
		r.t.Fatalf("PrepareReplay marshal: %v", err)
	}
	if string(digestJSON) != r.preparedJSON {
		r.t.Fatalf("PrepareReplay digest changed: %s, want %s", digestJSON, r.preparedJSON)
	}
	r.state.Last = "digest_stable"
	r.record("PrepareReplay")
}

func (r *clientOpTraceRecorder) ownedResolve(action string) {
	r.t.Helper()
	owner := ""
	ok := action != "OwnedDeny"
	switch action {
	case "OwnedAcceptA":
		owner = "mgrA"
	case "OwnedAcceptB":
		owner = "mgrB"
	case "OwnedDeny":
	default:
		r.t.Fatalf("unknown owned action %q", action)
	}
	var receiptRan, forwardRan bool
	var gotManager string
	handler := clientop.OwnedReceipt(
		func(w http.ResponseWriter, req *http.Request) (string, bool) {
			if !ok {
				w.WriteHeader(http.StatusForbidden)
				return "", false
			}
			return owner, true
		},
		func(req *http.Request, id string) *http.Request {
			return req.WithContext(context.WithValue(req.Context(), traceManagerKey{}, id))
		},
		func(next http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, req *http.Request) {
				receiptRan = true
				next(w, req)
			}
		},
		func(w http.ResponseWriter, req *http.Request) {
			forwardRan = true
			gotManager, _ = req.Context().Value(traceManagerKey{}).(string)
			w.WriteHeader(http.StatusOK)
		},
	)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/messages", nil)
	w := httptest.NewRecorder()
	handler(w, req)
	if ok {
		if !receiptRan || !forwardRan || gotManager != owner {
			r.t.Fatalf("%s: receipt=%v forward=%v manager=%q, want manager %q", action, receiptRan, forwardRan, gotManager, owner)
		}
		r.state.ReqOwner = owner
		if owner == "mgrA" {
			r.state.Last = "owner_a"
		} else {
			r.state.Last = "owner_b"
		}
	} else {
		if receiptRan || forwardRan || gotManager != "" {
			r.t.Fatalf("%s: receipt=%v forward=%v manager=%q, want none", action, receiptRan, forwardRan, gotManager)
		}
		r.state.ReqOwner = "none"
		r.state.Last = "owner_denied"
	}
	r.record(action)
}

func (r *clientOpTraceRecorder) ownedClaim(action string) {
	r.t.Helper()
	owner := r.state.ReqOwner
	if owner == "none" {
		r.t.Fatalf("%s: no resolved owner", action)
	}
	var receiptRan, forwardRan bool
	var outcome string
	var forwardCalls int
	handler := clientop.OwnedReceipt(
		func(http.ResponseWriter, *http.Request) (string, bool) { return owner, true },
		func(req *http.Request, id string) *http.Request {
			return req.WithContext(context.WithValue(req.Context(), traceManagerKey{}, id))
		},
		func(next http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, req *http.Request) {
				receiptRan = true
				if id, _ := req.Context().Value(traceManagerKey{}).(string); id != owner {
					r.t.Errorf("%s: forwarded manager %q, want %q", action, id, owner)
				}
				r.syncClock()
				switch action {
				case "ClaimOp", "ReplayOp", "ConflictOp":
					outcome = r.ledger.begin(owner, "message", r.state.Digest)
					if outcome == "claimed" {
						next(w, req)
						return
					}
					if outcome == "reused" {
						w.WriteHeader(http.StatusConflict)
						return
					}
					w.WriteHeader(http.StatusOK)
				case "ClaimRetry":
					outcome = r.ledger.retry(owner)
					if outcome == "re_executed" {
						next(w, req)
						return
					}
					w.WriteHeader(http.StatusConflict)
				default:
					r.t.Errorf("unknown claim action %q", action)
				}
			}
		},
		func(w http.ResponseWriter, req *http.Request) {
			forwardCalls++
			forwardRan = true
			w.WriteHeader(http.StatusOK)
		},
	)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/messages", nil)
	w := httptest.NewRecorder()
	handler(w, req)
	if !receiptRan {
		r.t.Fatalf("%s: receipt wrapper did not run", action)
	}
	switch action {
	case "ClaimOp":
		if outcome != "claimed" || !forwardRan || forwardCalls != 1 {
			r.t.Fatalf("ClaimOp: outcome=%q forward=%v calls=%d", outcome, forwardRan, forwardCalls)
		}
		if r.state.Prepared == "none" || r.state.Prepared == "claimed" || r.state.ReqOwner == "none" || r.state.OpState != "none" {
			r.t.Fatalf("ClaimOp guard not met: %+v", r.state)
		}
		r.state.OpOwner = owner
		r.state.ExecOwner = owner
		r.state.OpState = "pending"
		r.state.ExecCount = 1
		r.state.Prepared = "claimed"
		r.state.Locked = "none"
		r.state.Converged = false
		r.state.Retryable = false
		r.state.Reopened = false
		r.state.Recovered = "none"
		r.state.Age = "fresh"
		r.state.Terminal = false
		r.state.HeldEvidence = "none"
		r.state.HeldOutcome = "none"
		r.state.Last = "claimed"
		if r.ledger.executions != 1 {
			r.t.Fatalf("ClaimOp executions = %d, want 1", r.ledger.executions)
		}
	case "ReplayOp":
		if outcome != "replayed" || forwardRan || forwardCalls != 0 {
			r.t.Fatalf("ReplayOp: outcome=%q forward=%v calls=%d", outcome, forwardRan, forwardCalls)
		}
		if r.state.OpState == "none" || r.state.ReqOwner != r.state.OpOwner || r.state.ExecCount >= 2 {
			r.t.Fatalf("ReplayOp guard not met: %+v", r.state)
		}
		r.state.Last = "replayed"
	case "ConflictOp":
		if outcome != "reused" || forwardRan || forwardCalls != 0 {
			r.t.Fatalf("ConflictOp: outcome=%q forward=%v calls=%d", outcome, forwardRan, forwardCalls)
		}
		if r.state.OpState == "none" || r.state.ReqOwner == "none" || r.state.ReqOwner == r.state.OpOwner {
			r.t.Fatalf("ConflictOp guard not met: %+v", r.state)
		}
		r.state.Last = "reused"
	case "ClaimRetry":
		if outcome != "re_executed" || !forwardRan || forwardCalls != 1 {
			r.t.Fatalf("ClaimRetry: outcome=%q forward=%v calls=%d", outcome, forwardRan, forwardCalls)
		}
		if r.state.OpState != "pending" || !r.state.Reopened || r.state.ReqOwner != r.state.OpOwner || r.state.ExecCount >= 2 {
			r.t.Fatalf("ClaimRetry guard not met: %+v", r.state)
		}
		r.state.ExecCount = 1 + r.state.ExecCount
		r.state.Last = "re_executed"
		if r.ledger.executions != r.state.ExecCount {
			r.t.Fatalf("ClaimRetry executions = %d, want %d", r.ledger.executions, r.state.ExecCount)
		}
	}
	r.record(action)
}

func (r *clientOpTraceRecorder) finish(action string) {
	r.t.Helper()
	var status int
	var body string
	switch action {
	case "FinishDone":
		status, body = http.StatusOK, `{"ok":true}`
	case "FinishFailed":
		status, body = http.StatusBadRequest, `{"error":"invalid"}`
	case "FinishUnknown":
		status, body = http.StatusBadGateway, `{"delivered":"unknown"}`
	case "FinishUnknownRetryable":
		status, body = http.StatusServiceUnavailable, `{}`
	default:
		r.t.Fatalf("unknown finish action %q", action)
	}
	if r.state.OpState != "pending" {
		r.t.Fatalf("%s: opState = %q, want pending", action, r.state.OpState)
	}
	gotState := clientop.State("message", status, []byte(body))
	typedNothing := clientop.MessageTypedNothing(status, []byte(body))
	wantState, wantRetryable, wantLast := "", false, ""
	switch action {
	case "FinishDone":
		wantState, wantRetryable, wantLast = "done", false, "done"
	case "FinishFailed":
		wantState, wantRetryable, wantLast = "failed", true, "failed"
	case "FinishUnknown":
		wantState, wantRetryable, wantLast = "unknown", false, "unknown"
	case "FinishUnknownRetryable":
		wantState, wantRetryable, wantLast = "unknown", true, "unknown_retryable"
	}
	if gotState != wantState || typedNothing != wantRetryable {
		r.t.Fatalf("%s: State=%q typedNothing=%v, want %q %v", action, gotState, typedNothing, wantState, wantRetryable)
	}
	result, err := json.Marshal(struct {
		Status int    `json:"status"`
		Body   []byte `json:"body"`
	}{Status: status, Body: []byte(body)})
	if err != nil {
		r.t.Fatalf("%s result marshal: %v", action, err)
	}
	r.syncClock()
	if err := r.ledger.FinishClientOp(context.Background(), "op1", gotState, result); err != nil {
		r.t.Fatalf("%s FinishClientOp: %v", action, err)
	}
	r.state.OpState = gotState
	r.state.Locked = gotState
	r.state.Retryable = typedNothing
	r.state.Recovered = "none"
	r.state.Age = "fresh"
	r.state.Last = wantLast
	r.record(action)
}

func (r *clientOpTraceRecorder) reopen() {
	r.t.Helper()
	if r.state.OpState != "failed" && r.state.OpState != "unknown" {
		r.t.Fatalf("ReopenOp: opState = %q", r.state.OpState)
	}
	op, err := r.ledger.ClientOp(context.Background(), "op1")
	if err != nil || op == nil || op.Kind != "message" || len(op.Result) == 0 {
		r.t.Fatalf("ReopenOp: ledger op = %+v, err=%v", op, err)
	}
	var res struct {
		Status int    `json:"status"`
		Body   []byte `json:"body"`
	}
	if err := json.Unmarshal(op.Result, &res); err != nil {
		r.t.Fatalf("ReopenOp decode result: %v", err)
	}
	if !clientop.MessageTypedNothing(res.Status, res.Body) || !r.state.Retryable || r.state.Reopened {
		r.t.Fatalf("ReopenOp: typedNothing=%v state=%+v", clientop.MessageTypedNothing(res.Status, res.Body), r.state)
	}
	r.syncClock()
	if !r.ledger.reopen() {
		r.t.Fatal("ReopenOp: ledger reopen refused")
	}
	r.state.OpState = "pending"
	r.state.Reopened = true
	r.state.Locked = "none"
	r.state.Retryable = false
	r.state.Recovered = "none"
	r.state.Age = "fresh"
	r.state.Last = "reopened"
	r.record("ReopenOp")
}

func (r *clientOpTraceRecorder) advanceAge() {
	r.t.Helper()
	if r.state.OpState == "none" || r.state.Age != "fresh" {
		r.t.Fatalf("AdvanceAge guard not met: %+v", r.state)
	}
	r.now = r.now.Add(clientop.PendingStaleAfter + time.Second)
	r.syncClock()
	if op := r.ledger.snapshot(); op != nil && op.State == "pending" && !clientop.IsStalePending(op, r.now) {
		r.t.Fatal("AdvanceAge: pending receipt is not stale after PendingStaleAfter")
	}
	r.state.Age = "stale"
	r.state.Last = "aged"
	r.record("AdvanceAge")
}

func (r *clientOpTraceRecorder) recoverOp() {
	r.t.Helper()
	if r.state.OpState != "pending" || r.state.Recovered != "none" {
		r.t.Fatalf("RecoverOp guard not met: %+v", r.state)
	}
	r.syncClock()
	if !r.ledger.recover() {
		r.t.Fatal("RecoverOp: ledger recover refused")
	}
	op := r.ledger.snapshot()
	if op == nil || op.State != "unknown" || op.RecoveredAt == nil || len(op.Result) != 0 {
		r.t.Fatalf("RecoverOp ledger op = %+v", op)
	}
	if !clientop.MayStillFinish(op, r.now) {
		r.t.Fatal("RecoverOp: MayStillFinish = false inside LateFinish grace")
	}
	if clientop.IsStaleRecovered(op, r.now) {
		r.t.Fatal("RecoverOp: IsStaleRecovered = true inside LateFinish grace")
	}
	r.state.OpState = "unknown"
	r.state.Recovered = "grace"
	r.state.Retryable = false
	r.state.Age = "fresh"
	r.state.Last = "recovered"
	r.record("RecoverOp")
}

func (r *clientOpTraceRecorder) graceElapsed() {
	r.t.Helper()
	if r.state.Recovered != "grace" {
		r.t.Fatalf("GraceElapsed guard not met: %+v", r.state)
	}
	r.now = r.now.Add(clientop.LateFinish + time.Second)
	r.syncClock()
	op := r.ledger.snapshot()
	if op == nil || op.RecoveredAt == nil {
		r.t.Fatalf("GraceElapsed: op = %+v", op)
	}
	if clientop.MayStillFinish(op, r.now) {
		r.t.Fatal("GraceElapsed: MayStillFinish still true past LateFinish")
	}
	r.state.Recovered = "expired"
	r.state.Last = "grace_over"
	r.record("GraceElapsed")
}

func (r *clientOpTraceRecorder) converge(stale bool) {
	r.t.Helper()
	r.syncClock()
	op := r.ledger.snapshot()
	if op == nil {
		r.t.Fatal("converge without a receipt")
	}
	eligible := clientop.IsStalePending(op, r.now) || clientop.IsStaleRecovered(op, r.now)
	if eligible != stale {
		r.t.Fatalf("converge eligible=%v, want %v (op=%+v now=%v)", eligible, stale, op, r.now)
	}
	before := *op
	beforeFinish := r.ledger.finishCalls
	got := clientop.Converge(context.Background(), r.ledger, op, r.now)
	if got == nil {
		r.t.Fatal("Converge returned nil")
	}
	if stale {
		if got.State != "unknown" || got.RecoveredAt != nil || len(got.Result) == 0 {
			r.t.Fatalf("ConvergeStale result = %+v", got)
		}
		var res struct {
			Status int    `json:"status"`
			Body   []byte `json:"body"`
		}
		if err := json.Unmarshal(got.Result, &res); err != nil {
			r.t.Fatalf("ConvergeStale decode result: %v", err)
		}
		var body struct {
			Code      string `json:"code"`
			Delivered string `json:"delivered"`
		}
		if res.Status != http.StatusGatewayTimeout || json.Unmarshal(res.Body, &body) != nil ||
			body.Code != clientop.TimeoutCode || body.Delivered != "unknown" {
			r.t.Fatalf("ConvergeStale timeout result = status %d body %s", res.Status, res.Body)
		}
		if clientop.MessageTypedNothing(res.Status, res.Body) {
			r.t.Fatal("ConvergeStale timeout result is classified typed-nothing")
		}
		if !clientop.IsTerminal(got, r.now) {
			r.t.Fatal("ConvergeStale result is not terminal")
		}
		persisted := r.ledger.snapshot()
		if persisted == nil || persisted.State != "unknown" || len(persisted.Result) == 0 {
			r.t.Fatalf("ConvergeStale did not persist: %+v", persisted)
		}
		r.state.OpState = "unknown"
		r.state.Converged = true
		r.state.Retryable = false
		r.state.Recovered = "none"
		if r.state.Locked == "none" {
			r.state.Locked = "unknown"
		}
		r.state.Age = "fresh"
		r.state.Last = "converged"
		r.record("ConvergeStale")
		return
	}
	if got.State != before.State || !bytes.Equal(got.Result, before.Result) ||
		(got.RecoveredAt == nil) != (before.RecoveredAt == nil) ||
		!got.UpdatedAt.Equal(before.UpdatedAt) || r.ledger.finishCalls != beforeFinish {
		r.t.Fatalf("ConvergeUntouched changed op: before=%+v after=%+v finishCalls=%d", before, *got, r.ledger.finishCalls)
	}
	r.state.Last = "untouched"
	r.record("ConvergeUntouched")
}

func (r *clientOpTraceRecorder) observeTerminal() {
	r.t.Helper()
	r.syncClock()
	op := r.ledger.snapshot()
	got := clientop.IsTerminal(op, r.now)
	want := traceTerminalNow(r.state.OpState, r.state.Age, r.state.Recovered)
	if got != want {
		r.t.Fatalf("IsTerminal(%+v, now) = %v, oracle %v", op, got, want)
	}
	if op != nil && !clientop.IsStalePending(op, r.now) && !clientop.IsStaleRecovered(op, r.now) {
		raw, err := json.Marshal(clientop.ReadView(context.Background(), r.ledger, op, i18n.Default, r.now))
		if err != nil {
			r.t.Fatalf("ReadView marshal: %v", err)
		}
		var view struct {
			Terminal bool `json:"terminal"`
		}
		if err := json.Unmarshal(raw, &view); err != nil || view.Terminal != got {
			r.t.Fatalf("ReadView terminal = %v, want %v (%s, err=%v)", view.Terminal, got, raw, err)
		}
	}
	r.state.Terminal = got
	r.state.Last = "observed"
	r.record("ObserveTerminal")
}

func (r *clientOpTraceRecorder) recordModel(action string) {
	r.t.Helper()
	if r.state.OpState != "done" || r.state.SendState != "delivered" {
		r.t.Fatalf("%s guard not met: %+v", action, r.state)
	}
	var raw json.RawMessage
	switch action {
	case "RecordRead":
		raw = json.RawMessage(`{"client_msg_id":"op1","state":"read","model_line":"claude"}`)
	case "RecordCancelled":
		raw = json.RawMessage(`{"client_msg_id":"op1","state":"cancelled"}`)
	case "RecordInvalid":
		raw = json.RawMessage(`{"client_msg_id":"op1","state":"read"}`)
	default:
		r.t.Fatalf("unknown model record action %q", action)
	}
	_, err := clientop.RecordModelInput(context.Background(), r.ledger, "m1", raw)
	if action == "RecordInvalid" {
		if err == nil {
			r.t.Fatal("RecordInvalid accepted an invalid report")
		}
		r.state.Last = "model_invalid"
		r.record(action)
		return
	}
	if err != nil {
		r.t.Fatalf("%s RecordModelInput: %v", action, err)
	}
	if action == "RecordRead" {
		r.state.ModelInput = "read"
	} else {
		r.state.ModelInput = "cancelled"
	}
	r.state.ModelProjected = "unconfirmed"
	r.state.ProjectedFresh = false
	r.state.Last = "model_recorded"
	r.record(action)
}

func (r *clientOpTraceRecorder) projectModel() {
	r.t.Helper()
	if r.state.OpState != "done" || r.state.SendState != "delivered" {
		r.t.Fatalf("ProjectModelInput guard not met: %+v", r.state)
	}
	op := r.ledger.snapshot()
	if op == nil || op.Kind != "message" {
		r.t.Fatalf("ProjectModelInput op = %+v", op)
	}
	raw, err := json.Marshal(clientop.WithModelInput(context.Background(), r.ledger, op, i18n.Default))
	if err != nil {
		r.t.Fatalf("WithModelInput marshal: %v", err)
	}
	var got struct {
		State            string                     `json:"state"`
		ModelInput       devicewire.ModelInputState `json:"model_input"`
		ModelInputNotice string                     `json:"model_input_notice"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		r.t.Fatalf("WithModelInput decode: %v", err)
	}
	want := "unconfirmed"
	switch r.state.ModelInput {
	case "read":
		want = "read"
	case "cancelled":
		want = "cancelled"
	}
	if string(got.ModelInput) != want || got.State != op.State || (got.ModelInputNotice != "") != (want == "unconfirmed") {
		r.t.Fatalf("WithModelInput = %s, want model_input=%q notice=%v state=%q", raw, want, want == "unconfirmed", op.State)
	}
	r.state.ModelProjected = want
	r.state.ProjectedFresh = true
	r.state.Last = "model_projected"
	r.record("ProjectModelInput")
}

func traceSendRow(t *testing.T, sends *clientoptest.SentMessages, id string) (machine, session, state string, found bool) {
	t.Helper()
	row := sends.QueryRow(context.Background(), "", id)
	err := row.Scan(&machine, &session, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", false
	}
	if err != nil {
		t.Fatalf("scan sent_messages %s: %v", id, err)
	}
	return machine, session, state, true
}

func (r *clientOpTraceRecorder) sendRead() {
	r.t.Helper()
	if r.state.OpState != "done" || r.state.SendState != "none" {
		r.t.Fatalf("SendRead guard not met: %+v", r.state)
	}
	state, err := clientop.SendReceipt(context.Background(), r.sends, "msg1", "box", "s1", false)
	if err != nil || state != "" {
		r.t.Fatalf("SendReceipt read = (%q, %v), want clear", state, err)
	}
	r.state.Last = "send_read_clear"
	r.record("SendRead")
}

func (r *clientOpTraceRecorder) sendClaim() {
	r.t.Helper()
	if r.state.OpState != "done" || r.state.SendState != "none" || r.state.Dispatches >= 2 {
		r.t.Fatalf("SendClaim guard not met: %+v", r.state)
	}
	state, err := clientop.SendReceipt(context.Background(), r.sends, "msg1", "box", "s1", true)
	if err != nil || state != "" {
		r.t.Fatalf("SendReceipt claim = (%q, %v), want new claim", state, err)
	}
	machine, session, rowState, found := traceSendRow(r.t, r.sends, "msg1")
	if !found || machine != "box" || session != "s1" || rowState != db.SendStateSending {
		r.t.Fatalf("SendClaim row = (%q, %q, %q, %v)", machine, session, rowState, found)
	}
	r.state.SendState = "sending"
	r.state.SendTarget = "t1"
	r.state.Dispatches = r.state.Dispatches + 1
	r.state.Last = "send_claimed"
	r.record("SendClaim")
}

func (r *clientOpTraceRecorder) sendDuplicate() {
	r.t.Helper()
	if r.state.OpState != "done" || r.state.SendState == "none" || r.state.SendTarget != "t1" {
		r.t.Fatalf("SendDuplicate guard not met: %+v", r.state)
	}
	state, err := clientop.SendReceipt(context.Background(), r.sends, "msg1", "box", "s1", true)
	if err != nil || state != r.state.SendState {
		r.t.Fatalf("SendReceipt duplicate = (%q, %v), want %q", state, err, r.state.SendState)
	}
	r.state.Last = "send_duplicate"
	r.record("SendDuplicate")
}

func (r *clientOpTraceRecorder) sendConflict() {
	r.t.Helper()
	if r.state.OpState != "done" || r.state.SendState == "none" || r.state.SendTarget != "t1" {
		r.t.Fatalf("SendConflict guard not met: %+v", r.state)
	}
	state, err := clientop.SendReceipt(context.Background(), r.sends, "msg1", "box", "s2", false)
	if !errors.Is(err, clientop.ErrSendTarget) || state != "" {
		r.t.Fatalf("SendReceipt conflict = (%q, %v), want ErrSendTarget", state, err)
	}
	r.state.Last = "send_target_conflict"
	r.record("SendConflict")
}

func (r *clientOpTraceRecorder) sendResult(action string) {
	r.t.Helper()
	if r.state.OpState != "done" || r.state.SendState != "sending" || r.state.ChannelClaim != "none" {
		r.t.Fatalf("%s guard not met: %+v", action, r.state)
	}
	var status int
	var body, settleState, wantState, wantLast string
	wantForget := false
	switch action {
	case "SendResultDelivered":
		status, body, settleState, wantState, wantLast = http.StatusOK, `{}`, "delivered", "delivered", "send_delivered"
	case "SendResultKept":
		status, body, settleState, wantState, wantLast = http.StatusAccepted, `{"delivered":"later"}`, "later", "kept", "send_kept"
	case "SendResultFailed":
		status, body, settleState, wantState, wantLast = http.StatusBadRequest, `{"error":"invalid"}`, "", "failed", "send_failed"
		wantForget = true
	case "SendResultUnknown":
		status, body, settleState, wantState, wantLast = http.StatusGatewayTimeout, `{"code":"timeout","error":"deadline exceeded"}`, "unknown", "unknown", "send_unknown"
	default:
		r.t.Fatalf("unknown send result action %q", action)
	}
	gotState, outBody, forget := clientop.ConvergeSendResult(status, []byte(body))
	if string(gotState) != wantState || forget != wantForget {
		r.t.Fatalf("%s ConvergeSendResult = (%q, forget=%v), want (%q, %v)", action, gotState, forget, wantState, wantForget)
	}
	var delivered struct {
		Delivered string `json:"delivered"`
	}
	if err := json.Unmarshal(outBody, &delivered); err != nil {
		r.t.Fatalf("%s result body decode: %v (%s)", action, err, outBody)
	}
	if action == "SendResultUnknown" && delivered.Delivered != "unknown" {
		r.t.Fatalf("SendResultUnknown body delivered = %q (%s)", delivered.Delivered, outBody)
	}
	if action == "SendResultFailed" && clientop.MessageTypedNothing(status, outBody) != true {
		r.t.Fatalf("SendResultFailed body must remain typed-nothing: %s", outBody)
	}
	if action == "SendResultUnknown" && clientop.MessageTypedNothing(status, outBody) {
		r.t.Fatalf("SendResultUnknown body must not be typed-nothing: %s", outBody)
	}
	if err := r.sends.SettleSend(context.Background(), "msg1", settleState); err != nil {
		r.t.Fatalf("%s SettleSend: %v", action, err)
	}
	machine, session, rowState, found := traceSendRow(r.t, r.sends, "msg1")
	if settleState == "" {
		if found {
			r.t.Fatalf("%s row still present: (%q,%q,%q)", action, machine, session, rowState)
		}
		r.state.SendState = "none"
		r.state.SendTarget = "none"
		r.state.Dispatches = 0
	} else {
		if !found || machine != "box" || session != "s1" || rowState != settleState {
			r.t.Fatalf("%s row = (%q,%q,%q,%v), want %q", action, machine, session, rowState, found, settleState)
		}
		r.state.SendState = settleState
	}
	r.state.Last = wantLast
	r.record(action)
}

func (r *clientOpTraceRecorder) channelBegin() {
	r.t.Helper()
	if r.state.OpState != "done" || r.state.SendState != "none" || r.state.ChannelClaim != "none" || r.state.Dispatches >= 2 {
		r.t.Fatalf("ChannelBegin guard not met: %+v", r.state)
	}
	settle, prior, err := clientop.BeginChannelSend(context.Background(), r.sends, "msg1", "box", "s1")
	if err != nil || settle == nil || len(prior) != 0 {
		r.t.Fatalf("BeginChannelSend = (settle=%v, prior=%s, err=%v), want winner", settle != nil, prior, err)
	}
	machine, session, rowState, found := traceSendRow(r.t, r.sends, "msg1")
	if !found || machine != "box" || session != "s1" || rowState != db.SendStateSending {
		r.t.Fatalf("ChannelBegin row = (%q,%q,%q,%v)", machine, session, rowState, found)
	}
	r.settle = settle
	r.state.SendTarget = "t1"
	r.state.SendState = "sending"
	r.state.ChannelClaim = "held"
	r.state.Dispatches = r.state.Dispatches + 1
	r.state.Last = "channel_claimed"
	r.record("ChannelBegin")
}

func (r *clientOpTraceRecorder) channelReplay() {
	r.t.Helper()
	if r.state.OpState != "done" || r.state.SendState != "delivered" {
		r.t.Fatalf("ChannelReplay guard not met: %+v", r.state)
	}
	settle, prior, err := clientop.BeginChannelSend(context.Background(), r.sends, "msg1", "box", "s1")
	if err != nil || settle != nil {
		r.t.Fatalf("BeginChannelSend replay = (settle=%v, err=%v), want sent_before", settle != nil, err)
	}
	var reply struct {
		SentBefore bool `json:"sent_before"`
	}
	if err := json.Unmarshal(prior, &reply); err != nil || !reply.SentBefore {
		r.t.Fatalf("BeginChannelSend replay prior = %s, want sent_before", prior)
	}
	r.state.Last = "channel_sent_before"
	r.record("ChannelReplay")
}

func (r *clientOpTraceRecorder) channelInDoubt() {
	r.t.Helper()
	if r.state.OpState != "done" || (r.state.SendState != "sending" && r.state.SendState != "unknown") {
		r.t.Fatalf("ChannelInDoubt guard not met: %+v", r.state)
	}
	settle, prior, err := clientop.BeginChannelSend(context.Background(), r.sends, "msg1", "box", "s1")
	if settle != nil || len(prior) != 0 {
		r.t.Fatalf("BeginChannelSend in-doubt = (settle=%v, prior=%s), want error", settle != nil, prior)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeChannelSendInDoubt {
		r.t.Fatalf("BeginChannelSend in-doubt err = %v, want %s", err, assistantwire.CodeChannelSendInDoubt)
	}
	var data struct {
		Delivered string `json:"delivered"`
	}
	if err := json.Unmarshal(re.Data, &data); err != nil || data.Delivered != "unknown" {
		r.t.Fatalf("BeginChannelSend in-doubt data = %s, want delivered unknown", re.Data)
	}
	r.state.Last = "channel_in_doubt"
	r.record("ChannelInDoubt")
}

func (r *clientOpTraceRecorder) channelConflict() {
	r.t.Helper()
	if r.state.OpState != "done" || r.state.SendState == "none" {
		r.t.Fatalf("ChannelConflict guard not met: %+v", r.state)
	}
	settle, prior, err := clientop.BeginChannelSend(context.Background(), r.sends, "msg1", "box", "s2")
	if settle != nil || len(prior) != 0 {
		r.t.Fatalf("BeginChannelSend conflict = (settle=%v, prior=%s), want error", settle != nil, prior)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "client_msg_id_reused" {
		r.t.Fatalf("BeginChannelSend conflict err = %v, want client_msg_id_reused", err)
	}
	r.state.Last = "channel_reused"
	r.record("ChannelConflict")
}

func (r *clientOpTraceRecorder) channelSettle(action string, settleErr error) {
	r.t.Helper()
	if r.state.OpState != "done" || r.state.ChannelClaim != "held" || r.state.SendState != "sending" {
		r.t.Fatalf("%s guard not met: %+v", action, r.state)
	}
	if r.settle == nil {
		r.t.Fatalf("%s: no channel settlement callback", action)
	}
	settle := r.settle
	r.settle = nil
	if err := settle(settleErr); err != nil {
		r.t.Fatalf("%s settle: %v", action, err)
	}
	machine, session, rowState, found := traceSendRow(r.t, r.sends, "msg1")
	r.state.ChannelClaim = "none"
	switch action {
	case "ChannelSettleDelivered":
		if !found || machine != "box" || session != "s1" || rowState != db.SendStateDelivered {
			r.t.Fatalf("%s row = (%q,%q,%q,%v)", action, machine, session, rowState, found)
		}
		r.state.SendState = "delivered"
		r.state.Last = "channel_settled_delivered"
	case "ChannelSettleUnknown":
		if !found || machine != "box" || session != "s1" || rowState != db.SendStateUnknown {
			r.t.Fatalf("%s row = (%q,%q,%q,%v)", action, machine, session, rowState, found)
		}
		r.state.SendState = "unknown"
		r.state.Last = "channel_settled_unknown"
	case "ChannelSettleReleased":
		if found {
			r.t.Fatalf("%s row still present: (%q,%q,%q)", action, machine, session, rowState)
		}
		r.state.SendState = "none"
		r.state.SendTarget = "none"
		r.state.Dispatches = 0
		r.state.Last = "channel_settled_released"
	default:
		r.t.Fatalf("unknown channel settle action %q", action)
	}
	r.record(action)
}

func (r *clientOpTraceRecorder) held(action string) {
	r.t.Helper()
	if r.state.OpState != "none" {
		r.t.Fatalf("%s guard not met: opState=%q", action, r.state.OpState)
	}
	reason := func([]byte) string { return "reason" }
	var err error
	offline, managerOffline := false, false
	var wantEvidence, wantOutcome, wantLast string
	wantOutcomeCode := ""
	wantDeadlineNone := false
	switch action {
	case "HeldOffline":
		err, offline = errors.New("offline"), true
		wantEvidence, wantOutcome, wantLast = "offline", "not_sent", "held_not_sent"
		wantOutcomeCode = devicewire.ReplayOutcomeNotSent
	case "HeldDeadlineRetryable":
		err = &rpc.Error{Code: devicewire.CodeDeadline, Message: "prep", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}
		wantEvidence, wantOutcome, wantLast = "deadline_none_retryable", "not_sent", "held_not_sent"
		wantOutcomeCode, wantDeadlineNone = devicewire.ReplayOutcomeNotSent, true
	case "HeldDeadlineRefused":
		err = &rpc.Error{Code: devicewire.CodeDeadline, Message: "canceled", Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
		wantEvidence, wantOutcome, wantLast = "deadline_none_terminal", "refused", "held_refused"
		wantOutcomeCode, wantDeadlineNone = devicewire.ReplayOutcomeRefused, true
	case "HeldBareDeadline":
		err = &rpc.Error{Code: devicewire.CodeDeadline, Message: "late"}
		wantEvidence, wantOutcome, wantLast = "bare_deadline", "unclear", "held_unclear"
		wantOutcomeCode = devicewire.ReplayOutcomeUnclear
	case "HeldOrdinaryRefusal":
		err = &rpc.Error{Code: "launcher_missing", Message: "missing", Data: json.RawMessage(`{"delivered":"none"}`)}
		wantEvidence, wantOutcome, wantLast = "ordinary_refusal", "refused", "held_refused"
		wantOutcomeCode = devicewire.ReplayOutcomeRefused
	case "HeldUnclearOther":
		err = nil
		wantEvidence, wantOutcome, wantLast = "unclear_other", "unclear", "held_unclear"
		wantOutcomeCode = devicewire.ReplayOutcomeUnclear
	default:
		r.t.Fatalf("unknown held action %q", action)
	}
	got := clientop.ClassifyHeldStartNodeErr(err, nil, offline, managerOffline, reason)
	if got.Outcome != wantOutcomeCode {
		r.t.Fatalf("%s outcome = %q, want %q", action, got.Outcome, wantOutcomeCode)
	}
	if clientop.DeadlineDeliveredNone(err) != wantDeadlineNone {
		r.t.Fatalf("%s DeadlineDeliveredNone = %v, want %v", action, clientop.DeadlineDeliveredNone(err), wantDeadlineNone)
	}
	r.state.HeldEvidence = wantEvidence
	r.state.HeldOutcome = wantOutcome
	r.state.Last = wantLast
	r.record(action)
}

var clientOpTraceRequiredActions = []string{
	"PrepareMessage", "PrepareClarify", "PrepareClarifyKept", "PrepareResolve", "PrepareReplay",
	"OwnedAcceptA", "OwnedAcceptB", "OwnedDeny",
	"ClaimOp", "ReplayOp", "ConflictOp",
	"FinishDone", "FinishFailed", "FinishUnknown", "FinishUnknownRetryable",
	"ReopenOp", "ClaimRetry",
	"AdvanceAge", "RecoverOp", "GraceElapsed", "ConvergeStale", "ConvergeUntouched", "ObserveTerminal",
	"RecordRead", "RecordCancelled", "RecordInvalid", "ProjectModelInput",
	"SendRead", "SendClaim", "SendDuplicate", "SendConflict",
	"SendResultDelivered", "SendResultKept", "SendResultFailed", "SendResultUnknown",
	"ChannelBegin", "ChannelReplay", "ChannelInDoubt", "ChannelConflict",
	"ChannelSettleDelivered", "ChannelSettleUnknown", "ChannelSettleReleased",
	"HeldOffline", "HeldDeadlineRetryable", "HeldDeadlineRefused", "HeldBareDeadline",
	"HeldOrdinaryRefusal", "HeldUnclearOther",
}

// TestClientOpReceiptTraceExport drives deterministic scenarios through the
// real clientop production code and records one JSONL checkpoint per call.
// Setting PERSONA_CLIENTOP_TRACE_DIR writes one <scenario>.jsonl per scenario;
// otherwise nothing is written.
func TestClientOpReceiptTraceExport(t *testing.T) {
	scenarios := []struct {
		name string
		run  func(t *testing.T) *clientOpTraceRecorder
	}{
		{
			name: "normal_op_done_and_model_input",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "normal_op_done_and_model_input")
				r.prepare("PrepareMessage")
				r.prepareReplay()
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.ownedClaim("ReplayOp")
				r.finish("FinishDone")
				r.converge(false)
				r.observeTerminal()
				r.sendRead()
				r.sendClaim()
				r.sendResult("SendResultDelivered")
				r.sendDuplicate()
				r.sendConflict()
				r.channelReplay()
				r.channelConflict()
				r.recordModel("RecordRead")
				r.projectModel()
				r.recordModel("RecordCancelled")
				r.projectModel()
				r.recordModel("RecordInvalid")
				r.projectModel()
				return r
			},
		},
		{
			name: "duplicate_replay_pending",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "duplicate_replay_pending")
				r.prepare("PrepareResolve")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.ownedClaim("ReplayOp")
				r.ownedResolve("OwnedAcceptB")
				r.ownedClaim("ConflictOp")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ReplayOp")
				r.observeTerminal()
				r.converge(false)
				return r
			},
		},
		{
			name: "ownership_conflict_and_deny",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "ownership_conflict_and_deny")
				r.prepare("PrepareMessage")
				r.ownedResolve("OwnedDeny")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.ownedResolve("OwnedAcceptB")
				r.ownedClaim("ConflictOp")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ReplayOp")
				r.observeTerminal()
				r.finish("FinishDone")
				r.observeTerminal()
				return r
			},
		},
		{
			name: "converge_stale_pending",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "converge_stale_pending")
				r.prepare("PrepareMessage")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.observeTerminal()
				r.converge(false)
				r.advanceAge()
				r.observeTerminal()
				r.converge(true)
				r.observeTerminal()
				r.converge(false)
				r.ownedClaim("ReplayOp")
				r.observeTerminal()
				return r
			},
		},
		{
			name: "recovered_unknown_grace_expired",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "recovered_unknown_grace_expired")
				r.prepare("PrepareMessage")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.advanceAge()
				r.recoverOp()
				r.observeTerminal()
				r.converge(false)
				r.graceElapsed()
				r.converge(false)
				r.observeTerminal()
				r.advanceAge()
				r.observeTerminal()
				r.converge(true)
				r.observeTerminal()
				return r
			},
		},
		{
			name: "deadline_held_start",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "deadline_held_start")
				r.held("HeldOffline")
				r.held("HeldDeadlineRetryable")
				r.held("HeldDeadlineRefused")
				r.held("HeldBareDeadline")
				r.held("HeldOrdinaryRefusal")
				r.held("HeldUnclearOther")
				r.observeTerminal()
				r.prepare("PrepareClarifyKept")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.finish("FinishDone")
				r.observeTerminal()
				return r
			},
		},
		{
			name: "error_unknown_retryable_reopen",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "error_unknown_retryable_reopen")
				r.prepare("PrepareMessage")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.finish("FinishUnknownRetryable")
				r.observeTerminal()
				r.reopen()
				r.observeTerminal()
				r.ownedClaim("ClaimRetry")
				r.finish("FinishDone")
				r.observeTerminal()
				return r
			},
		},
		{
			name: "error_failed_reopen_done",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "error_failed_reopen_done")
				r.prepare("PrepareClarify")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.finish("FinishFailed")
				r.observeTerminal()
				r.reopen()
				r.ownedClaim("ClaimRetry")
				r.finish("FinishDone")
				r.observeTerminal()
				return r
			},
		},
		{
			name: "error_unknown_delivered",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "error_unknown_delivered")
				r.prepare("PrepareMessage")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.finish("FinishUnknown")
				r.observeTerminal()
				r.converge(false)
				r.ownedClaim("ReplayOp")
				r.observeTerminal()
				return r
			},
		},
		{
			name: "channel_delivered",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "channel_delivered")
				r.prepare("PrepareMessage")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.finish("FinishDone")
				r.channelBegin()
				r.channelInDoubt()
				r.channelSettle("ChannelSettleDelivered", nil)
				r.channelReplay()
				r.channelConflict()
				r.observeTerminal()
				return r
			},
		},
		{
			name: "channel_unknown",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "channel_unknown")
				r.prepare("PrepareMessage")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.finish("FinishDone")
				r.channelBegin()
				r.channelSettle("ChannelSettleUnknown", context.DeadlineExceeded)
				r.channelInDoubt()
				r.channelConflict()
				r.observeTerminal()
				return r
			},
		},
		{
			name: "channel_released_and_send_results",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "channel_released_and_send_results")
				r.prepare("PrepareMessage")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.finish("FinishDone")
				r.channelBegin()
				r.channelSettle("ChannelSettleReleased", rpc.NotSent(context.DeadlineExceeded))
				r.sendRead()
				r.sendClaim()
				r.sendResult("SendResultFailed")
				r.sendRead()
				r.sendClaim()
				r.sendResult("SendResultUnknown")
				r.sendDuplicate()
				r.sendConflict()
				r.channelInDoubt()
				r.channelConflict()
				r.observeTerminal()
				return r
			},
		},
		{
			name: "send_kept",
			run: func(t *testing.T) *clientOpTraceRecorder {
				r := newClientOpTraceRecorder(t, "send_kept")
				r.prepare("PrepareMessage")
				r.ownedResolve("OwnedAcceptA")
				r.ownedClaim("ClaimOp")
				r.finish("FinishDone")
				r.sendClaim()
				r.sendResult("SendResultKept")
				r.sendDuplicate()
				r.sendConflict()
				r.channelConflict()
				r.observeTerminal()
				return r
			},
		},
	}

	seen := map[string]bool{}
	all := make([]*clientOpTraceRecorder, 0, len(scenarios))
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			r := scenario.run(t)
			if len(r.rows) < 2 {
				t.Fatalf("scenario %s recorded %d checkpoints, want at least 2", scenario.name, len(r.rows))
			}
			for action := range r.seenActions {
				seen[action] = true
			}
			all = append(all, r)
		})
	}
	for _, action := range clientOpTraceRequiredActions {
		if !seen[action] {
			t.Fatalf("trace scenarios never exercised modeled action %s", action)
		}
	}

	outDir := os.Getenv("PERSONA_CLIENTOP_TRACE_DIR")
	if outDir == "" {
		return
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("create trace output dir: %v", err)
	}
	for _, r := range all {
		var data []byte
		for _, row := range r.rows {
			line, err := json.Marshal(row)
			if err != nil {
				t.Fatalf("marshal trace row: %v", err)
			}
			data = append(data, line...)
			data = append(data, '\n')
		}
		path := filepath.Join(outDir, r.scenario+".jsonl")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write trace %s: %v", path, err)
		}
	}
}
