package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type toggleStatusConnector struct {
	mu      sync.Mutex
	status  connector.Status
	preview *proto.ApprovalMessagePreview
	applied atomic.Int32
}

func (*toggleStatusConnector) ID() string   { return "sample" }
func (*toggleStatusConnector) Name() string { return "Sample" }
func (*toggleStatusConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}}
}
func (c *toggleStatusConnector) Status(context.Context) connector.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}
func (c *toggleStatusConnector) setStatus(st connector.Status) {
	c.mu.Lock()
	c.status = st
	c.mu.Unlock()
}
func (*toggleStatusConnector) Actions() []proto.Tool { return []proto.Tool{{Name: "sample_post"}} }
func (c *toggleStatusConnector) Describe(context.Context, string, json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: "sample_post", Visible: "channel members", Preview: c.preview}, "Post sample update", nil
}
func (c *toggleStatusConnector) Do(context.Context, string, json.RawMessage) (string, error) {
	c.applied.Add(1)
	return "Posted.", nil
}

func capturePreparedDetach(h *Manager) (*int, *proto.Interaction, *approval.Operation) {
	calls, ix, op := 0, proto.Interaction{}, approval.Operation{}
	h.opts.AskPrepared = func(_ context.Context, got proto.Interaction, gotOp approval.Operation) (approval.Outcome, error) {
		calls, ix, op = calls+1, got, gotOp
		return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
	}
	return &calls, &ix, &op
}

func TestConnectorWritesUseWaitPreparedAndApplyOnce(t *testing.T) {
	for _, tc := range []struct {
		name, tool, args, wantResult string
		wantSentLedger               bool
	}{
		{"mail_send", mailwire.ToolSend, `{"account_id":"acc1","to":[{"email":"someone@example.com"}],"subject":"Weekly notes","text":"See details"}`, "Mail sent to someone@example.com.", true},
		{"mail_move", mailwire.ToolMove, mailMoveArgs, `{"mailbox":"Archive","uid":8,"uid_validity":3}`, false},
		{"connector_write", "sample_post", `{"channel":"general","text":"hello team"}`, "Posted.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, ledger := newTestManager(t), newSentLedgerStore()
			mailSend := &sendingMail{replyMail: *newReplyMail(t), id: "msg-1@example.com"}
			mailMove := &mockMailMove{Mail: mailSend}
			h.store, h.mail = ledger, mailSend
			if tc.tool == mailwire.ToolMove {
				h.mail = mailMove
			}
			sample := &toggleStatusConnector{status: connector.Status{State: connector.StateOK}}
			h.connectors = h.newConnectors(nil)
			h.registerConnectors()
			if err := h.addConnector(sample); err != nil {
				t.Fatal(err)
			}
			h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
				t.Fatal("blocking Ask was called instead of AskPrepared")
				return proto.Resolution{}, nil
			}
			preparedCalled, capturedIX, capturedOp := capturePreparedDetach(h)
			callCtx, cancelCall := context.WithCancel(context.Background())
			res := h.callConnector(callCtx, asker{machine: "box", session: "conv1"}, tc.tool, json.RawMessage(tc.args))
			cancelCall() // original turn ended cleanly after 75s detach
			if *preparedCalled != 1 || res.IsError || len(res.Content) == 0 || res.Content[0].Text != approval.WaitingText || capturedIX.ToolName != tc.tool || capturedIX.MachineID != "box" || capturedIX.SessionID != "conv1" {
				t.Fatalf("calls=%d res=%+v ix=%+v", *preparedCalled, res, *capturedIX)
			}
			if len(mailSend.sent) != 0 || mailMove.applied.Load() != 0 || sample.applied.Load() != 0 {
				t.Fatalf("write executed before approval: mail_send=%d mail_move=%d sample=%d", len(mailSend.sent), mailMove.applied.Load(), sample.applied.Load())
			}
			allow := true
			if text, err := capturedOp.Apply(context.Background(), proto.Resolution{Allow: &allow}); err != nil || text != tc.wantResult {
				t.Fatalf("late Apply = (%q, %v), want (%q, nil)", text, err, tc.wantResult)
			}
			if _, err := capturedOp.Apply(context.Background(), proto.Resolution{Allow: &allow}); !errors.Is(err, approval.ErrNotApplied) {
				t.Fatalf("duplicate Apply err = %v, want ErrNotApplied", err)
			}
			gotRuns := map[string]int{mailwire.ToolSend: len(mailSend.sent), mailwire.ToolMove: int(mailMove.applied.Load()), "sample_post": int(sample.applied.Load())}[tc.tool]
			if gotRuns != 1 {
				t.Fatalf("%s executions = %d, want 1", tc.tool, gotRuns)
			}
			rows := ledger.all()
			if !tc.wantSentLedger {
				if len(rows) != 0 {
					t.Fatalf("unexpected sent_as_user rows for %s: %+v", tc.tool, rows)
				}
				return
			}
			if len(rows) != 1 {
				t.Fatalf("sent_as_user rows = %d, want 1", len(rows))
			}
			if origin, through := objectOf(t, rows[0].Origin), objectOf(t, rows[0].LetThrough); origin["machine_id"] != "box" || origin["session_id"] != "conv1" || through["kind"] != "card" || through["interaction_id"] != capturedIX.ID {
				t.Fatalf("sent origin=%v through=%v", origin, through)
			}
		})
	}
}

func TestConnectorPreparedApplyRechecksGateStatusAndPrivacy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Manager, *toggleStatusConnector)
	}{
		{"connector disabled before late approval blocks execution", func(h *Manager, _ *toggleStatusConnector) { h.connectors.SetEnabled("sample", false) }},
		{"connector unavailable before late approval blocks execution", func(_ *Manager, s *toggleStatusConnector) {
			s.setStatus(connector.Status{State: connector.StateNotSignedIn, Error: "signed out"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, sample := newTestManager(t), &toggleStatusConnector{status: connector.Status{State: connector.StateOK}}
			h.connectors = h.newConnectors(nil)
			if err := h.addConnector(sample); err != nil {
				t.Fatal(err)
			}
			_, _, capturedOp := capturePreparedDetach(h)
			if res := h.callConnector(context.Background(), asker{machine: "box", session: "conv1"}, "sample_post", json.RawMessage(`{"text":"hello"}`)); res.IsError || res.Content[0].Text != approval.WaitingText {
				t.Fatalf("unexpected detached result: %+v", res)
			}
			tc.mutate(h, sample)
			allow := true
			if _, err := capturedOp.Apply(context.Background(), proto.Resolution{Allow: &allow}); !errors.Is(err, approval.ErrNotApplied) || sample.applied.Load() != 0 {
				t.Fatalf("Apply err=%v applied=%d, want ErrNotApplied and 0", err, sample.applied.Load())
			}
		})
	}

	t.Run("privacy-flagged card refuses remembered approval", func(t *testing.T) {
		h, gh := chatRuleManager(t, []connector.Rule{{Connector: "github", Action: "github_comment", Decision: connector.Allow}}, &memRuleStore{})
		h.opts.Assistant = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method != assistantwire.MethodOutboundPrivacy {
				t.Fatalf("unexpected assistant call %q", method)
			}
			return json.Marshal(assistantwire.OutboundPrivacyResult{Clear: false})
		}
		_, capturedIX, capturedOp := capturePreparedDetach(h)
		if res := h.callConnector(context.Background(), asker{machine: "box", session: "conv1"}, "github_comment", json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"personal info"}`)); res.IsError || res.Content[0].Text != approval.WaitingText || !capturedIX.Private || !capturedIX.OutwardWrite || capturedIX.DecisionClass != proto.DecisionOutward {
			t.Fatalf("unexpected privacy result=%+v flags=%+v", res, *capturedIX)
		}
		allow := true
		if _, err := capturedOp.Apply(context.Background(), proto.Resolution{Allow: &allow, Remembered: true}); !errors.Is(err, approval.ErrNotApplied) || gh.done() != 0 {
			t.Fatalf("remembered approval on privacy card err=%v done=%d", err, gh.done())
		}
	})
}

func TestConnectorPreparedClubFollowUpGrantedOnLateApproval(t *testing.T) {
	ctx, st := context.Background(), &memRuleStore{}
	h, _ := chatRuleManager(t, nil, st)
	if err := h.addConnector(&chatClub{}); err != nil {
		t.Fatal(err)
	}
	_, capturedIX, capturedOp := capturePreparedDetach(h)
	res := h.callConnector(ctx, asker{machine: "box", session: "conv1"}, "club_agent_send", json.RawMessage(`{"session_key":"agent:cue:acc_1:sess_1","text":"first turn"}`))
	if res.IsError || res.Content[0].Text != approval.WaitingText || capturedIX.AlwaysLabel == "" || capturedIX.AlwaysHonored == nil || !*capturedIX.AlwaysHonored {
		t.Fatalf("detached club_agent_send = %+v, ix = %+v", res, *capturedIX)
	}
	allow := true
	if text, err := capturedOp.Apply(ctx, proto.Resolution{Allow: &allow, Always: true}); err != nil || text != "done" {
		t.Fatalf("late club_agent_send Apply = %q, %v", text, err)
	}
	if rules, err := h.chatRules(ctx); err != nil || len(rules) != 1 || rules[0].ID() != "club:session:agent:cue:acc_1:sess_1" {
		t.Fatalf("club follow-up rule not granted on late Always approval: %+v, %v", rules, err)
	}
}

type rulebookPolicyConnector struct{ *toggleStatusConnector }

func (*rulebookPolicyConnector) ID() string   { return "samplebook" }
func (*rulebookPolicyConnector) Name() string { return "Sample Book" }
func (*rulebookPolicyConnector) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities:  []connector.Capability{connector.CapStatus, connector.CapActions},
		WritePolicies: []connector.WritePolicy{{Action: "samplebook_rule_import", Reversible: true, ResourceArg: "rulebook", Ledger: connectorwire.LedgerRulebook}},
	}
}
func (*rulebookPolicyConnector) ExtensionIdentity() (connector.ExtensionIdentity, bool) {
	return connector.ExtensionIdentity{Extension: "sample-rulebook-ext", Version: "1.0.0", Source: "installed"}, true
}
func (*rulebookPolicyConnector) Actions() []proto.Tool {
	return []proto.Tool{{Name: "samplebook_rule_import"}}
}

func newRulebookPolicyManager(t *testing.T, preview *proto.ApprovalMessagePreview) (*Manager, *rulebookPolicyConnector) {
	t.Helper()
	h := newTestManager(t)
	h.store, h.connectors = newSentLedgerStore(), h.newConnectors(nil)
	conn := &rulebookPolicyConnector{&toggleStatusConnector{status: connector.Status{State: connector.StateOK}, preview: preview}}
	if err := h.addConnector(conn); err != nil {
		t.Fatal(err)
	}
	return h, conn
}

func TestConnectorLedgerFallbackCardRequiresOwnerConfirmationInAutonomousMode(t *testing.T) {
	fullPreview := &proto.ApprovalMessagePreview{Channel: "samplebook_rule_import", Operation: "import", TargetID: "shared-rules", Body: "Import 3 rules"}
	caller := autonomy.EvaluateCallerTrust(autonomy.NewCallerContext("autonomous", "box", "priv-1").WithOwnerConversation(true))
	args := json.RawMessage(`{"rulebook":"shared-rules","items":[{"slug":"r1","text":"rule one"}]}`)
	for _, tc := range []struct {
		name    string
		preview *proto.ApprovalMessagePreview
	}{{"without_preview", nil}, {"with_preview", fullPreview}} {
		t.Run(tc.name, func(t *testing.T) {
			h, conn := newRulebookPolicyManager(t, tc.preview)
			kbExtensionSpec(t, h, "sample-rulebook-ext", extension.Permissions{Hub: []string{extension.ScopeAssistantEntriesWrite}})
			h.opts.Assistant = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == assistantwire.MethodRulebookWriterCheck {
					var p assistantwire.RulebookWriterCheckParams
					_ = json.Unmarshal(raw, &p)
					return json.Marshal(assistantwire.RulebookWriterCheckResult{Allowed: p.Conversation == "main-1"})
				}
				return json.Marshal(assistantwire.OutboundPrivacyResult{Clear: true})
			}
			asked, capturedIX, capturedOp := capturePreparedDetach(h)
			ownerCtx := connector.WithOwnerCaller(context.Background())
			res := h.callConnector(ownerCtx, asker{machine: "box", session: "priv-1"}, "samplebook_rule_import", args)
			if res.IsError || res.Content[0].Text != approval.WaitingText || *asked != 1 || conn.applied.Load() != 0 || !capturedOp.OwnerOnly {
				t.Fatalf("priv-1 res=%+v asked=%d applied=%d ownerOnly=%v", res, *asked, conn.applied.Load(), capturedOp.OwnerOnly)
			}
			if gate := autonomy.EvaluatePreparedCard(caller, *capturedIX, func() bool { return false }, nil, *capturedOp); gate.Allowed() || capturedOp.Durable == nil {
				t.Fatalf("gate=%+v durable=%v, want denied with durable", gate, capturedOp.Durable)
			}
			if _, err := h.ExecuteDurableApproval(t.Context(), *capturedOp.Durable, testAutoRes); !errors.Is(err, approval.ErrNotApplied) || conn.applied.Load() != 0 {
				t.Fatalf("durable autonomous replay must fail closed: err=%v applied=%d", err, conn.applied.Load())
			}
			if mainRes := h.callConnector(ownerCtx, asker{machine: "box", session: "main-1"}, "samplebook_rule_import", args); mainRes.IsError || *asked != 1 || conn.applied.Load() != 1 {
				t.Fatalf("main-1 res=%+v asked=%d applied=%d, want cardless apply", mainRes, *asked, conn.applied.Load())
			}
		})
	}
}

func TestConnectorWaitPreparedErrorsDoNotReportUnansweredCard(t *testing.T) {
	args := json.RawMessage(`{"rulebook":"shared-rules","items":[{"slug":"r1","text":"rule one"}]}`)
	for _, tc := range []struct {
		name, wantKind, wantSub, forbidSub string
		setup                              func(context.CancelFunc, *Manager)
	}{
		{"err_not_applied", "", "owner confirmation is required", "Nobody answered", func(_ context.CancelFunc, h *Manager) {
			h.opts.AskPrepared = func(context.Context, proto.Interaction, approval.Operation) (approval.Outcome, error) {
				return approval.Outcome{}, errors.Join(approval.ErrNotApplied, errors.New("owner confirmation is required"))
			}
		}},
		{"assistant_offline", proto.ToolErrorUnavailable, "No confirmation card was shown.", "Nobody answered", func(_ context.CancelFunc, h *Manager) {
			h.opts.AskPrepared, h.opts.Ask = nil, nil
		}},
		{"legitimate_unanswered", proto.ToolErrorUnanswered, "Nobody answered", "", func(_ context.CancelFunc, h *Manager) {
			h.opts.AskPrepared = func(_ context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
				return approval.Outcome{Text: op.Unanswered}, nil
			}
		}},
		{"legitimate_declined", proto.ToolErrorDeclined, "The user declined", "", func(_ context.CancelFunc, h *Manager) {
			h.opts.AskPrepared = func(_ context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
				return approval.Outcome{Text: op.Denied}, nil
			}
		}},
		{"caller_canceled", proto.ToolErrorUnanswered, "withdrawn", "", func(cancel context.CancelFunc, h *Manager) {
			h.opts.AskPrepared = func(context.Context, proto.Interaction, approval.Operation) (approval.Outcome, error) {
				cancel()
				return approval.Outcome{}, context.Canceled
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, conn := newRulebookPolicyManager(t, nil)
			ctx, cancel := context.WithCancel(connector.WithOwnerCaller(t.Context()))
			defer cancel()
			tc.setup(cancel, h)
			res := h.callConnector(ctx, asker{machine: "box", session: "priv-1"}, "samplebook_rule_import", args)
			if !res.IsError || conn.applied.Load() != 0 || res.ErrorKind != tc.wantKind || (tc.wantSub != "" && !strings.Contains(res.Content[0].Text, tc.wantSub)) || (tc.forbidSub != "" && strings.Contains(res.Content[0].Text, tc.forbidSub)) {
				t.Fatalf("%s: got %+v (applied=%d)", tc.name, res, conn.applied.Load())
			}
		})
	}
}
