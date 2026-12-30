package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWaitInteractionAutonomousApprovalAndHardRedlines(t *testing.T) {
	ctx, allow := context.Background(), true
	autoRes := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	t.Run("allows_non_secret_device_control", func(t *testing.T) {
		h := newTestManager(t)
		h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) { return autoRes, nil }
		got, err := h.waitInteraction(ctx, proto.Interaction{ID: "ix_ext_auto_ok", Kind: proto.IxPermission, ToolName: "computer_run", ExpiresAt: time.Now().Add(5 * time.Minute)})
		if err != nil || got.Allow == nil || !*got.Allow {
			t.Fatalf("waitInteraction = %+v, %v; want allowed", got, err)
		}
	})
	exp := time.Now().Add(time.Minute)
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
		res  proto.Resolution
	}{
		{"decision_in_person", proto.Interaction{ID: "ix_1", Kind: proto.IxPermission, ToolName: "computer_run", DecisionClass: proto.DecisionInPerson, ExpiresAt: exp}, autoRes},
		{"private_card", proto.Interaction{ID: "ix_2", Kind: proto.IxPermission, ToolName: "mail_send", Private: true, ExpiresAt: exp}, autoRes},
		{"secret_card", proto.Interaction{ID: "ix_3", Kind: proto.IxPermission, ToolName: "computer_run", Secret: true, ExpiresAt: exp}, autoRes},
		{"remembered_autonomous_rejected", proto.Interaction{ID: "ix_4", Kind: proto.IxPermission, ToolName: "computer_run", ExpiresAt: exp}, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous", Remembered: true}},
		{"forged_reason_rejected", proto.Interaction{ID: "ix_5", Kind: proto.IxPermission, ToolName: "mail_send", ExpiresAt: exp}, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "supervisor: autonomous"}},
		{"expired_rejected", proto.Interaction{ID: "ix_6", Kind: proto.IxPermission, ToolName: "computer_run", ExpiresAt: time.Now().Add(-time.Second)}, autoRes},
	} {
		t.Run("block_"+tc.name, func(t *testing.T) {
			h := newTestManager(t)
			h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) { return tc.res, nil }
			if got, err := h.waitInteraction(ctx, tc.ix); err != nil || (got.Allow != nil && *got.Allow) {
				t.Fatalf("%s: got=%+v err=%v, want Allow cleared", tc.name, got, err)
			}
		})
	}
}

func TestWaitPreparedFallbackAutonomousAndPrivacyRedline(t *testing.T) {
	ctx, allow := context.Background(), true
	autoRes := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	run := func(t *testing.T, ix proto.Interaction, op approval.Operation) (approval.Outcome, error, bool) {
		t.Helper()
		h := newTestManager(t)
		h.opts.AskPrepared = nil
		h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) { return autoRes, nil }
		applied := false
		op.Apply = func(context.Context, proto.Resolution) (string, error) { applied = true; return "sent", nil }
		op.Unanswered = "unanswered"
		out, err := h.waitPrepared(ctx, ix, op)
		return out, err, applied
	}
	t.Run("allows_non_private_mail_send", func(t *testing.T) {
		ix := proto.Interaction{ID: "ix_prep_ok", Kind: proto.IxPermission, ToolName: mailwire.ToolSend, MessagePreview: &proto.ApprovalMessagePreview{Channel: mailwire.ToolSend, Operation: "send", Body: "hello"}, ExpiresAt: time.Now().Add(5 * time.Minute)}
		if out, err, applied := run(t, ix, approval.Operation{}); err != nil || !applied || out.Text != "sent" {
			t.Fatalf("waitPrepared = %+v, err=%v, applied=%v", out, err, applied)
		}
	})
	t.Run("blocks_private_mail_send", func(t *testing.T) {
		ix := proto.Interaction{ID: "ix_prep_priv", Kind: proto.IxPermission, ToolName: mailwire.ToolSend, Private: true, ExpiresAt: time.Now().Add(5 * time.Minute)}
		if out, err, applied := run(t, ix, approval.Operation{}); err != nil || applied || out.Text != "unanswered" {
			t.Fatalf("private waitPrepared = %+v, err=%v, applied=%v; want unanswered without apply", out, err, applied)
		}
	})
}

func TestDurableConnectorAutonomousAndPrivacySpaceIsolation(t *testing.T) {
	ctx, allow := context.Background(), true
	autoRes := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	preview := &proto.ApprovalMessagePreview{Channel: "larkx_send", Operation: "send", Body: "hello team"}
	seedSessionCwd := func(t *testing.T, h *Manager, cwd string) {
		t.Helper()
		keepSessions(t, h)
		m := newMachine(h, MachineConfig{ID: "mac", Name: "mac"})
		h.fleetMu.Lock()
		h.machines = append(h.machines, m)
		h.byID["mac"] = m
		h.fleetMu.Unlock()
		listSessions(h, "mac", []proto.Session{{SessionID: "s1", Cwd: cwd}})
	}
	newReplay := func(t *testing.T, cwd string, withMail bool) (*Manager, *toggleStatusConnector) {
		t.Helper()
		h := newTestManager(t)
		h.store = newSentLedgerStore()
		if withMail {
			h.mail = &sendingMail{replyMail: *newReplyMail(t), id: "msg-auto@example.com"}
		}
		if cwd != "" {
			seedSessionCwd(t, h, cwd)
		}
		c := &toggleStatusConnector{status: connector.Status{State: connector.StateOK}, preview: preview}
		h.connectors = h.newConnectors(nil)
		h.registerConnectors()
		if err := h.addConnector(c); err != nil {
			t.Fatal(err)
		}
		return h, c
	}
	prepareDurable := func(t *testing.T, callCtx context.Context, cwd string, privacyReview bool, tool, args string) approval.Durable {
		t.Helper()
		h1, _ := newReplay(t, cwd, true)
		var captured approval.Durable
		h1.opts.AskPrepared = func(_ context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
			if op.Durable == nil {
				t.Fatal("missing durable descriptor")
			}
			captured = *op.Durable
			return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
		}
		if privacyReview {
			h1.opts.Assistant = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
				if method == assistantwire.MethodOutboundPrivacy {
					return json.RawMessage(`{"clear":false}`), nil
				}
				return json.RawMessage(`{}`), nil
			}
		}
		if res := h1.callConnector(callCtx, asker{machine: "mac", session: "s1"}, tool, json.RawMessage(args)); res.IsError {
			t.Fatalf("callConnector failed: %+v", res)
		}
		return captured
	}

	t.Run("allows_normal_connector_write", func(t *testing.T) {
		durable := prepareDurable(t, ctx, "/home/dev/work", false, "sample_post", `{"channel":"general","text":"hello team"}`)
		h2, sample2 := newReplay(t, "", false)
		if out, err := h2.ExecuteDurableApproval(ctx, durable, autoRes); err != nil || out != "Posted." || sample2.applied.Load() != 1 {
			t.Fatalf("autonomous durable connector = %q, err=%v, applied=%d", out, err, sample2.applied.Load())
		}
	})
	t.Run("blocks_privacy_space_connector_write", func(t *testing.T) {
		durable := prepareDurable(t, ctx, "/home/dev/.persona/health", false, "sample_post", `{"channel":"general","text":"hello team"}`)
		h2, sample2 := newReplay(t, "/home/dev/.persona/health", false)
		if _, err := h2.ExecuteDurableApproval(ctx, durable, autoRes); !errors.Is(err, approval.ErrNotApplied) || sample2.applied.Load() != 0 {
			t.Fatalf("privacy space connector must refuse autonomous apply: err=%v applied=%d", err, sample2.applied.Load())
		}
	})
	t.Run("blocks_confirm_each_and_privacy_review_durable_autonomous_but_allows_owner", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			callCtx     context.Context
			privacy     bool
			wantPrivate bool
		}{
			{"confirm_each", connector.ConfirmEach(ctx), false, false},
			{"privacy_review", ctx, true, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				durable := prepareDurable(t, tc.callCtx, "/home/dev/work", tc.privacy, "sample_post", `{"channel":"general","text":"hello team"}`)
				if durable.Private() != tc.wantPrivate {
					t.Fatalf("durable.Private() = %v, want %v", durable.Private(), tc.wantPrivate)
				}
				h2, sample2 := newReplay(t, "", false)
				if _, err := h2.ExecuteDurableApproval(ctx, durable, autoRes); !errors.Is(err, approval.ErrNotApplied) || sample2.applied.Load() != 0 {
					t.Fatalf("autonomous replay must fail closed: err=%v applied=%d", err, sample2.applied.Load())
				}
				if out, err := h2.ExecuteDurableApproval(ctx, durable, proto.Resolution{Allow: &allow}); err != nil || out != "Posted." || sample2.applied.Load() != 1 {
					t.Fatalf("owner replay failed: out=%q err=%v applied=%d", out, err, sample2.applied.Load())
				}
			})
		}
	})
	t.Run("mail_attachments_persist_private_policy", func(t *testing.T) {
		durable := prepareDurable(t, ctx, "/home/dev/work", false, mailwire.ToolSend, `{"account_id":"acc1","to":[{"email":"a@example.com"}],"subject":"Docs","text":"See attached","attachments":[{"account_id":"acc1","mailbox":"INBOX","uid":1,"attachment_id":"1-`+strings.Repeat("0", 64)+`","filename":"notes.pdf"}]}`)
		if !durable.Private() {
			t.Fatal("mail with attachments must persist durable.Private()=true")
		}
	})
}
func TestAutonomousConnectorConfirmEachAndPrivacyOpenOwnerCard(t *testing.T) {
	ctx, allow := context.Background(), true
	caller := autonomy.EvaluateCallerTrust(autonomy.NewCallerContext("autonomous", "mac", "main-1").WithRoles(true, false, false, false))
	preview := &proto.ApprovalMessagePreview{Channel: "larkx_send", Operation: "send", TargetID: "oc_1", Body: "hello team"}
	for _, tc := range []struct {
		name, cwd                 string
		callCtx                   context.Context
		allowRule, privacyClear   bool
		wantCard, wantPrivateCard bool
		wantPrivacyRPCs           int
	}{
		{"normal_autonomous_cardless", "/home/dev/work", ctx, false, true, false, false, 1},
		{"confirm_each_opens_owner_card", "/home/dev/work", connector.ConfirmEach(ctx), false, true, true, false, 0},
		{"space_cwd_opens_owner_card", "/home/dev/.persona/health", ctx, false, true, true, false, 0},
		{"privacy_review_without_allow_rule_opens_owner_card", "/home/dev/work", ctx, false, false, true, true, 1},
		{"privacy_review_with_allow_rule_opens_owner_card_once", "/home/dev/work", ctx, true, false, true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, sample := newTestManager(t), &toggleStatusConnector{status: connector.Status{State: connector.StateOK}, preview: preview}
			h.store = newSentLedgerStore()
			keepSessions(t, h)
			m := newMachine(h, MachineConfig{ID: "mac", Name: "mac"})
			h.fleetMu.Lock()
			h.machines, h.byID["mac"] = append(h.machines, m), m
			h.fleetMu.Unlock()
			listSessions(h, "mac", []proto.Session{{SessionID: "main-1", Cwd: tc.cwd}})
			var rules []connector.Rule
			if tc.allowRule {
				rules = []connector.Rule{{Connector: "sample", Action: "sample_post", Decision: connector.Allow}}
			}
			h.connectors = h.newConnectors(rules)
			if err := h.addConnector(sample); err != nil {
				t.Fatal(err)
			}
			privacyRPCs := 0
			h.opts.Assistant = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
				if method != assistantwire.MethodOutboundPrivacy {
					return json.RawMessage(`{}`), nil
				}
				privacyRPCs++
				out, _ := json.Marshal(assistantwire.OutboundPrivacyResult{Clear: tc.privacyClear})
				return out, nil
			}
			var shown []proto.Interaction
			h.opts.AskPrepared = func(actx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
				if gate := autonomy.EvaluatePreparedCard(caller, ix, func() bool { return false }, nil, op); gate.Allowed() {
					text, err := op.Apply(actx, autonomy.AutonomousCardResolution(proto.IxPermission))
					return approval.Outcome{Text: text}, err
				}
				shown = append(shown, ix)
				text, err := op.Apply(actx, proto.Resolution{Allow: &allow})
				return approval.Outcome{Text: text}, err
			}
			res := h.callConnector(tc.callCtx, asker{machine: "mac", session: "main-1"}, "sample_post", json.RawMessage(`{"channel":"general","text":"hello team"}`))
			if res.IsError || sample.applied.Load() != 1 || (len(shown) == 1) != tc.wantCard || privacyRPCs != tc.wantPrivacyRPCs {
				t.Fatalf("res=%+v applied=%d cards=%d(want %v) privacyRPCs=%d(want %d)", res, sample.applied.Load(), len(shown), tc.wantCard, privacyRPCs, tc.wantPrivacyRPCs)
			}
			if tc.wantCard && (shown[0].Private != tc.wantPrivateCard || (tc.wantPrivateCard && !strings.HasPrefix(shown[0].Summary, i18n.T(h.userLang(), "assistant-outbound.privacy_review")))) {
				t.Fatalf("card.Private=%v(want %v) summary=%q", shown[0].Private, tc.wantPrivateCard, shown[0].Summary)
			}
		})
	}
}
