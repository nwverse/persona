package larkgate

import "testing"

// TestParseLarkCLIInterspersedCommandWords locks the C1 bypass: Cobra/pflag allows flags between the domain,
// resource and verb, so `im --as user +messages-send` must still resolve to /im/+messages-send. Stopping word
// collection at the first flag truncated the route to its domain and let an owner send slip through Full access.
func TestParseLarkCLIInterspersedCommandWords(t *testing.T) {
	w10d2WireModuleGate()
	risk := larkRisk(func([]string) string { return "" })
	cases := []struct {
		name     string
		args     []string
		wantPath string
		wantUser bool
		wantBot  bool
	}{
		{
			name:     "as between domain and send shortcut",
			args:     []string{"im", "--as", "user", "+messages-send", "--chat-id", "oc_1", "--text", "hi"},
			wantPath: "/im/+messages-send", wantUser: true,
		},
		{
			name:     "as after shortcut still last-wins user",
			args:     []string{"im", "+messages-send", "--as", "bot", "--as", "user", "--text", "hi"},
			wantPath: "/im/+messages-send", wantUser: true,
		},
		{
			name:     "as user before reply shortcut",
			args:     []string{"im", "--as", "user", "+messages-reply", "--message-id", "om_1", "--text", "hi"},
			wantPath: "/im/+messages-reply", wantUser: true,
		},
		{
			name:     "flag between resource and verb in generated form",
			args:     []string{"im", "messages", "--as", "user", "send", "--chat-id", "oc_1"},
			wantPath: "/im/messages/send", wantUser: true,
		},
		{
			name:     "forward with interspersed flags",
			args:     []string{"im", "--as=user", "messages", "om_1", "forward", "--chat-id", "oc_2"},
			wantPath: "/im/messages/om_1/forward", wantUser: true,
		},
		{
			name:     "urgent with flag before verb",
			args:     []string{"im", "messages", "--as", "user", "urgent", "--message-id", "om_1"},
			wantPath: "/im/messages/urgent", wantUser: true,
		},
		{
			name:     "mail send with flag between resource and verb",
			args:     []string{"mail", "--as", "user", "user_mailboxes", "messages", "send"},
			wantPath: "/mail/user_mailboxes/messages/send", wantUser: true,
		},
		{
			name:     "mail reply shortcut interspersed",
			args:     []string{"mail", "--as", "user", "+messages-reply", "--message-id", "m1"},
			wantPath: "/mail/+messages-reply", wantUser: true,
		},
		{
			name:     "drive comment create with flag between words",
			args:     []string{"drive", "--as", "user", "files", "comments", "create", "--file-token", "f1"},
			wantPath: "/drive/files/comments/create", wantUser: true,
		},
		{
			name:     "docs comment create interspersed",
			args:     []string{"docs", "comments", "--as", "user", "create", "--file-token", "f1"},
			wantPath: "/docs/comments/create", wantUser: true,
		},
		// Both parse to the same path. Only the shortcut has method CLI.
		{name: "bot shortcut with interspersed flags", wantPath: "/im/+messages-send", wantBot: true,
			args: []string{"im", "--as", "bot", "+messages-send", "--chat-id", "oc_1", "--text", "hi"}},
		{name: "raw API using shortcut path", wantPath: "/im/+messages-send",
			args: []string{"api", "POST", "/im/+messages-send", "--as", "bot"}},
		{
			name:     "bool flag between words does not consume the verb",
			args:     []string{"im", "--json", "+messages-send", "--as", "user"},
			wantPath: "/im/+messages-send", wantUser: true,
		},
		{
			name:     "known value flag with equals between words",
			args:     []string{"im", "--as=user", "+messages-send", "--text=hi"},
			wantPath: "/im/+messages-send", wantUser: true,
		},
		{
			name:     "read family stays non-send with interspersed flags",
			args:     []string{"base", "--as", "user", "+record-list", "--app-token", "b1"},
			wantPath: "/base/+record-list", wantUser: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, deny, ok := parseLarkCLIArgsWithOpts(tc.args, risk, larkDownloadOpts{}, true)
			if !ok || deny != "" {
				t.Fatalf("parse ok=%v deny=%q, want classified", ok, deny)
			}
			if c.Path != tc.wantPath {
				t.Fatalf("path = %q, want %q (words lost to interspersed flags)", c.Path, tc.wantPath)
			}
			if got := larkCallUserMessageSend(c); got != tc.wantUser {
				t.Fatalf("larkCallUserMessageSend = %v, want %v", got, tc.wantUser)
			}
			if got := larkCallBotExempt(c); got != tc.wantBot {
				t.Fatalf("larkCallBotExempt = %v, want %v", got, tc.wantBot)
			}
		})
	}
}

// An unrecognized leading option keeps the old fail-closed behavior: the command path cannot be trusted.
func TestParseLarkCLIUnknownLeadingOptionUnclassified(t *testing.T) {
	risk := larkRisk(func([]string) string { return "" })
	if _, _, ok := parseLarkCLIArgsWithOpts([]string{"--weird", "x", "wiki", "spaces", "get_node"}, risk, larkDownloadOpts{}, false); ok {
		t.Fatal("unknown leading option must remain unclassified")
	}
}

// TestGateCallDecodesCanonicalRoute locks H1: a percent-encoded send suffix decodes to the canonical route the
// proxy forwards, while traversal/ambiguous routes stay rejected and are flagged as suspected outbound so Full
// access cannot auto-approve them.
func TestGateCallEncodedAndTraversalRoutes(t *testing.T) {
	w10d2WireModuleGate()
	g := olCfg().Gates[0]
	t.Run("encoded suffix decodes and classifies", func(t *testing.T) {
		for _, raw := range []string{
			"/conversations/c1/%6dessages",
			"/conversations/c1/%4dessages",
			"/open-apis/im/v1/%6dessages",
		} {
			c, _, ok := parseGateCall(g, []string{"POST", raw, `{"text":"hi"}`}, nil, nil, t.TempDir(), nil)
			if !ok {
				t.Fatalf("%s: parse rejected a valid encoded route", raw)
			}
			if !larkCallOutboundMessage(c) {
				t.Fatalf("%s decoded path %q must classify as outbound", raw, c.Path)
			}
		}
	})
	t.Run("traversal stays rejected but suspects outbound", func(t *testing.T) {
		for _, raw := range []string{
			"/docx/../conversations/c1/messages",
			"/conversations/c1/%2e%2e/messages",
			"/conversations/c1/%2fmessages",
		} {
			if _, _, ok := parseGateCall(g, []string{"POST", raw}, nil, nil, t.TempDir(), nil); ok {
				t.Fatalf("%s must be rejected by validateGateProxyPath", raw)
			}
			if !gateRawRouteSuspectsOutbound("POST", raw) {
				t.Fatalf("%s must be suspected outbound for fail-closed approval", raw)
			}
		}
	})
	t.Run("encoded read is not suspected outbound", func(t *testing.T) {
		if gateRawRouteSuspectsOutbound("GET", "/conversations/c1/threads") {
			t.Fatal("a read route must not be flagged as outbound")
		}
	})
}
