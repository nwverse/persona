package convswitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// fakeHost is the component's Host in its tests: the platform's fake, and no conversation, logical switch, model or
// fleet behind it. A test that needs one of those answers gives this struct the field that says it.
type fakeHost struct {
	*platformtest.FakeBase
}

var errNoFake = errors.New("convswitch test: not faked")

func (fakeHost) AccessibleConversationOnMachine(context.Context, string, string, string) (proto.Session, error) {
	return proto.Session{}, errNoFake
}

func (fakeHost) DirectionMachine(context.Context, string) string { return "" }

func (fakeHost) LimitFallbackStatus(context.Context, ConversationSwitchItem, proto.Session, ConversationSwitchFallback) (bool, bool) {
	return false, false
}

func (fakeHost) KnownSpace(context.Context, string) (string, error) { return "", nil }

func (fakeHost) MachineID(context.Context) string { return "" }

type fakeObserver struct {
	blocked  bool
	needsYou bool
}

func (o fakeObserver) ConversationSwitchBlocked(string, string, proto.Session, bool) (bool, bool) {
	return o.blocked, o.needsYou
}

func (fakeObserver) LogicalChanged() {}

type fakeRotation struct{}

func (fakeRotation) Valid(context.Context, ConversationSwitchState, ConversationSwitchItem, ConversationSwitchAutoFresh) bool {
	return true
}

func (fakeRotation) Committed(ConversationSwitchBatch) {}

func testOpts(switches ConversationSwitch, extra ...Option) []Option {
	opts := []Option{
		WithAutoFresh(func() RotationPolicy { return fakeRotation{} }),
		WithModels(func() SwitchModels { return chatModels{} }),
		WithExecutionObserver(func() ExecutionObserver { return fakeObserver{} }),
	}
	if switches != nil {
		opts = append(opts, WithConversationSwitch(func() ConversationSwitch { return switches }))
	}
	return append(opts, extra...)
}

type chatModels struct{ SwitchModels }

func (chatModels) ExecDecl(context.Context) models.ExecDecl { return models.ExecDecl{} }

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"); its routes are
// the batch's start and its status.
func TestNewTakesNoService(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	want := []string{"POST /api/v1/assistant/conversation-switches", "GET /api/v1/assistant/conversation-switches/{batch}"}
	if got := base.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
}

type accessibleHost struct {
	fakeHost
	session proto.Session
}

func (h accessibleHost) AccessibleConversationOnMachine(context.Context, string, string, string) (proto.Session, error) {
	return h.session, nil
}

func (h accessibleHost) LimitFallbackStatus(context.Context, ConversationSwitchItem, proto.Session, ConversationSwitchFallback) (bool, bool) {
	return true, false
}

type visitorInspectSwitch struct {
	ConversationSwitch
	visitor bool
	applied bool
}

func (s *visitorInspectSwitch) Inspect(_ context.Context, k OperationKey, row proto.Session) (SwitchSnapshot, error) {
	snap, err := NewSnapshot(k.ref, row, nil, models.ConversationExecution{Machine: k.ref.MachineID, Launcher: "claude"}, time.Time{})
	if err != nil {
		return SwitchSnapshot{}, err
	}
	return snap.WithVisitor(s.visitor), nil
}

func (s *visitorInspectSwitch) Observe(context.Context, OperationKey) (Receipt, error) {
	return Receipt{}, nil
}

func (s *visitorInspectSwitch) Apply(_ context.Context, q ConditionalSwitch) (Receipt, error) {
	s.applied = true
	return q.Operation().Accepted(proto.SwitchHandoff), nil
}

type failingOutboundGate struct {
	called bool
}

func (g *failingOutboundGate) Confirm(context.Context, string, string, string, string, string, json.RawMessage) (bool, string, error) {
	g.called = true
	return false, "declined", nil
}

type recordingObserver struct {
	blockedCalls int
	changedCalls int
	blocked      bool
	needsYou     bool
}

func (o *recordingObserver) ConversationSwitchBlocked(string, string, proto.Session, bool) (bool, bool) {
	o.blockedCalls++
	return o.blocked, o.needsYou
}

func (o *recordingObserver) LogicalChanged() { o.changedCalls++ }

type recordingHistory struct {
	wakes int
}

func (h *recordingHistory) Wake() { h.wakes++ }

// TestNilCollaboratorsFailClosed verifies that omitting any construction-time collaborator (or returning nil from its
// getter) fails closed without panicking, never permits outbound/switch/fallback actions, and reports unavailable/refusal.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	row := proto.Session{SessionID: "chat-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle}
	extLauncher := proto.ExternalLauncherPrefix + strings.Repeat("a", 32)
	resolveOK := func(context.Context, string, string) (proto.Session, error) { return row, nil }

	for _, mode := range []string{"omitted", "nil-getter"} {
		t.Run(mode, func(t *testing.T) {
			makeComp := func(t *testing.T, extra ...Option) (*Component, *platformtest.FakeBase) {
				t.Helper()
				base := platformtest.NewBase(t)
				base.SetSessions("server", row)
				var opts []Option
				if mode == "nil-getter" {
					opts = append(opts, WithCollaborators(
						func() RotationPolicy { return nil },
						func() SwitchModels { return nil },
						func() ConversationSwitch { return nil },
						func() OutboundConfirmer { return nil },
						func() ExecutionObserver { return nil },
						func() HistoryWaker { return nil },
						nil,
					))
				}
				opts = append(opts, extra...)
				return New(accessibleHost{fakeHost: fakeHost{base}, session: row}, opts...), base
			}

			// 1. ConfirmOutbound nil fails closed (returns error, never allows).
			t.Run("ConfirmOutbound", func(t *testing.T) {
				sw := &visitorInspectSwitch{}
				c, _ := makeComp(t,
					WithConversationSwitch(func() ConversationSwitch { return sw }),
					WithModels(func() SwitchModels { return chatModels{} }),
					WithExecutionObserver(func() ExecutionObserver { return fakeObserver{} }),
				)
				allowed, outcome, err := c.confirmOutbound(ctx, "server", "caller", "conversations_switch", "", "summary", nil)
				if allowed || outcome != "" || !errors.Is(err, errOutboundGateUnavailable) {
					t.Fatalf("confirmOutbound = (%v, %q, %v), want (false, '', errOutboundGateUnavailable)", allowed, outcome, err)
				}
				raw := json.RawMessage(`{"machine_id":"server","conversation_ids":["chat-1"],"launcher":"` + extLauncher + `"}`)
				out, err := c.Tool(ctx, "server", "caller", raw)
				if !errors.Is(err, errOutboundGateUnavailable) || out != "" || sw.applied {
					t.Fatalf("Tool without ConfirmOutbound = (%q, %v, applied=%v), want errOutboundGateUnavailable and no apply", out, err, sw.applied)
				}
			})

			// 2. ConversationSwitch nil fails closed with unavailable logical refusal across Plan, PlanItem, ChatSwitch, Advance, and HTTP routes.
			t.Run("ConversationSwitch", func(t *testing.T) {
				c, base := makeComp(t)
				if _, err := c.Plan(ctx, ConversationSwitchState{}, ConversationsSwitchArgs{
					Machine: "server", ConversationIDs: []string{"chat-1"}, Launcher: extLauncher,
				}, resolveOK); !conversationhistory.IsLogicalRefusal(err, "unavailable") {
					t.Fatalf("Plan err = %v, want unavailable refusal", err)
				}
				gotItem := c.PlanItem(ctx, ConversationSwitchState{}, nil, "server", "chat-1", models.ConversationExecution{}, false, nil, resolveOK)
				if gotItem.Outcome != Refused || gotItem.Reason == "" {
					t.Fatalf("PlanItem = %+v, want refused", gotItem)
				}
				chatRes, err := c.ChatSwitch(ctx, assistantwire.ChatModelSwitchReq{
					Target:    assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "server", SessionID: "chat-1"},
					MessageID: "m1",
					Reset:     true,
				})
				if err != nil || chatRes.Outcome != assistantwire.ChatRefused || chatRes.ReasonKey != "assistant-feishu_cards.model_unavailable" {
					t.Fatalf("ChatSwitch = (%+v, %v), want model_unavailable refusal", chatRes, err)
				}
				var state ConversationSwitchState
				submit(t, c, &state, queuedBatch("b1", "chat-1"))
				if err := c.Advance(ctx, &state); err != nil {
					t.Fatalf("Advance with nil ConversationSwitch = %v, want nil", err)
				}
				if c.RunSwitchItem(ctx, &state, &state.Batches[0], &state.Batches[0].Items[0]) {
					t.Fatal("RunSwitchItem with nil ConversationSwitch returned true, want false")
				}
				c.LogicalRoutes()
				mux := http.NewServeMux()
				for _, pattern := range base.Patterns() {
					mux.HandleFunc(pattern, base.Route(pattern))
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/chat-1/switch",
					bytes.NewBufferString(`{"source_machine_id":"server","operation_id":"op-1","expected_epoch":1,"machine_id":"server","launcher":"codex"}`)))
				if rec.Code == http.StatusOK {
					t.Fatalf("POST /switch status = %d, want error", rec.Code)
				}
				rec = httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/chat-1/switch/op-1?machine_id=server", nil))
				if rec.Code == http.StatusOK {
					t.Fatalf("GET /switch/op-1 status = %d, want error", rec.Code)
				}
			})

			// 3. Models nil fails closed on Plan spec projection, visitor check, restore check, ChatSwitch target, fallback, and Apply.
			t.Run("Models", func(t *testing.T) {
				sw := &visitorInspectSwitch{visitor: true}
				c, _ := makeComp(t,
					WithConversationSwitch(func() ConversationSwitch { return sw }),
					WithExecutionObserver(func() ExecutionObserver { return fakeObserver{} }),
				)
				if _, err := c.Plan(ctx, ConversationSwitchState{}, ConversationsSwitchArgs{
					Machine: "server", ConversationIDs: []string{"chat-1"}, Launcher: "claude",
				}, resolveOK); !errors.Is(err, errConversationSwitchInvalid) {
					t.Fatalf("Plan non-external launcher without Models = %v, want errConversationSwitchInvalid", err)
				}
				// Visitor check fails closed when Models is nil.
				planned := c.PlanItem(ctx, ConversationSwitchState{}, nil, "server", "chat-1",
					models.ConversationExecution{Machine: "server", Launcher: "claude"}, false, nil, resolveOK)
				if planned.Outcome != Refused || planned.Code != ReasonVisitorSession {
					t.Fatalf("visitor PlanItem without Models = %+v, want visitor refusal", planned)
				}
				// SameExecutionNow fails closed (false) on restore requirement.
				reqExec := models.ConversationExecution{Machine: "server", Launcher: "claude"}
				sw.visitor = false
				planned = c.PlanItem(ctx, ConversationSwitchState{}, nil, "server", "chat-1", reqExec, false, &reqExec, resolveOK)
				if planned.Outcome != Refused {
					t.Fatalf("restore PlanItem without Models = %+v, want Refused", planned)
				}
				// ChatSwitch non-reset fails closed with model_unavailable.
				chatRes, err := c.ChatSwitch(ctx, assistantwire.ChatModelSwitchReq{
					Target:    assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "server", SessionID: "chat-1"},
					MessageID: "m-models-nil",
					Patch:     assistantwire.ChatModelPatch{Model: "sonnet"},
				})
				if err != nil || chatRes.Outcome != assistantwire.ChatRefused || chatRes.ReasonKey != "assistant-feishu_cards.model_unavailable" {
					t.Fatalf("ChatSwitch without Models = (%+v, %v), want model_unavailable", chatRes, err)
				}
				// LimitFallbackStillAllowed fails closed (allowed=false, known=true) and refuses the item.
				allowed, known := c.limitFallbackStillAllowed(ctx, reqExec, reqExec, row)
				if allowed || !known {
					t.Fatalf("limitFallbackStillAllowed without Models = (%v, %v), want (false, true)", allowed, known)
				}
				// Apply path refuses when Models is nil instead of panicking.
				batch := ConversationSwitchBatch{
					ID: "b-models-nil",
					Items: []ConversationSwitchItem{{
						Machine: "server", ConversationID: "chat-1", OperationID: "op-models-nil", ExpectedEpoch: 1, Outcome: Queued,
					}},
				}
				state := ConversationSwitchState{Batches: []ConversationSwitchBatch{batch}}
				if !c.RunSwitchItem(ctx, &state, &state.Batches[0], &state.Batches[0].Items[0]) {
					t.Fatal("RunSwitchItem without Models did not transition item to Refused")
				}
				if got := state.Batches[0].Items[0]; got.Outcome != Refused || sw.applied {
					t.Fatalf("RunSwitchItem without Models = %+v (applied=%v), want Refused without Apply", got, sw.applied)
				}
				// Automatic restore fallback ownership fails closed when Models is nil.
				snap, _ := sw.Inspect(ctx, batch.Items[0].operation(), row)
				if snap.ownsFallback(ctx, nil, &state, "fwd") {
					t.Fatal("ownsFallback with nil Models returned true, want false")
				}
			})

			// 4. AutoFresh nil fails closed (Valid returns false, Committed is a safe no-op).
			t.Run("AutoFresh", func(t *testing.T) {
				sw := &visitorInspectSwitch{}
				c, _ := makeComp(t,
					WithConversationSwitch(func() ConversationSwitch { return sw }),
					WithModels(func() SwitchModels { return chatModels{} }),
					WithExecutionObserver(func() ExecutionObserver { return fakeObserver{} }),
				)
				if c.autoFreshValid(ctx, ConversationSwitchState{}, ConversationSwitchItem{}, ConversationSwitchAutoFresh{}) {
					t.Fatal("autoFreshValid without AutoFresh returned true, want false")
				}
				c.autoFreshCommitted(ConversationSwitchBatch{ID: "rot"})
				batch := ConversationSwitchBatch{
					ID:        "b-af-nil",
					AutoFresh: &ConversationSwitchAutoFresh{},
					Items: []ConversationSwitchItem{{
						Machine: "server", ConversationID: "chat-1", OperationID: "op-af-nil", ExpectedEpoch: 1, FreshSegment: true, Outcome: Ready,
					}},
				}
				state := ConversationSwitchState{Batches: []ConversationSwitchBatch{batch}}
				if !c.RunSwitchItem(ctx, &state, &state.Batches[0], &state.Batches[0].Items[0]) {
					t.Fatal("RunSwitchItem for AutoFresh without AutoFresh collaborator did not refuse")
				}
				if got := state.Batches[0].Items[0]; got.Outcome != Refused || sw.applied {
					t.Fatalf("AutoFresh item without collaborator = %+v (applied=%v), want Refused without Apply", got, sw.applied)
				}
			})

			// 5. ExecutionObserver nil fails closed (blocked=true, needsYou=false); notifications and PendingBatchCleared are nil-safe.
			t.Run("ExecutionObserverAndNotifiers", func(t *testing.T) {
				c, _ := makeComp(t)
				blocked, needsYou := c.switchBlocked("server", "chat-1", row, true)
				if !blocked || needsYou {
					t.Fatalf("switchBlocked without observer = (%v, %v), want (true, false)", blocked, needsYou)
				}
				item := ConversationSwitchItem{Machine: "server", ConversationID: "chat-1", FreshSegment: true}
				if got, reason := c.readiness(&item, row); got != Refused || reason != ReasonBlocked {
					t.Fatalf("fresh readiness without observer = (%q, %q), want (refused, %q)", got, reason, ReasonBlocked)
				}
				item.FreshSegment = false
				if got, _ := c.readiness(&item, row); got != Queued {
					t.Fatalf("non-fresh readiness without observer = %q, want queued", got)
				}
				c.logicalChanged()
				c.historyWake()
				c.notifyPendingCleared(ctx, []string{"chat-1"})
			})
		})
	}
}

func TestWiredCollaboratorsAndDirectHelpers(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	row := proto.Session{SessionID: "chat-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle}
	base.SetSessions("server", row)
	base.SetDevices(assistantwire.Device{ID: "server", Reachable: false})

	obs := &recordingObserver{}
	hist := &recordingHistory{}
	gate := &failingOutboundGate{}
	var cleared []string
	sw := &chatSwitches{}
	c := New(accessibleHost{fakeHost: fakeHost{base}, session: row},
		WithCollaborators(
			func() RotationPolicy { return fakeRotation{} },
			func() SwitchModels { return chatModels{} },
			func() ConversationSwitch { return sw },
			func() OutboundConfirmer { return gate },
			func() ExecutionObserver { return obs },
			func() HistoryWaker { return hist },
			func(_ context.Context, id string) { cleared = append(cleared, id) },
		),
	)

	// Wired ChatSwitch invokes LogicalChanged and HistoryWake on collaborators.
	res, err := c.ChatSwitch(ctx, assistantwire.ChatModelSwitchReq{
		Target:    assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "server", SessionID: "chat-1"},
		MessageID: "wired-reset",
		Reset:     true,
	})
	if err != nil || res.Outcome != assistantwire.ChatSwitched {
		t.Fatalf("ChatSwitch = (%+v, %v), want switched", res, err)
	}
	if obs.blockedCalls == 0 || obs.changedCalls != 1 || hist.wakes != 1 {
		t.Fatalf("collaborator calls: blocked=%d changed=%d wakes=%d", obs.blockedCalls, obs.changedCalls, hist.wakes)
	}

	// Settling the explicit chat switch invoked PendingBatchCleared automatically without a Host type assertion.
	if !slices.Equal(cleared, []string{"chat-1"}) {
		t.Fatalf("cleared = %v, want [chat-1]", cleared)
	}

	// Wired ConfirmOutbound invokes the gate and respects decline.
	extLauncher := proto.ExternalLauncherPrefix + strings.Repeat("b", 32)
	out, err := c.Tool(ctx, "server", "caller", json.RawMessage(`{"machine_id":"server","conversation_ids":["chat-1"],"launcher":"`+extLauncher+`"}`))
	if err != nil || !gate.called || !strings.Contains(out, "declined") {
		t.Fatalf("Tool with declining gate = (%q, %v, called=%v)", out, err, gate.called)
	}

	// Direct linkDown helper covers raw sentinels, bus RPC error codes, and DeliveredUnknown exclusion.
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"offline sentinel", apierr.ErrOffline, true},
		{"closed sentinel", rpc.ErrClosed, true},
		{"bus offline rpc", &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "offline"}, true},
		{"bus node closed rpc", &rpc.Error{Code: assistantwire.CodeNodeClosed, Message: "closed"}, true},
		{"bus no device rpc", &rpc.Error{Code: assistantwire.CodeNoDevice, Message: "missing"}, false},
		{"delivered unknown excluded", &rpc.Error{Code: assistantwire.CodeNodeClosed, Message: "closed", Data: json.RawMessage(`{"delivered":"unknown"}`)}, false},
		{"unrelated error", errors.New("boom"), false},
	} {
		if got := linkDown(tc.err); got != tc.want {
			t.Errorf("linkDown(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Direct Host.Device check keeps an automatic restore waiting when a registered node is unreachable.
	base.SetSessions("server") // drop cached session while node is registered & unreachable
	restoreBatch := ConversationSwitchBatch{
		ID: "b-restore", RestoreOf: "fwd", FirstTurn: true,
		Items: []ConversationSwitchItem{{Machine: "server", ConversationID: "chat-1", OperationID: "op-restore", ExpectedEpoch: 1, Outcome: Queued}},
	}
	state := ConversationSwitchState{Batches: []ConversationSwitchBatch{restoreBatch}}
	if c.RunSwitchItem(ctx, &state, &state.Batches[0], &state.Batches[0].Items[0]) {
		t.Fatalf("automatic restore on unreachable registered node should wait (return false), got %+v", state.Batches[0].Items[0])
	}
	if state.Batches[0].Items[0].Outcome != Queued {
		t.Fatalf("outcome = %q, want queued", state.Batches[0].Items[0].Outcome)
	}
}
