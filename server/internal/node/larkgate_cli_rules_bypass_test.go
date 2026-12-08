package node

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkCallCanBypassCLIRules(t *testing.T) {
	needsLarkGate(t)

	bodyConfirmRules := []proto.LarkRule{
		{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "confirm"},
	}
	bodyDenyRules := []proto.LarkRule{
		{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "deny"},
	}

	cases := []struct {
		name string
		cfg  proto.AssistantLark
		call larkCall
		want bool
	}{
		{
			name: "CLI ordinary write without rules can bypass",
			cfg:  proto.AssistantLark{},
			call: larkCall{Gate: -1, CLI: true, Method: "CLI", Path: "/docs/+create", Risk: "write"},
			want: true,
		},
		{
			name: "CLI explicit confirm rule blocks bypass",
			cfg:  proto.AssistantLark{Rules: []proto.LarkRule{{Method: "CLI", Path: "/docs/+create", Action: "confirm"}}},
			call: larkCall{Gate: -1, CLI: true, Method: "CLI", Path: "/docs/+create", Risk: "write"},
			want: false,
		},
		{
			name: "CLI explicit deny rule blocks bypass",
			cfg:  proto.AssistantLark{Rules: []proto.LarkRule{{Method: "CLI", Path: "/docs/+create", Action: "deny"}}},
			call: larkCall{Gate: -1, CLI: true, Method: "CLI", Path: "/docs/+create", Risk: "write"},
			want: false,
		},
		{
			name: "CLI explicit confirm on read shortcut blocks bypass",
			cfg:  proto.AssistantLark{Rules: []proto.LarkRule{{Method: "CLI", Path: "/docs/+fetch", Action: "confirm"}}},
			call: larkCall{Gate: -1, CLI: true, Method: "CLI", Path: "/docs/+fetch", Risk: "read"},
			want: false,
		},
		{
			name: "CLI explicit wildcard confirm rule blocks bypass",
			cfg:  proto.AssistantLark{Rules: []proto.LarkRule{{Method: "*", Path: "**", Action: "confirm"}}},
			call: larkCall{Gate: -1, CLI: true, Method: "CLI", Path: "/docs/+create", Risk: "write"},
			want: false,
		},
		{
			name: "CLI api POST explicit confirm blocks bypass",
			cfg:  proto.AssistantLark{Rules: []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "confirm"}}},
			call: larkCall{Gate: -1, CLI: true, Method: "POST", Path: "/open-apis/drive/v1/permissions/doc1/members", Body: `{"perm":"full_access"}`},
			want: false,
		},
		{
			name: "CLI api POST explicit deny blocks bypass",
			cfg:  proto.AssistantLark{Rules: []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "deny"}}},
			call: larkCall{Gate: -1, CLI: true, Method: "POST", Path: "/open-apis/drive/v1/permissions/doc1/members", Body: `{"perm":"full_access"}`},
			want: false,
		},
		{
			name: "CLI api GET explicit confirm blocks bypass",
			cfg:  proto.AssistantLark{Rules: []proto.LarkRule{{Method: "GET", Path: "/open-apis/drive/v1/files/*", Action: "confirm"}}},
			call: larkCall{Gate: -1, CLI: true, Method: "GET", Path: "/open-apis/drive/v1/files/f1"},
			want: false,
		},
		{
			name: "CLI api body-scoped confirm non-matching body can bypass",
			cfg:  proto.AssistantLark{Rules: bodyConfirmRules},
			call: larkCall{Gate: -1, CLI: true, Method: "POST", Path: "/open-apis/drive/v1/permissions/doc1/members", Body: `{"perm":"view"}`},
			want: true,
		},
		{
			name: "CLI api body-scoped confirm matching body blocks bypass",
			cfg:  proto.AssistantLark{Rules: bodyConfirmRules},
			call: larkCall{Gate: -1, CLI: true, Method: "POST", Path: "/open-apis/drive/v1/permissions/doc1/members", Body: `{"perm":"full_access"}`},
			want: false,
		},
		{
			name: "CLI api body-scoped confirm case-variant key fails closed",
			cfg:  proto.AssistantLark{Rules: bodyConfirmRules},
			call: larkCall{Gate: -1, CLI: true, Method: "POST", Path: "/open-apis/drive/v1/permissions/doc1/members", Body: `{"PERM":"full_access"}`},
			want: false,
		},
		{
			name: "CLI api body-scoped deny duplicate key fails closed",
			cfg:  proto.AssistantLark{Rules: bodyDenyRules},
			call: larkCall{Gate: -1, CLI: true, Method: "POST", Path: "/open-apis/drive/v1/permissions/doc1/members", Body: `{"perm":"view","perm":"full_access"}`},
			want: false,
		},
		{
			name: "CLI api allow rule allows bypass",
			cfg:  proto.AssistantLark{Rules: []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "allow"}}},
			call: larkCall{Gate: -1, CLI: true, Method: "POST", Path: "/open-apis/drive/v1/permissions/doc1/members", Body: `{"perm":"full_access"}`},
			want: true,
		},
		{
			name: "command gate explicit GET confirm blocks bypass",
			cfg: proto.AssistantLark{Gates: []proto.CommandGate{{
				Command: "ex",
				Rules: []proto.LarkRule{
					{Method: "GET", Path: "/secret/*", Action: "confirm"},
					{Method: "*", Path: "**", Action: "confirm"},
				},
			}}},
			call: larkCall{Gate: 0, Method: "GET", Path: "/secret/doc1"},
			want: false,
		},
		{
			name: "command gate catch-all confirm still lets ordinary GET bypass",
			cfg: proto.AssistantLark{Gates: []proto.CommandGate{{
				Command: "ex",
				Rules:   []proto.LarkRule{{Method: "*", Path: "**", Action: "confirm"}},
			}}},
			call: larkCall{Gate: 0, Method: "GET", Path: "/messages/1"},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := larkCallCanBypass(tc.cfg, tc.call); got != tc.want {
				t.Fatalf("larkCallCanBypass = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLarkCLIRulesHonoredInBypassAndDefault(t *testing.T) {
	needsLarkGate(t)

	permCmd := `lark-cli api POST /open-apis/drive/v1/permissions/doc1/members --data '{"perm":"full_access"}'`
	permViewCmd := `lark-cli api POST /open-apis/drive/v1/permissions/doc1/members --data '{"perm":"view"}'`
	permCaseVariantCmd := `lark-cli api POST /open-apis/drive/v1/permissions/doc1/members --data '{"PERM":"full_access"}'`
	permDupKeyCmd := `lark-cli api POST /open-apis/drive/v1/permissions/doc1/members --data '{"perm":"view","perm":"full_access"}'`
	permMalformedCmd := `lark-cli api POST /open-apis/drive/v1/permissions/doc1/members --data 'not-json'`
	permMixedCmd := permCmd + ` && echo done`

	cases := []struct {
		name      string
		mode      string
		policy    proto.CommandGatePolicy
		rules     []proto.LarkRule
		command   string
		approve   bool
		want      string
		wantCards int
	}{
		// CLI shortcuts in bypassPermissions
		{
			name:      "bypass CLI shortcut confirm asks",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+create", Action: "confirm"}},
			command:   `lark-cli docs +create --title report`,
			want:      "deny",
			wantCards: 1,
		},
		{
			name:      "bypass CLI shortcut confirm approved runs",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+create", Action: "confirm"}},
			command:   `lark-cli docs +create --title report`,
			approve:   true,
			want:      "allow",
			wantCards: 1,
		},
		{
			name:      "bypass CLI shortcut read confirm asks",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+fetch", Action: "confirm"}},
			command:   `lark-cli docs +fetch --doc-id d1`,
			want:      "deny",
			wantCards: 1,
		},
		{
			name:      "bypass CLI shortcut deny refuses without card",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+create", Action: "deny"}},
			command:   `lark-cli docs +create --title report`,
			want:      "deny",
			wantCards: 0,
		},
		{
			name:      "bypass CLI shortcut read deny refuses without card",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+fetch", Action: "deny"}},
			command:   `lark-cli docs +fetch --doc-id d1`,
			want:      "deny",
			wantCards: 0,
		},
		{
			name:      "bypass CLI shortcut allow skips card",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-send", Action: "allow"}},
			command:   `lark-cli im +messages-send --as user --text hello`,
			want:      "allow",
			wantCards: 0,
		},
		{
			name:      "bypass CLI shortcut without rules keeps card-free ordinary write",
			mode:      proto.ModeBypass,
			command:   `lark-cli docs +create --title report`,
			want:      "allow",
			wantCards: 0,
		},
		{
			name:      "bypass CLI wildcard confirm rule asks",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "*", Path: "**", Action: "confirm"}},
			command:   `lark-cli docs +create --title report`,
			want:      "deny",
			wantCards: 1,
		},

		// lark-cli api calls in bypassPermissions
		{
			name:      "bypass api POST confirm asks",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "confirm"}},
			command:   permCmd,
			want:      "deny",
			wantCards: 1,
		},
		{
			name:      "bypass api POST deny refuses without card",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "deny"}},
			command:   permCmd,
			want:      "deny",
			wantCards: 0,
		},
		{
			name:      "bypass api GET confirm asks",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "GET", Path: "/open-apis/drive/v1/files/*", Action: "confirm"}},
			command:   `lark-cli api GET /open-apis/drive/v1/files/f1`,
			want:      "deny",
			wantCards: 1,
		},
		{
			name:      "bypass api GET deny refuses without card",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "GET", Path: "/open-apis/drive/v1/files/*", Action: "deny"}},
			command:   `lark-cli api GET /open-apis/drive/v1/files/f1`,
			want:      "deny",
			wantCards: 0,
		},
		{
			name:      "bypass api POST allow skips card on outbound route",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/im/v1/messages", Action: "allow"}},
			command:   `lark-cli api POST /open-apis/im/v1/messages --data '{"msg_type":"text"}'`,
			want:      "allow",
			wantCards: 0,
		},
		{
			name:      "bypass api POST without rules keeps card-free ordinary write",
			mode:      proto.ModeBypass,
			command:   permCmd,
			want:      "allow",
			wantCards: 0,
		},
		{
			name:      "bypass mixed compound api POST confirm asks",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "confirm"}},
			command:   permMixedCmd,
			want:      "deny",
			wantCards: 1,
		},
		{
			name:      "bypass mixed compound api POST deny refuses without card",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "deny"}},
			command:   permMixedCmd,
			want:      "deny",
			wantCards: 0,
		},
		{
			name:      "bypass mixed compound api POST without rules keeps bypass",
			mode:      proto.ModeBypass,
			command:   permMixedCmd,
			want:      "allow",
			wantCards: 0,
		},

		// Body-scoped confirm/deny rules + opaque/ambiguous body guards (#23694)
		{
			name: "bypass api body-scoped confirm matching body asks",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "confirm"},
			},
			command:   permCmd,
			want:      "deny",
			wantCards: 1,
		},
		{
			name: "bypass api body-scoped confirm non-matching body bypasses",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "confirm"},
			},
			command:   permViewCmd,
			want:      "allow",
			wantCards: 0,
		},
		{
			name: "bypass api body-scoped confirm case-variant key asks",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "confirm"},
			},
			command:   permCaseVariantCmd,
			want:      "deny",
			wantCards: 1,
		},
		{
			name: "bypass api body-scoped confirm duplicate key asks",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "confirm"},
			},
			command:   permDupKeyCmd,
			want:      "deny",
			wantCards: 1,
		},
		{
			name: "bypass api body-scoped confirm malformed body asks",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "confirm"},
			},
			command:   permMalformedCmd,
			want:      "deny",
			wantCards: 1,
		},
		{
			name: "bypass api body-scoped deny matching body refuses without card",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "deny"},
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "allow"},
			},
			command:   permCmd,
			want:      "deny",
			wantCards: 0,
		},
		{
			name: "bypass api body-scoped deny case-variant key fails closed to deny",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "deny"},
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "allow"},
			},
			command:   permCaseVariantCmd,
			want:      "deny",
			wantCards: 0,
		},
		{
			name: "bypass api body-scoped deny duplicate key fails closed to deny",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "deny"},
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "allow"},
			},
			command:   permDupKeyCmd,
			want:      "deny",
			wantCards: 0,
		},
		{
			name: "bypass api body-scoped deny malformed body fails closed to deny",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "deny"},
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "allow"},
			},
			command:   permMalformedCmd,
			want:      "deny",
			wantCards: 0,
		},
		{
			name: "bypass api body-scoped deny non-matching body falls through to allow",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "deny"},
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "allow"},
			},
			command:   permViewCmd,
			want:      "allow",
			wantCards: 0,
		},

		// Default (non-bypass) mode
		{
			name:      "default CLI shortcut confirm asks",
			mode:      proto.ModeDefault,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+create", Action: "confirm"}},
			command:   `lark-cli docs +create --title report`,
			want:      "deny",
			wantCards: 1,
		},
		{
			name:      "default CLI shortcut deny refuses without card",
			mode:      proto.ModeDefault,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+create", Action: "deny"}},
			command:   `lark-cli docs +create --title report`,
			want:      "deny",
			wantCards: 0,
		},
		{
			name:      "default CLI shortcut allow skips card",
			mode:      proto.ModeDefault,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+create", Action: "allow"}},
			command:   `lark-cli docs +create --title report`,
			want:      "allow",
			wantCards: 0,
		},
		{
			name:      "default api POST without rules asks",
			mode:      proto.ModeDefault,
			command:   permCmd,
			want:      "deny",
			wantCards: 1,
		},
		{
			name:      "default api POST confirm asks",
			mode:      proto.ModeDefault,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "confirm"}},
			command:   permCmd,
			want:      "deny",
			wantCards: 1,
		},
		{
			name:      "default api POST deny refuses without card",
			mode:      proto.ModeDefault,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "deny"}},
			command:   permCmd,
			want:      "deny",
			wantCards: 0,
		},

		// full_access_auto_approve (#25236): lets confirm through in local Full access, keeps deny refused
		{
			name:      "auto-approve lets CLI shortcut confirm through in bypass",
			mode:      proto.ModeBypass,
			policy:    autoApprovePolicy,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+create", Action: "confirm"}},
			command:   `lark-cli docs +create --title report`,
			want:      "allow",
			wantCards: 0,
		},
		{
			name:      "auto-approve lets api POST confirm through in bypass",
			mode:      proto.ModeBypass,
			policy:    autoApprovePolicy,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "confirm"}},
			command:   permCmd,
			want:      "allow",
			wantCards: 0,
		},
		{
			name:      "auto-approve keeps CLI shortcut deny refused",
			mode:      proto.ModeBypass,
			policy:    autoApprovePolicy,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+create", Action: "deny"}},
			command:   `lark-cli docs +create --title report`,
			want:      "deny",
			wantCards: 0,
		},
		{
			name:      "auto-approve keeps api POST deny refused",
			mode:      proto.ModeBypass,
			policy:    autoApprovePolicy,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "deny"}},
			command:   permCmd,
			want:      "deny",
			wantCards: 0,
		},
		{
			name:   "auto-approve keeps body-scoped deny case-variant refused",
			mode:   proto.ModeBypass,
			policy: autoApprovePolicy,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "deny"},
			},
			command:   permCaseVariantCmd,
			want:      "deny",
			wantCards: 0,
		},
		{
			name:      "auto-approve does not apply in default mode",
			mode:      proto.ModeDefault,
			policy:    autoApprovePolicy,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "confirm"}},
			command:   permCmd,
			want:      "deny",
			wantCards: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, fh, _, work := newBypassScriptPolicyTestNode(t, tc.policy, tc.mode, false)
			n.mu.Lock()
			n.larkCfg.Rules = tc.rules
			n.larkRisks = map[string]string{
				"\x00docs +fetch":  "read",
				"\x00docs +create": "write",
			}
			n.mu.Unlock()
			fh.mu.Lock()
			fh.answer = func(proto.Interaction) proto.Resolution {
				allow := tc.approve
				return proto.Resolution{Allow: &allow}
			}
			fh.mu.Unlock()

			res, err := n.larkCheckOutcome(context.Background(), testThread, work, tc.command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			cards := fh.interactions()
			if res.decision != tc.want || len(cards) != tc.wantCards {
				t.Fatalf("decision=%q reason=%q cards=%d, want %q/%d", res.decision, res.reason, len(cards), tc.want, tc.wantCards)
			}
			if tc.mode == proto.ModeBypass && tc.wantCards > 0 {
				for _, card := range cards {
					if len(card.AlwaysKeys) != 0 {
						t.Fatalf("bypass confirmation offered AlwaysKeys: %v", card.AlwaysKeys)
					}
				}
			}
		})
	}
}

func TestLarkCLIRuntimeConfiguredRulesInBypass(t *testing.T) {
	permArgs := []string{"api", "POST", "/open-apis/drive/v1/permissions/doc1/members", "--data", `{"perm":"full_access"}`}
	permViewArgs := []string{"api", "POST", "/open-apis/drive/v1/permissions/doc1/members", "--data", `{"perm":"view"}`}
	permCaseVariantArgs := []string{"api", "POST", "/open-apis/drive/v1/permissions/doc1/members", "--data", `{"PERM":"full_access"}`}

	cases := []struct {
		name      string
		mode      string
		policy    proto.CommandGatePolicy
		rules     []proto.LarkRule
		args      []string
		approve   bool
		wantRun   bool
		wantCards int
	}{
		{
			name:      "bypass CLI shortcut confirm asks and blocks when declined",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+update", Action: "confirm"}},
			args:      []string{"docs", "+update"},
			wantRun:   false,
			wantCards: 1,
		},
		{
			name:      "bypass CLI shortcut confirm executes when approved",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+update", Action: "confirm"}},
			args:      []string{"docs", "+update"},
			approve:   true,
			wantRun:   true,
			wantCards: 1,
		},
		{
			name:      "bypass CLI read confirm asks",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/list", Action: "confirm"}},
			args:      []string{"docs", "list"},
			wantRun:   false,
			wantCards: 1,
		},
		{
			name:      "bypass CLI shortcut deny refuses without card",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "CLI", Path: "/docs/+update", Action: "deny"}},
			args:      []string{"docs", "+update"},
			wantRun:   false,
			wantCards: 0,
		},
		{
			name:      "bypass api POST confirm asks",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "confirm"}},
			args:      permArgs,
			wantRun:   false,
			wantCards: 1,
		},
		{
			name:      "bypass api POST deny refuses without card",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "deny"}},
			args:      permArgs,
			wantRun:   false,
			wantCards: 0,
		},
		{
			name:      "bypass api GET confirm asks",
			mode:      proto.ModeBypass,
			rules:     []proto.LarkRule{{Method: "GET", Path: "/documents/*", Action: "confirm"}},
			args:      []string{"api", "GET", "/documents/example"},
			wantRun:   false,
			wantCards: 1,
		},
		{
			name:      "bypass api POST without rules keeps card-free ordinary write",
			mode:      proto.ModeBypass,
			args:      permArgs,
			wantRun:   true,
			wantCards: 0,
		},
		{
			name: "bypass api body-scoped confirm matching body asks",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "confirm"},
			},
			args:      permArgs,
			wantRun:   false,
			wantCards: 1,
		},
		{
			name: "bypass api body-scoped confirm case-variant key asks",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "confirm"},
			},
			args:      permCaseVariantArgs,
			wantRun:   false,
			wantCards: 1,
		},
		{
			name: "bypass api body-scoped confirm non-matching body runs",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "confirm"},
			},
			args:      permViewArgs,
			wantRun:   true,
			wantCards: 0,
		},
		{
			name: "bypass api body-scoped deny case-variant key refuses without card",
			mode: proto.ModeBypass,
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "deny"},
				{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "allow"},
			},
			args:      permCaseVariantArgs,
			wantRun:   false,
			wantCards: 0,
		},
		{
			name:      "default api POST confirm asks",
			mode:      proto.ModeDefault,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "confirm"}},
			args:      permArgs,
			wantRun:   false,
			wantCards: 1,
		},
		{
			name:      "default api POST allow runs without card",
			mode:      proto.ModeDefault,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "allow"}},
			args:      permArgs,
			wantRun:   true,
			wantCards: 0,
		},
		{
			name:      "auto-approve lets api POST confirm run in bypass",
			mode:      proto.ModeBypass,
			policy:    autoApprovePolicy,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "confirm"}},
			args:      permArgs,
			wantRun:   true,
			wantCards: 0,
		},
		{
			name:      "auto-approve keeps api POST deny refused in bypass",
			mode:      proto.ModeBypass,
			policy:    autoApprovePolicy,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "deny"}},
			args:      permArgs,
			wantRun:   false,
			wantCards: 0,
		},
		{
			name:      "auto-approve does not bypass confirm in default mode",
			mode:      proto.ModeDefault,
			policy:    autoApprovePolicy,
			rules:     []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Action: "confirm"}},
			args:      permArgs,
			wantRun:   false,
			wantCards: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, hub, cwd, base, calls := runtimeCLIRig(t, tc.mode, false, false)
			n.mu.Lock()
			n.larkCfg.Rules = tc.rules
			n.larkCfg.Policy = tc.policy
			n.mu.Unlock()
			if tc.approve {
				hub.mu.Lock()
				hub.answer = func(proto.Interaction) proto.Resolution {
					yes := true
					return proto.Resolution{Allow: &yes}
				}
				hub.mu.Unlock()
			}
			argv, _ := json.Marshal(append([]string{"lark-cli"}, tc.args...))
			err := runRuntimeScript(t, cwd, base, "import subprocess\nsubprocess.run("+string(argv)+",check=True)\n")
			if (err == nil) != tc.wantRun || len(hub.interactions()) != tc.wantCards {
				t.Fatalf("run=%v cards=%d, want run=%v cards=%d", err == nil, len(hub.interactions()), tc.wantRun, tc.wantCards)
			}
			_, stat := os.Stat(calls)
			if (stat == nil) != tc.wantRun {
				t.Fatalf("actual CLI execution=%v, want %v", stat == nil, tc.wantRun)
			}
		})
	}
}
