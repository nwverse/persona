package node

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

// envAuthGate is the example gate as the hub hands over one whose file says auth {"env": true}: the script holds its
// secret itself, so the node does not proxy it (extension.GateFile.ProxyAuth is nil) and its calls never reach the
// gate proxy or the Sent ledger. It lets no call pick another account (no *_ACCOUNT variable, no *-account header), so
// every call sends as its one account.
func envAuthGate(t *testing.T) proto.AssistantLark {
	t.Helper()
	cfg := olCfg()
	file := extension.GateFile{Command: "ex", BaseEnv: "EXAMPLE_BASE", Secret: []string{"EXAMPLE_TOKEN"},
		Auth: &extension.GateFileAuth{Env: true}}
	cfg.Gates[0].Auth = file.ProxyAuth()
	if cfg.Gates[0].Auth != nil {
		t.Fatal("a gate with auth env is proxied")
	}
	cfg.Gates[0].Plugin = "chat-ext"
	cfg.Gates[0].AllowedEnv = []string{"EX_TIMEOUT"}
	cfg.Gates[0].Headers = []string{"content-type", "accept"}
	return cfg
}

// agentGate is a proxied gate of the Agent API (path prefix /agent/v1, bearer auth): the proxy reads the account a
// call picks (EXAMPLE_ACCOUNT, the x-example-account header), so the card can name it.
func agentGate() proto.AssistantLark {
	cfg := olCfg()
	cfg.Gates[0].Plugin = "chat-ext"
	cfg.Gates[0].PathPrefix = "/agent/v1"
	cfg.Gates[0].Auth = &proto.GateAuth{Header: "Authorization", Value: "Bearer ${EXAMPLE_TOKEN}"}
	return cfg
}

// routineSendCard runs command through the gate of an assistant conversation in mode, with the example gate (not
// proxied, as one with auth env, unless proxied), answered no, and returns the one card it raised.
func routineSendCard(t *testing.T, mode, command string, proxied bool) proto.Interaction {
	t.Helper()
	cfg := envAuthGate(t)
	if proxied {
		cfg.Gates[0].Auth = &proto.GateAuth{Header: "Authorization", Value: "Bearer ${EXAMPLE_TOKEN}"}
	}
	return routineSendCardWith(t, mode, command, cfg)
}

func routineSendCardWith(t *testing.T, mode, command string, cfg proto.AssistantLark) proto.Interaction {
	t.Helper()
	needsLarkGateForCommand(t, command)
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	const sid = "11111111-1111-4111-8111-111111111111"
	n.mu.Lock()
	n.larkCfg, n.larkCfgAt = cfg, time.Now().Add(time.Hour)
	n.procs[sid] = &assistantProc{id: sid, agent: "claude", exited: make(chan struct{})}
	n.mu.Unlock()
	n.persistModes(sid, mode, "")
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
	fh.mu.Unlock()
	decision, reason, err := n.larkCheck(context.Background(), sid, t.TempDir(), command,
		proto.Interaction{SessionID: sid, Cwd: "/home/me/.persona/assistant", ExpiresAt: time.Now().Add(time.Minute)})
	cards := fh.interactions()
	if err != nil || decision != "deny" || len(cards) != 1 {
		t.Fatalf("decision=%q reason=%q err=%v cards=%d, want one card answered no", decision, reason, err, len(cards))
	}
	return cards[0]
}

// A bypassPermissions card names the sends a scheduled task's own send grant may cover (#18642) only when every call
// it asks about is a plain text message into one exact chat, through a gate the node proxies (one with auth env names
// none: its sender cannot be bound); a reply, a file, an
// image, a mention, a query or anything mixed in names none.
func TestBypassCardNamesOnlyPlainSendsIntoOneChat(t *testing.T) {
	send := func(chat string) proto.RoutineSend {
		return proto.RoutineSend{Plugin: "chat-ext", Gate: "ex", Chat: chat, Route: proto.RoutineSendRoute(chat)}
	}
	for _, tc := range []struct {
		name, command string
		want          []proto.RoutineSend
	}{
		{"plain send", `ex POST /conversations/oc_team/messages '{"text":"Weekly reminder"}'`, []proto.RoutineSend{send("oc_team")}},
		{"text message type", `ex POST /conversations/oc_team/messages '{"msg_type":"text","text":"hi"}'`, []proto.RoutineSend{send("oc_team")}},
		{"two chats", `ex POST /conversations/oc_team/messages '{"text":"hi"}'; ex POST /conversations/oc_other/messages '{"text":"hi"}'`,
			[]proto.RoutineSend{send("oc_team"), send("oc_other")}},
		{"reply in a chat", `ex POST /conversations/oc_team/messages/om_1/replies '{"text":"hi"}'`, nil},
		{"reply to a message", `ex POST /messages/om_1/replies '{"text":"hi"}'`, nil},
		{"reply field", `ex POST /conversations/oc_team/messages '{"text":"hi","reply_to":"om_1"}'`, nil},
		{"mention", `ex POST /conversations/oc_team/messages '{"text":"hi","mentions":[{"id":"ou_1","name":"A"}]}'`, nil},
		{"file", `ex POST /conversations/oc_team/files '{"path":"/tmp/a.txt"}'`, nil},
		{"image", `ex POST /conversations/oc_team/images '{"path":"/tmp/a.png"}'`, nil},
		{"card body", `ex POST /conversations/oc_team/messages '{"msg_type":"interactive","content":"{}"}'`, nil},
		{"query", `ex POST '/conversations/oc_team/messages?uuid=1' '{"text":"hi"}'`, nil},
		{"variable chat", `ex POST /conversations/$CHAT/messages '{"text":"hi"}'`, nil},
		{"send and delete", `ex POST /conversations/oc_team/messages '{"text":"hi"}'; ex DELETE /files/example`, nil},
		{"recall", `ex POST /messages/om_1/recall '{}'`, nil},
		{"markdown mode", `ex POST /conversations/oc_team/messages '{"text":"**hi**","editorType":"markdown"}'`, nil},
		{"rich content", `ex POST /conversations/oc_team/messages '{"content":"{\"text\":\"hi\"}"}'`, nil},
		{"post message type", `ex POST /conversations/oc_team/messages '{"msg_type":"post","text":"hi"}'`, nil},
	} {
		for _, proxied := range []bool{false, true} {
			if proxied && tc.name == "variable chat" {
				continue // a proxied gate refuses a write it cannot read whole without a card
			}
			name := tc.name + "/auth env"
			if proxied {
				name = tc.name + "/proxied"
			}
			want := tc.want
			if !proxied {
				want = nil // review 2, finding 3: the node cannot bind the sender of a gate it does not proxy
			}
			t.Run(name, func(t *testing.T) {
				card := routineSendCard(t, proto.ModeBypass, tc.command, proxied)
				if len(card.RoutineSends) != len(want) {
					t.Fatalf("routine sends = %+v, want %+v", card.RoutineSends, want)
				}
				for i, s := range card.RoutineSends {
					if s.Plugin != tc.want[i].Plugin || s.Gate != tc.want[i].Gate || s.Chat != tc.want[i].Chat || s.Route != tc.want[i].Route ||
						s.Account != "" || !s.Valid() {
						t.Fatalf("routine send %d = %+v, want %+v", i, s, tc.want[i])
					}
				}
				if len(card.AlwaysKeys) != 0 {
					t.Fatalf("a bypass card names conversation Always keys it never keeps: %v", card.AlwaysKeys)
				}
			})
		}
	}
}

// The sender must be known (#18642 review): a gate that lets a call pick an account it does not authenticate (the
// example gate's EXAMPLE_ACCOUNT and x-example-account, unproxied) names no sends; a proxied Agent API gate names the
// account the call picks, so two accounts never share a grant.
func TestRoutineSendsNameTheSender(t *testing.T) {
	selector := olCfg() // unproxied, with an account variable and header
	if card := routineSendCardWith(t, proto.ModeBypass, `ex POST /conversations/oc_team/messages '{"text":"hi"}'`, selector); len(card.RoutineSends) != 0 {
		t.Fatalf("an unproxied gate that can pick an account named %+v", card.RoutineSends)
	}
	for command, account := range map[string]string{
		`ex POST /conversations/oc_team/messages '{"text":"hi"}'`:                   "",
		`EXAMPLE_ACCOUNT=2 ex POST /conversations/oc_team/messages '{"text":"hi"}'`: "2",
	} {
		card := routineSendCardWith(t, proto.ModeBypass, command, agentGate())
		if len(card.RoutineSends) != 1 || card.RoutineSends[0].Account != account || card.RoutineSends[0].Plugin != "chat-ext" {
			t.Fatalf("%s: routine sends %+v, want account %q", command, card.RoutineSends, account)
		}
	}
}

// Review 3, blocker 2 (#18642): a proxied gate that is not the Agent API names sends only when nothing it forwards or
// lets a call set could pick the sender; a custom sender header or a profile variable keeps the card.
func TestGenericProxiedGateNamesSendsOnlyForOneSender(t *testing.T) {
	command := `ex POST /conversations/oc_team/messages '{"text":"hi"}'`
	for name, tc := range map[string]struct {
		headers, env []string
		names        bool
	}{
		"fixed safe headers":   {[]string{"content-type", "accept"}, []string{"EX_TIMEOUT"}, true},
		"a sender header":      {[]string{"content-type", "x-sender"}, nil, false},
		"a sender header case": {[]string{"X-Bot-Identity"}, nil, false},
		"a profile variable":   {[]string{"content-type"}, []string{"EXAMPLE_PROFILE"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := envAuthGate(t)
			cfg.Gates[0].Auth = &proto.GateAuth{Header: "Authorization", Value: "Bearer ${EXAMPLE_TOKEN}"}
			cfg.Gates[0].Headers, cfg.Gates[0].AllowedEnv = tc.headers, tc.env
			card := routineSendCardWith(t, proto.ModeBypass, command, cfg)
			if (len(card.RoutineSends) > 0) != tc.names {
				t.Fatalf("routine sends %+v, want named %v", card.RoutineSends, tc.names)
			}
		})
	}
}

// Review 4, blocker 2 (#18642): the allowlist holds on every gate. A gate shaped like the Agent API (its path prefix and
// bearer auth) keeps only the routed account selector the node binds into the grant; a custom sender header or a
// second account-like header beside it keeps the per-send card with Allow once.
func TestAgentAPIShapedGateStillHoldsTheAllowlist(t *testing.T) {
	command := `ex POST /conversations/oc_team/messages '{"text":"hi"}'`
	for name, tc := range map[string]struct {
		headers []string
		names   bool
	}{
		"the routed account header only":         {[]string{"content-type", "accept", "x-example-account"}, true},
		"a custom sender header":                 {[]string{"content-type", "x-example-account", "x-sender"}, false},
		"a second account-like header":           {[]string{"x-bot-account", "x-example-account"}, false},
		"a custom sender header, no account one": {[]string{"x-sender"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := agentGate()
			cfg.Gates[0].Headers = tc.headers
			card := routineSendCardWith(t, proto.ModeBypass, command, cfg)
			if (len(card.RoutineSends) > 0) != tc.names {
				t.Fatalf("routine sends %+v, want named %v", card.RoutineSends, tc.names)
			}
		})
	}
}

// Only the command gate names routine sends: a card that reaches ask any other way (a runtime's, a hook's) loses them.
func TestAskDropsRoutineSendsTheGateDidNotName(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
	fh.mu.Unlock()
	ix := proto.Interaction{ID: "ix_forged", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash", ExpiresAt: time.Now().Add(time.Minute),
		RoutineSends: []proto.RoutineSend{{Gate: "ex", Chat: "oc_team", Route: proto.RoutineSendRoute("oc_team")}}}
	if _, _, err := n.ask(context.Background(), ix); err != nil {
		t.Fatal(err)
	}
	cards := fh.interactions()
	if len(cards) != 1 || len(cards[0].RoutineSends) != 0 {
		t.Fatalf("a card the gate did not name carried routine sends: %+v", cards)
	}
}

// Outside bypassPermissions a card names no routine sends: its Always is the conversation's own (AlwaysKeys).
func TestDefaultModeCardNamesNoRoutineSends(t *testing.T) {
	card := routineSendCard(t, "default", `ex POST /conversations/oc_team/messages '{"text":"hi"}'`, false)
	if len(card.RoutineSends) != 0 || len(card.AlwaysKeys) == 0 {
		t.Fatalf("default card: routine sends %+v, always keys %v", card.RoutineSends, card.AlwaysKeys)
	}
}

// A write the manager let through from a scheduled task's own send grant (remembered, routine_granted) is recorded
// in the ledger as routine_grant, through a proxied gate.
func TestGateReportRoutineGrantIsItsOwnKind(t *testing.T) {
	api := newFakeAPI(t)
	h := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true), Always: true, Remembered: true, RoutineGranted: true}, nil
	}, notifyOK)
	n := h.n
	n.mu.Lock()
	n.larkCfg, n.larkCfgAt = proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(api.URL)}}, time.Now()
	n.mu.Unlock()
	t.Cleanup(func() { n.gates().close() })
	base, release, err := n.gates().open("ex", "s1")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ix := proto.Interaction{SessionID: "s1", ExpiresAt: time.Now().Add(time.Minute)}
	if d, _, err := n.larkCheck(context.Background(), "s1", t.TempDir(), `ex POST /conversations/F1/messages '{"text":"hi"}'`, ix); err != nil || d != "allow" {
		t.Fatalf("%s %v", d, err)
	}
	if code, _ := send(t, "POST", base+"/api/v1/conversations/F1/messages", `{"text":"hi"}`); code != http.StatusOK {
		t.Fatalf("the write: %d", code)
	}
	waitFor(t, "the report", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.larkSent) == 1
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.larkSent[0]; r.SessionID != "s1" || r.LetThrough != (proto.LarkLetThrough{Kind: proto.LarkThroughRoutine}) {
		t.Fatalf("told %+v", r)
	}
}

// Review 2, finding 5 (#18642): a strict read paged by turns says it read the transcript afresh, as a page by rows
// does; an ordinary read by turns says nothing. The manager's send grant needs the acknowledgment.
func TestStrictTurnsReadIsAcknowledged(t *testing.T) {
	n, home := testNode(t)
	const id = "11111111-2222-3333-4444-555555555556"
	path := filepath.Join(home, "turns.jsonl")
	var lines []byte
	for _, m := range []map[string]any{
		{"type": "user", "uuid": "u1", "timestamp": "2020-01-01T00:00:00Z", "message": map[string]any{"role": "user", "content": "post it"}},
		{"type": "assistant", "uuid": "a1", "timestamp": "2020-01-01T00:00:01Z", "message": map[string]any{"role": "assistant",
			"content": []map[string]any{{"type": "tool_use", "id": "toolu_1", "name": "Bash", "input": map[string]any{"command": "true"}}}}},
	} {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(append(lines, raw...), '\n')
	}
	if err := os.WriteFile(path, lines, 0o600); err != nil {
		t.Fatal(err)
	}
	n.setPath(id, path)
	for _, strict := range []bool{true, false} {
		params, _ := json.Marshal(map[string]any{"session_id": id, "turns": 10, "strict_read": strict})
		result, err := n.handle(context.Background(), "session.items", params)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(result)
		var page struct {
			Items  []proto.Item `json:"items"`
			Strict bool         `json:"strict_read"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		if page.Strict != strict || len(page.Items) == 0 || page.Items[len(page.Items)-1].ToolUseID != "toolu_1" {
			t.Fatalf("strict %v: acknowledged %v, items %+v", strict, page.Strict, page.Items)
		}
	}
}
