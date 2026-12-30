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

type localFileSampleConn struct{ *toggleStatusConnector }

func (*localFileSampleConn) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}, LocalFileArgs: []string{"file"}}
}

func newAutonomousTestManager(t *testing.T, cwd, sessID string, rules []connector.Rule, preview *proto.ApprovalMessagePreview, withMail, localFiles bool) (*Manager, *toggleStatusConnector) {
	t.Helper()
	h, sample := newTestManager(t), &toggleStatusConnector{status: connector.Status{State: connector.StateOK}, preview: preview}
	h.store = newSentLedgerStore()
	if withMail {
		h.mail = &sendingMail{replyMail: *newReplyMail(t), id: "msg-auto@example.com"}
	}
	if cwd != "" {
		keepSessions(t, h)
		m := newMachine(h, MachineConfig{ID: "mac", Name: "mac"})
		h.fleetMu.Lock()
		h.machines, h.byID["mac"] = append(h.machines, m), m
		h.fleetMu.Unlock()
		listSessions(h, "mac", []proto.Session{{SessionID: sessID, Cwd: cwd}})
	}
	h.connectors = h.newConnectors(rules)
	if withMail {
		h.registerConnectors()
	}
	var c connector.Connector = sample
	if localFiles {
		c = &localFileSampleConn{sample}
	}
	if err := h.addConnector(c); err != nil {
		t.Fatal(err)
	}
	return h, sample
}

func TestWaitInteractionAutonomousApprovalAndHardRedlines(t *testing.T) {
	ctx, allow, exp := context.Background(), true, time.Now().Add(time.Minute)
	autoRes := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	for _, tc := range []struct {
		name      string
		ix        proto.Interaction
		res       proto.Resolution
		wantAllow bool
	}{
		{"allows_non_secret_device_control", proto.Interaction{ID: "ix_ext_auto_ok", Kind: proto.IxPermission, ToolName: "computer_run", ExpiresAt: exp}, autoRes, true},
		{"block_decision_in_person", proto.Interaction{ID: "ix_1", Kind: proto.IxPermission, ToolName: "computer_run", DecisionClass: proto.DecisionInPerson, ExpiresAt: exp}, autoRes, false},
		{"block_private_card", proto.Interaction{ID: "ix_2", Kind: proto.IxPermission, ToolName: "mail_send", Private: true, ExpiresAt: exp}, autoRes, false},
		{"block_secret_card", proto.Interaction{ID: "ix_3", Kind: proto.IxPermission, ToolName: "computer_run", Secret: true, ExpiresAt: exp}, autoRes, false},
		{"block_remembered_autonomous_rejected", proto.Interaction{ID: "ix_4", Kind: proto.IxPermission, ToolName: "computer_run", ExpiresAt: exp}, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous", Remembered: true}, false},
		{"block_forged_reason_rejected", proto.Interaction{ID: "ix_5", Kind: proto.IxPermission, ToolName: "mail_send", ExpiresAt: exp}, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "supervisor: autonomous"}, false},
		{"block_expired_rejected", proto.Interaction{ID: "ix_6", Kind: proto.IxPermission, ToolName: "computer_run", ExpiresAt: time.Now().Add(-time.Second)}, autoRes, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestManager(t)
			h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) { return tc.res, nil }
			if got, err := h.waitInteraction(ctx, tc.ix); err != nil || (got.Allow != nil && *got.Allow) != tc.wantAllow {
				t.Fatalf("%s: got=%+v err=%v wantAllow=%v", tc.name, got, err, tc.wantAllow)
			}
		})
	}
}

func TestWaitPreparedFallbackAutonomousAndPrivacyRedline(t *testing.T) {
	ctx, allow, exp := context.Background(), true, time.Now().Add(5*time.Minute)
	autoRes := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	prev := &proto.ApprovalMessagePreview{Channel: mailwire.ToolSend, Operation: "send", Body: "hello"}
	for _, tc := range []struct {
		name, wantText string
		ix             proto.Interaction
		op             approval.Operation
		wantApply      bool
	}{
		{"allows_non_private_mail_send", "sent", proto.Interaction{ID: "ix_prep_ok", Kind: proto.IxPermission, ToolName: mailwire.ToolSend, MessagePreview: prev, ExpiresAt: exp}, approval.Operation{}, true},
		{"blocks_private_mail_send", "unanswered", proto.Interaction{ID: "ix_prep_priv", Kind: proto.IxPermission, ToolName: mailwire.ToolSend, Private: true, ExpiresAt: exp}, approval.Operation{}, false},
		{"blocks_owner_only_confirm_each", "unanswered", proto.Interaction{ID: "ix_prep_owner", Kind: proto.IxPermission, ToolName: mailwire.ToolSend, MessagePreview: prev, ExpiresAt: exp}, approval.Operation{OwnerOnly: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, applied := newTestManager(t), false
			h.opts.AskPrepared, h.opts.Ask = nil, func(context.Context, proto.Interaction) (proto.Resolution, error) { return autoRes, nil }
			op := tc.op
			op.Apply, op.Unanswered = func(context.Context, proto.Resolution) (string, error) { applied = true; return "sent", nil }, "unanswered"
			if out, err := h.waitPrepared(ctx, tc.ix, op); err != nil || applied != tc.wantApply || out.Text != tc.wantText {
				t.Fatalf("waitPrepared = %+v, err=%v, applied=%v (want %v/%q)", out, err, applied, tc.wantApply, tc.wantText)
			}
		})
	}
}

func TestDurableConnectorAutonomousAndPrivacySpaceIsolation(t *testing.T) {
	ctx, allow := context.Background(), true
	autoRes := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	preview := &proto.ApprovalMessagePreview{Channel: "exampleim_send", Operation: "send", Body: "hello team"}
	prepareDurable := func(t *testing.T, callCtx context.Context, cwd string, privacyReview bool, tool, args string) approval.Durable {
		t.Helper()
		h1, _ := newAutonomousTestManager(t, cwd, "s1", nil, preview, true, false)
		var captured approval.Durable
		h1.opts.AskPrepared = func(_ context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
			captured = *op.Durable
			return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
		}
		if privacyReview {
			h1.opts.Assistant = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`{"clear":false}`), nil
			}
		}
		if res := h1.callConnector(callCtx, asker{machine: "mac", session: "s1"}, tool, json.RawMessage(args)); res.IsError {
			t.Fatalf("callConnector failed: %+v", res)
		}
		return captured
	}
	t.Run("allows_normal_connector_write", func(t *testing.T) {
		durable := prepareDurable(t, ctx, "/home/dev/work", false, "sample_post", `{"channel":"general","text":"hello team"}`)
		h2, sample2 := newAutonomousTestManager(t, "", "s1", nil, preview, false, false)
		if out, err := h2.ExecuteDurableApproval(ctx, durable, autoRes); err != nil || out != "Posted." || sample2.applied.Load() != 1 {
			t.Fatalf("autonomous durable connector = %q, err=%v, applied=%d", out, err, sample2.applied.Load())
		}
	})
	t.Run("blocks_privacy_space_connector_write", func(t *testing.T) {
		durable := prepareDurable(t, ctx, "/home/dev/.persona/health", false, "sample_post", `{"channel":"general","text":"hello team"}`)
		h2, sample2 := newAutonomousTestManager(t, "/home/dev/.persona/health", "s1", nil, preview, false, false)
		if _, err := h2.ExecuteDurableApproval(ctx, durable, autoRes); !errors.Is(err, approval.ErrNotApplied) || sample2.applied.Load() != 0 {
			t.Fatalf("privacy space connector must refuse autonomous apply: err=%v applied=%d", err, sample2.applied.Load())
		}
	})
	t.Run("blocks_private_flagged_connector_write", func(t *testing.T) {
		durable := prepareDurable(t, ctx, "/home/dev/work", false, "sample_post", `{"channel":"general","text":"hello team"}`)
		raw, _ := json.Marshal(durable)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		m["private"] = true
		raw, _ = json.Marshal(m)
		var privDurable approval.Durable
		_ = json.Unmarshal(raw, &privDurable)
		h2, sample2 := newAutonomousTestManager(t, "", "s1", nil, preview, false, false)
		if _, err := h2.ExecuteDurableApproval(ctx, privDurable, autoRes); !errors.Is(err, approval.ErrNotApplied) || sample2.applied.Load() != 0 {
			t.Fatalf("private connector must refuse autonomous apply: err=%v applied=%d", err, sample2.applied.Load())
		}
	})
	for _, tc := range []struct {
		name        string
		callCtx     context.Context
		privacy     bool
		wantPrivate bool
	}{{"durable_confirm_each", connector.ConfirmEach(ctx), false, false}, {"durable_privacy_review", ctx, true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			durable := prepareDurable(t, tc.callCtx, "/home/dev/work", tc.privacy, "sample_post", `{"channel":"general","text":"hello team"}`)
			h2, sample2 := newAutonomousTestManager(t, "", "s1", nil, preview, false, false)
			if durable.Private() != tc.wantPrivate {
				t.Fatalf("durable.Private() = %v, want %v", durable.Private(), tc.wantPrivate)
			}
			if _, err := h2.ExecuteDurableApproval(ctx, durable, autoRes); !errors.Is(err, approval.ErrNotApplied) || sample2.applied.Load() != 0 {
				t.Fatalf("autonomous replay must fail closed: err=%v applied=%d", err, sample2.applied.Load())
			}
			if out, err := h2.ExecuteDurableApproval(ctx, durable, proto.Resolution{Allow: &allow}); err != nil || out != "Posted." || sample2.applied.Load() != 1 {
				t.Fatalf("owner replay failed: out=%q err=%v applied=%d", out, err, sample2.applied.Load())
			}
		})
	}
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
	fullPrev := &proto.ApprovalMessagePreview{Channel: "exampleim_send", Operation: "send", TargetID: "oc_1", Body: "hello team"}
	fwdPrev := &proto.ApprovalMessagePreview{Channel: "exampleim_send", Operation: "forward", TargetID: "oc_1", Subject: "Ref", Body: "forwarded body"}
	attPrev := &proto.ApprovalMessagePreview{Channel: "exampleim_send", Operation: "send", TargetID: "oc_1", Body: "hello team", Attachments: []string{"report.pdf"}}
	for _, tc := range []struct {
		name, cwd, args, wantScreened                                           string
		callCtx                                                                 context.Context
		preview                                                                 *proto.ApprovalMessagePreview
		allowRule, localFiles, privacyClear, wantCard, wantPrivate, wantDurPriv bool
		wantPrivacyRPCs                                                         int
	}{
		{"normal_autonomous_cardless", "/home/dev/work", `{"channel":"general","text":"hello team"}`, "hello team", ctx, fullPrev, false, false, true, false, false, false, 1},
		{"confirm_each_opens_owner_card", "/home/dev/work", `{"channel":"general","text":"hello team"}`, "", connector.ConfirmEach(ctx), fullPrev, false, false, true, true, false, false, 0},
		{"space_cwd_opens_owner_card", "/home/dev/.persona/health", `{"channel":"general","text":"hello team"}`, "", ctx, fullPrev, false, false, true, true, false, false, 0},
		{"privacy_review_without_allow_rule_opens_owner_card", "/home/dev/work", `{"channel":"general","text":"hello team"}`, "hello team", ctx, fullPrev, false, false, false, true, true, true, 1},
		{"privacy_review_with_allow_rule_opens_owner_card_once", "/home/dev/work", `{"channel":"general","text":"hello team"}`, "hello team", ctx, fullPrev, true, false, false, true, true, true, 1},
		{"preview_only_sensitive_text_opens_owner_card", "/home/dev/work", `{"message_id":"m1","target":"oc_1"}`, "Ref\nforwarded body", ctx, fwdPrev, false, false, false, true, true, true, 1},
		{"preview_only_clean_text_runs_cardless", "/home/dev/work", `{"message_id":"m1","target":"oc_1"}`, "Ref\nforwarded body", ctx, fwdPrev, false, false, true, false, false, false, 1},
		{"local_file_arg_opens_private_owner_card", "/home/dev/work", `{"channel":"general","text":"hello team","file":"/tmp/doc.pdf"}`, "", ctx, fullPrev, true, true, true, true, true, true, 0},
		{"preview_attachment_opens_private_owner_card", "/home/dev/work", `{"channel":"general","text":"hello team"}`, "", ctx, attPrev, false, false, true, true, true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rules []connector.Rule
			if tc.allowRule {
				rules = []connector.Rule{{Connector: "sample", Action: "sample_post", Decision: connector.Allow}}
			}
			h, sample := newAutonomousTestManager(t, tc.cwd, "main-1", rules, tc.preview, false, tc.localFiles)
			privacyRPCs, lastScreened := 0, ""
			h.opts.Assistant = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method != assistantwire.MethodOutboundPrivacy {
					return json.RawMessage(`{}`), nil
				}
				var p assistantwire.OutboundPrivacyParams
				_ = json.Unmarshal(raw, &p)
				privacyRPCs, lastScreened = privacyRPCs+1, p.Text
				out, _ := json.Marshal(assistantwire.OutboundPrivacyResult{Clear: tc.privacyClear})
				return out, nil
			}
			var shown []proto.Interaction
			var durablePrivate bool
			h.opts.AskPrepared = func(actx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
				durablePrivate = op.Durable != nil && op.Durable.Private()
				if gate := autonomy.EvaluatePreparedCard(caller, ix, func() bool { return false }, nil, op); gate.Allowed() {
					text, err := op.Apply(actx, autonomy.AutonomousCardResolution(proto.IxPermission))
					return approval.Outcome{Text: text}, err
				}
				shown = append(shown, ix)
				text, err := op.Apply(actx, proto.Resolution{Allow: &allow})
				return approval.Outcome{Text: text}, err
			}
			res := h.callConnector(tc.callCtx, asker{machine: "mac", session: "main-1"}, "sample_post", json.RawMessage(tc.args))
			if res.IsError || sample.applied.Load() != 1 || (len(shown) == 1) != tc.wantCard || privacyRPCs != tc.wantPrivacyRPCs || durablePrivate != tc.wantDurPriv || (tc.wantScreened != "" && lastScreened != tc.wantScreened) {
				t.Fatalf("res=%+v applied=%d cards=%d(want %v) privacyRPCs=%d(want %d) durablePriv=%v(want %v) screened=%q(want %q)", res, sample.applied.Load(), len(shown), tc.wantCard, privacyRPCs, tc.wantPrivacyRPCs, durablePrivate, tc.wantDurPriv, lastScreened, tc.wantScreened)
			}
			if tc.wantCard && (shown[0].Private != tc.wantPrivate || (tc.wantPrivate && !tc.localFiles && len(tc.preview.Attachments) == 0 && !strings.HasPrefix(shown[0].Summary, i18n.T(h.userLang(), "assistant-outbound.privacy_review")))) {
				t.Fatalf("card.Private=%v(want %v) summary=%q", shown[0].Private, tc.wantPrivate, shown[0].Summary)
			}
		})
	}
}
