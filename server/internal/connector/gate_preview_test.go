package connector

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type previewGateFake struct {
	*approvalFake
	policies []WritePolicy
}

func (f *previewGateFake) Manifest() Manifest {
	m := f.approvalFake.Manifest()
	m.WritePolicies = f.policies
	return m
}

func TestOutboundPreviewCheckClampsAllowRuleAndPreservesTurnLimit(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	prevNow := userRuleNow
	userRuleNow = func() time.Time { return now }
	t.Cleanup(func() { userRuleNow = prevNow })

	c := &approvalFake{
		id:      "github",
		actions: []string{"github_comment"},
		describeHook: func(_ context.Context, name string, _ json.RawMessage, _ string) (Action, string, *AutoConfirmGrant, error) {
			return Action{
				Name:    name,
				Preview: &proto.ApprovalMessagePreview{Channel: "github_comment", Operation: "forward", Subject: "Ref", Body: "sensitive"},
			}, "Forward comment", nil, nil
		},
	}
	r := NewRegistry(nil)
	if err := r.Add(c); err != nil {
		t.Fatal(err)
	}
	limited := UserRule{
		Rule: Rule{
			Connector: "github",
			Action:    "github_comment",
			Match:     map[string]any{"repo": "example-org/example-repo", "number": float64(12)},
			Decision:  Allow,
		},
		At:        now,
		ExpiresAt: now.Add(time.Hour),
		MaxUses:   1,
	}
	if err := r.SetUserRules([]UserRule{limited}); err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"repo":"example-org/example-repo","number":12}`)

	// 1. Sensitive preview clamps Allow to card, calls Describe once, and does NOT consume the turn limit.
	flaggedCalls := 0
	flaggedCtx := WithOutboundPreviewCheck(context.Background(), func(_ context.Context, p *proto.ApprovalMessagePreview) bool {
		flaggedCalls++
		return p != nil && p.Body == "sensitive"
	})
	prep, immediate := r.PrepareCall(flaggedCtx, "github_comment", args)
	if immediate != nil || prep == nil || c.describeCalls != 1 || c.doCalls != 0 || flaggedCalls != 1 || r.UserRuleUsedCount(limited.ID()) != 0 {
		t.Fatalf("flagged preview must clamp Allow once without consuming turn: prep=%v imm=%+v desc=%d do=%d checks=%d used=%d",
			prep != nil, immediate, c.describeCalls, c.doCalls, flaggedCalls, r.UserRuleUsedCount(limited.ID()))
	}
	prep.Discard()

	// 2. Preview attachment clamps Allow to card even when the host callback would return false.
	c.describeCalls, flaggedCalls = 0, 0
	c.describeHook = func(_ context.Context, name string, _ json.RawMessage, _ string) (Action, string, *AutoConfirmGrant, error) {
		return Action{
			Name:    name,
			Preview: &proto.ApprovalMessagePreview{Channel: "github_comment", Operation: "send", Body: "clean", Attachments: []string{"doc.pdf"}},
		}, "Send file", nil, nil
	}
	cleanCtx := WithOutboundPreviewCheck(context.Background(), func(_ context.Context, _ *proto.ApprovalMessagePreview) bool {
		flaggedCalls++
		return false
	})
	prep, immediate = r.PrepareCall(cleanCtx, "github_comment", args)
	if immediate != nil || prep == nil || c.describeCalls != 1 || c.doCalls != 0 || flaggedCalls != 0 || r.UserRuleUsedCount(limited.ID()) != 0 {
		t.Fatalf("preview attachment must clamp Allow without executing: prep=%v imm=%+v desc=%d do=%d checks=%d used=%d",
			prep != nil, immediate, c.describeCalls, c.doCalls, flaggedCalls, r.UserRuleUsedCount(limited.ID()))
	}
	prep.Discard()

	// 3. Clean preview without attachments lets Allow run immediately and consumes the turn limit.
	c.describeCalls, flaggedCalls = 0, 0
	c.describeHook = func(_ context.Context, name string, _ json.RawMessage, _ string) (Action, string, *AutoConfirmGrant, error) {
		return Action{
			Name:    name,
			Preview: &proto.ApprovalMessagePreview{Channel: "github_comment", Operation: "forward", Body: "ordinary update"},
		}, "Forward update", nil, nil
	}
	prep, immediate = r.PrepareCall(cleanCtx, "github_comment", args)
	if prep != nil || immediate == nil || immediate.IsError || c.describeCalls != 1 || c.doCalls != 1 || flaggedCalls != 1 || r.UserRuleUsedCount(limited.ID()) != 1 {
		t.Fatalf("clean preview must allow immediate execution: prep=%v imm=%+v desc=%d do=%d checks=%d used=%d",
			prep != nil, immediate, c.describeCalls, c.doCalls, flaggedCalls, r.UserRuleUsedCount(limited.ID()))
	}
}

func TestOutboundPreviewCheckClampsBatchAndAutoConfirm(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	pinAutoConfirmClock(t, now)
	pinBatchClock(t, now)

	t.Run("auto_confirm", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			preview    *proto.ApprovalMessagePreview
			blockText  bool
			wantCard   bool
			wantChecks int
		}{
			{"sensitive_preview_clamps", &proto.ApprovalMessagePreview{Body: "secret"}, true, true, 1},
			{"attachment_preview_clamps", &proto.ApprovalMessagePreview{Body: "clean", Attachments: []string{"a.pdf"}}, false, true, 0},
			{"clean_preview_passes", &proto.ApprovalMessagePreview{Body: "clean"}, false, false, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := &approvalFake{
					id:       "example",
					actions:  []string{"example_send"},
					ident:    ExtensionIdentity{Extension: "example-ext", Version: "1.0.0", Source: "installed"},
					hasIdent: true,
					describeHook: func(_ context.Context, name string, _ json.RawMessage, protoName string) (Action, string, *AutoConfirmGrant, error) {
						var grant *AutoConfirmGrant
						if protoName == ApprovalProtocolGuardedAutoConfirmV1 {
							grant = &AutoConfirmGrant{Token: "tok", ExpiresAt: now.Add(time.Minute)}
						}
						return Action{Name: name, Preview: tc.preview}, "Send", grant, nil
					},
				}
				r := NewRegistry(nil)
				r.SetAutoConfirmPolicies([]AutoConfirmPolicy{{
					Name: "small", Extension: "example-ext", Connector: "example", Actions: []string{"example_send"}, MaxTTLSeconds: 90,
				}})
				if err := r.Add(c); err != nil {
					t.Fatal(err)
				}
				checks := 0
				ctx := WithOutboundPreviewCheck(WithOwnerCaller(context.Background()), func(_ context.Context, _ *proto.ApprovalMessagePreview) bool {
					checks++
					return tc.blockText
				})
				prep, immediate := r.PrepareCall(ctx, "example_send", json.RawMessage(`{"message_id":"m1"}`))
				if (prep != nil) != tc.wantCard || (immediate == nil) != tc.wantCard || c.describeCalls != 1 || checks != tc.wantChecks {
					t.Fatalf("prep=%v imm=%+v desc=%d checks=%d (want card=%v checks=%d)", prep != nil, immediate, c.describeCalls, checks, tc.wantCard, tc.wantChecks)
				}
				if prep != nil {
					if c.doCalls != 0 {
						t.Fatalf("auto-confirm executed before approval: doCalls=%d", c.doCalls)
					}
					prep.Discard()
				} else if c.doCalls != 1 {
					t.Fatalf("clean auto-confirm did not execute: doCalls=%d", c.doCalls)
				}
			})
		}
	})

	t.Run("batch", func(t *testing.T) {
		var nextPreview *proto.ApprovalMessagePreview
		c := &previewGateFake{
			approvalFake: &approvalFake{
				id:       "example",
				actions:  []string{exNote},
				ident:    ExtensionIdentity{Extension: "example-ext", Version: "1.0.0", Source: "installed"},
				hasIdent: true,
				describeHook: func(_ context.Context, name string, _ json.RawMessage, _ string) (Action, string, *AutoConfirmGrant, error) {
					return Action{Name: name, Preview: nextPreview}, "Add note", nil, nil
				},
			},
			policies: []WritePolicy{{Action: exNote, Reversible: true, ResourceArg: "list"}},
		}
		r := NewRegistry(nil)
		if err := r.Add(c); err != nil {
			t.Fatal(err)
		}
		baseCtx := WithOwnerCaller(WithCallContext(context.Background(), CallContext{ConversationID: "conv-1"}))
		nextPreview = &proto.ApprovalMessagePreview{Body: "clean 1"}
		ctx := WithOutboundPreviewCheck(baseCtx, func(_ context.Context, p *proto.ApprovalMessagePreview) bool {
			return p != nil && p.Body == "secret"
		})
		prep, imm := r.PrepareCall(ctx, exNote, json.RawMessage(`{"list":"a"}`))
		if prep == nil || imm != nil || c.describeCalls != 1 {
			t.Fatalf("first batch write should open card once: prep=%v imm=%+v desc=%d", prep != nil, imm, c.describeCalls)
		}
		if res, err := prep.Apply(ctx, "ix_batch_1"); err != nil || res.IsError {
			t.Fatalf("first batch apply failed: res=%+v err=%v", res, err)
		}
		c.describeCalls = 0
		nextPreview = &proto.ApprovalMessagePreview{Body: "clean 2"}
		prep, imm = r.PrepareCall(ctx, exNote, json.RawMessage(`{"list":"a"}`))
		if prep != nil || imm == nil || imm.IsError || c.describeCalls != 1 || c.doCalls != 2 {
			t.Fatalf("clean second write should join batch: prep=%v imm=%+v desc=%d do=%d", prep != nil, imm, c.describeCalls, c.doCalls)
		}
		for _, bad := range []*proto.ApprovalMessagePreview{
			{Body: "secret"},
			{Body: "clean 3", Attachments: []string{"file.pdf"}},
		} {
			c.describeCalls = 0
			nextPreview = bad
			prep, imm = r.PrepareCall(ctx, exNote, json.RawMessage(`{"list":"a"}`))
			if prep == nil || imm != nil || c.describeCalls != 1 || c.doCalls != 2 {
				t.Fatalf("preview %+v must not join batch: prep=%v imm=%+v desc=%d do=%d", bad, prep != nil, imm, c.describeCalls, c.doCalls)
			}
			prep.Discard()
		}
	})
}
