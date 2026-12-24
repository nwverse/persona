package wa

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentPrefixRoutesMainConversationSessionAndIsolation(t *testing.T) {
	rawCfg := json.RawMessage(`{
		"agent": true,
		"agent_prefix_routes": [
			{"prefix": "/main", "target": "main"},
			{"prefix": "/fast", "target": "conversation", "launcher": "cli-fast", "model": "fast-1", "effort": "low", "promote": true},
			{"prefix": "/code", "target": "session", "launcher": "desktop-cli", "host": "desktop", "machine": "mac-dev", "dir": "/repo/app", "permission_mode": "bypassPermissions"}
		]
	}`)
	if err := ValidateConfigJSON(rawCfg); err != nil {
		t.Fatalf("valid routes rejected: %v", err)
	}
	cfg := ParseConfig(rawCfg)
	conn, _, fh, _, now := setupAgentTest(t, cfg, "")
	fh.assistantMain = "main_sess_1"
	fh.assistantMach = "mac-hub"

	chat := "12025550101@s.whatsapp.net"

	// 1. target=main delivers directly into active main conversation (keepTitle: no rename).
	deliverLive(conn, Message{ChatJID: chat, ID: "R_MAIN", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/main check schedule", At: *now}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/api/v1/sessions/mac-hub/main_sess_1/messages") != 1 {
		t.Fatalf("expected /main route to deliver into main_sess_1")
	}
	if fh.countPath(http.MethodPost, "/rename") != 0 {
		t.Fatalf("main route must not rename main conversation")
	}

	// 2. target=conversation passes launcher/model/effort and promotes unread; stays isolated from /main!
	deliverLive(conn, Message{ChatJID: chat, ID: "R_CONV", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/fast quick summary", At: now.Add(time.Second)}, Chat{Kind: "dm"})
	req, ok := fh.lastReq(http.MethodPost, "/api/v1/assistant/conversations")
	if !ok {
		t.Fatal("missing /fast conversation start")
	}
	if req.Body["launcher"] != "cli-fast" || req.Body["model"] != "fast-1" || req.Body["effort"] != "low" {
		t.Fatalf("unexpected /fast start body: %+v", req.Body)
	}
	if fh.countPath(http.MethodPost, "/unread-promote") != 1 {
		t.Fatalf("expected unread-promote for promote=true route")
	}

	// 3. target=session calls POST /api/v1/sessions with host/cwd/origin/origin_ref, and retries without origin if strict Hub rejects origin with 400.
	var sessionCalls atomic.Int32
	fh.mu.Lock()
	fh.onSessionStart = func(body map[string]any) (int, map[string]any) {
		n := sessionCalls.Add(1)
		if n == 1 {
			if body["origin"] != hubSessionOriginAgent || body["origin_ref"] != "whatsapp:/code" {
				t.Errorf("expected origin/origin_ref on first attempt, got %+v", body)
			}
			return http.StatusBadRequest, map[string]any{"error": `unknown field "origin_ref"`}
		}
		if _, hasOrigin := body["origin"]; hasOrigin {
			t.Errorf("strict Hub fallback must strip origin, got %+v", body)
		}
		return http.StatusOK, map[string]any{
			"machine_id": body["machine_id"],
			"session_id": "direct_compat_1",
			"launcher":   body["launcher"],
		}
	}
	fh.mu.Unlock()
	deliverLive(conn, Message{ChatJID: chat, ID: "R_SESS", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/code fix build", At: now.Add(2 * time.Second)}, Chat{Kind: "dm"})
	if sessionCalls.Load() != 2 {
		t.Fatalf("expected strict-Hub origin fallback retry (2 calls), got %d", sessionCalls.Load())
	}
	sreq, _ := fh.lastReq(http.MethodPost, "/api/v1/sessions")
	if sreq.Body["machine_id"] != "mac-dev" || sreq.Body["host"] != "desktop" || sreq.Body["cwd"] != "/repo/app" || sreq.Body["permission_mode"] != agentPermissionBypass {
		t.Fatalf("unexpected direct session start body: %+v", sreq.Body)
	}
}

func TestAgentModelAliasesAndContinuation(t *testing.T) {
	rawCfg := json.RawMessage(`{
		"agent": true,
		"agent_model_aliases": [
			{"prefix": "/pro", "launcher": "cli-main", "model": "model-pro", "effort": "high"},
			"/lite=launcher=cli-lite,model=model-lite"
		]
	}`)
	if err := ValidateConfigJSON(rawCfg); err != nil {
		t.Fatalf("valid model aliases rejected: %v", err)
	}
	cfg := ParseConfig(rawCfg)
	conn, _, fh, _, now := setupAgentTest(t, cfg, "")

	chat := "12025550101@s.whatsapp.net"
	deliverLive(conn, Message{ChatJID: chat, ID: "MA1", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/pro deep analysis", At: *now}, Chat{Kind: "dm"})
	req, _ := fh.lastReq(http.MethodPost, "/api/v1/assistant/conversations")
	if req.Body["launcher"] != "cli-main" || req.Body["model"] != "model-pro" || req.Body["effort"] != "high" {
		t.Fatalf("unexpected model alias start body: %+v", req.Body)
	}

	// Follow-up with same /pro alias continues sess_1 and carries launcher/model/effort on /messages.
	deliverLive(conn, Message{ChatJID: chat, ID: "MA2", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/pro follow up", At: now.Add(time.Minute)}, Chat{Kind: "dm"})
	mreq, ok := fh.lastReq(http.MethodPost, "/sess_1/messages")
	if !ok {
		t.Fatal("expected /pro follow-up to continue sess_1")
	}
	if mreq.Body["launcher"] != "cli-main" || mreq.Body["model"] != "model-pro" || mreq.Body["effort"] != "high" {
		t.Fatalf("continuation must preserve model alias pick: %+v", mreq.Body)
	}

	// Switching to /lite alias starts a separate conversation (isolated by RouteKey).
	deliverLive(conn, Message{ChatJID: chat, ID: "MA3", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/lite quick check", At: now.Add(2 * time.Minute)}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 2 {
		t.Fatalf("different model alias must start isolated conversation")
	}
}

func TestAgentRouteResilienceRetryCooldownAndFallback(t *testing.T) {
	rawCfg := json.RawMessage(`{
		"agent": true,
		"agent_model_aliases": [
			{
				"prefix": "/res",
				"launcher": "primary-cli",
				"model": "primary-m",
				"retry_max_attempts": 1,
				"retry_base_ms": 100,
				"retry_max_ms": 200,
				"cooldown_seconds": 600,
				"fallbacks": "launcher=backup-cli,model=backup-m,effort=medium"
			}
		]
	}`)
	if err := ValidateConfigJSON(rawCfg); err != nil {
		t.Fatalf("valid resilience config rejected: %v", err)
	}
	cfg := ParseConfig(rawCfg)
	conn, be, fh, _, now := setupAgentTest(t, cfg, "")
	conn.agent.sleepFn = func(context.Context, time.Duration) error { return nil }

	var calls []string
	fh.mu.Lock()
	fh.onStart = func(body map[string]any) (int, map[string]any) {
		l, _ := body["launcher"].(string)
		m, _ := body["model"].(string)
		calls = append(calls, l+"/"+m)
		if l == "primary-cli" {
			// First call: retryable 503; second call (after retry): hard unavailable -> failover + cooldown!
			if len(calls) == 1 {
				return http.StatusServiceUnavailable, map[string]any{"error": "overloaded", "delivered": "none"}
			}
			return http.StatusConflict, map[string]any{"code": "model_unavailable", "model": m, "delivered": "none", "error": "model down"}
		}
		return http.StatusOK, map[string]any{
			"session": map[string]any{
				"machine_id": "mac-default",
				"session_id": "sess_backup",
				"launcher":   l,
				"model":      m,
				"effort":     body["effort"],
			},
		}
	}
	fh.mu.Unlock()

	chat := "12025550101@s.whatsapp.net"
	deliverLive(conn, Message{ChatJID: chat, ID: "RES1", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/res run task", At: *now}, Chat{Kind: "dm"})

	wantCalls := []string{"primary-cli/primary-m", "primary-cli/primary-m", "backup-cli/backup-m"}
	if strings.Join(calls, ",") != strings.Join(wantCalls, ",") {
		t.Fatalf("unexpected retry+fallback sequence: got %v, want %v", calls, wantCalls)
	}
	// Visible fallback notice posted to WhatsApp.
	if len(be.sentTexts) != 1 || !strings.Contains(be.sentTexts[0].text, "已自动降级到") {
		t.Fatalf("expected fallback notice, got %+v", be.sentTexts)
	}

	// Next request within cooldown skips primary-cli and hits backup-cli immediately!
	calls = nil
	chat2 := "12025550102@s.whatsapp.net"
	deliverLive(conn, Message{ChatJID: chat2, ID: "RES2", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/res second task", At: now.Add(time.Minute)}, Chat{Kind: "dm"})
	if len(calls) != 1 || calls[0] != "backup-cli/backup-m" {
		t.Fatalf("expected primary to be skipped during cooldown, got calls=%v", calls)
	}
}

func TestAgentRoutesListLocalQuery(t *testing.T) {
	rawCfg := json.RawMessage(`{
		"agent": true,
		"agent_routes_list_prefix": "/rt",
		"agent_prefix_routes": [
			{"prefix": "/ai", "target": "main"}
		],
		"agent_model_aliases": [
			{"prefix": "/fast", "launcher": "cli-a", "model": "m-fast", "retry_max_attempts": 2, "fallbacks": "launcher=cli-b,model=m-backup"}
		]
	}`)
	if err := ValidateConfigJSON(rawCfg); err != nil {
		t.Fatalf("valid routes_list config rejected: %v", err)
	}
	cfg := ParseConfig(rawCfg)
	conn, be, fh, _, now := setupAgentTest(t, cfg, "")

	chat := "12025550101@s.whatsapp.net"
	// Non-owner /rt must be ignored.
	deliverLive(conn, Message{ChatJID: chat, ID: "RT_OTHER", SenderJID: chat, Mine: false, Type: "TEXT", Text: "/rt", At: *now}, Chat{Kind: "dm"})
	if len(be.sentTexts) != 0 {
		t.Fatalf("non-owner /rt must not reply")
	}

	// Owner exact /rt replies locally without calling Hub.
	deliverLive(conn, Message{ChatJID: chat, ID: "RT_MINE", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/rt？", At: now.Add(time.Second)}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 0 {
		t.Fatalf("/rt must not start any Hub session")
	}
	if len(be.sentTexts) != 1 || be.sentTexts[0].replyTo != "RT_MINE" ||
		!strings.Contains(be.sentTexts[0].text, agentRoutesListHeader) ||
		!strings.Contains(be.sentTexts[0].text, "/ai → 主对话") ||
		!strings.Contains(be.sentTexts[0].text, "重试 2 次") ||
		!strings.Contains(be.sentTexts[0].text, "降级：cli-b · m-backup") {
		t.Fatalf("unexpected /rt reply: %+v", be.sentTexts)
	}
}

func TestAgentTrustedRulesWithPNLIDScopesAndInboxExclusion(t *testing.T) {
	rawCfg := json.RawMessage(`{
		"agent": true,
		"agent_model_aliases": [
			{"prefix": "/fast", "launcher": "cli-fast", "model": "m-fast"}
		],
		"agent_trusted_rules": [
			{"sender_id": "+12025550101", "scope": "dm", "prefixes": "/agent, /fast"},
			{"sender_id": "22220002@lid", "scope": "chat", "chat_id": "120363000000001@g.us", "prefixes": "/agent", "require_mention": true},
			{"sender_id": "12025550103@s.whatsapp.net", "scope": "group", "allow_mention": true}
		]
	}`)
	if err := ValidateConfigJSON(rawCfg); err != nil {
		t.Fatalf("valid trusted rules rejected: %v", err)
	}
	cfg := ParseConfig(rawCfg)
	conn, _, fh, _, now := setupAgentTest(t, cfg, "")

	// Seed bidirectional LID <-> PN mappings!
	_ = conn.store.PutLIDMapping("11110001@lid", "12025550101@s.whatsapp.net")
	_ = conn.store.PutLIDMapping("22220002@lid", "12025550102@s.whatsapp.net")

	// 1. Alice configured by phone "+12025550101" sends "/fast check" from her LID!
	deliverLive(conn, Message{
		ChatJID:    "11110001@lid",
		ID:         "TR_ALICE_LID",
		SenderJID:  "11110001@lid",
		SenderName: "Alice",
		Mine:       false,
		Type:       "TEXT",
		Text:       "/fast check status",
		At:         *now,
	}, Chat{Kind: "dm", Name: "Alice"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 1 {
		t.Fatalf("trusted sender Alice via LID must trigger /fast")
	}
	req, _ := fh.lastReq(http.MethodPost, "/api/v1/assistant/conversations")
	if req.Body["model"] != "m-fast" {
		t.Fatalf("trusted sender /fast must route to model alias, got %+v", req.Body)
	}
	if prompt, _ := req.Body["prompt"].(string); !strings.Contains(prompt, "受信任发送人「Alice」") {
		t.Fatalf("expected trusted sender attribution in prompt, got %q", prompt)
	}

	// Trusted sender's /agent DM must NOT enter Inbox!
	things, err := conn.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(things) != 0 {
		t.Fatalf("trusted sender's /agent message must not enter inbox, got %+v", things)
	}

	// 2. Bob configured by LID "22220002@lid" with require_mention=true in group 120363000000001@g.us:
	//    - Message arrives using his PHONE JID without @me -> MUST NOT trigger!
	groupJID := "120363000000001@g.us"
	deliverLive(conn, Message{
		ChatJID:    groupJID,
		ID:         "TR_BOB_NO_AT",
		SenderJID:  "12025550102@s.whatsapp.net",
		SenderName: "Bob",
		Mine:       false,
		Type:       "TEXT",
		Text:       "/agent bare without mention",
		At:         now.Add(time.Second),
	}, Chat{Kind: "group", Name: "Release"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 1 {
		t.Fatalf("require_mention rule must reject bare /agent without @me")
	}
	//    - Message arrives with BOTH structured @me AND /agent -> MUST trigger!
	deliverLive(conn, Message{
		ChatJID:           groupJID,
		ID:                "TR_BOB_WITH_AT",
		SenderJID:         "12025550102@s.whatsapp.net",
		SenderName:        "Bob",
		Mine:              false,
		Type:              "TEXT",
		Text:              "@12025550199 /agent deploy staging",
		MentionedMe:       true,
		MentionsSelf:      true,
		SelfMentionTokens: []string{"@12025550199"},
		At:                now.Add(2 * time.Second),
	}, Chat{Kind: "group", Name: "Release"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 2 {
		t.Fatalf("Bob via PN matching LID rule with @me + /agent must trigger")
	}

	// 3. Carol (scope=group, allow_mention=true) triggers on structured @me alone in any group!
	deliverLive(conn, Message{
		ChatJID:           "120363000000009@g.us",
		ID:                "TR_CAROL_AT",
		SenderJID:         "12025550103@s.whatsapp.net",
		SenderName:        "Carol",
		Mine:              false,
		Type:              "TEXT",
		Text:              "@99990001 summarize decisions",
		MentionedMe:       true,
		MentionsSelf:      true,
		SelfMentionTokens: []string{"@99990001"},
		At:                now.Add(3 * time.Second),
	}, Chat{Kind: "group", Name: "Design"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 3 {
		t.Fatalf("Carol allow_mention in group must trigger")
	}

	// 4. Unauthorized stranger in same group must NOT trigger.
	deliverLive(conn, Message{
		ChatJID:           groupJID,
		ID:                "STRANGER_1",
		SenderJID:         "12025550999@s.whatsapp.net",
		SenderName:        "Stranger",
		Mine:              false,
		Type:              "TEXT",
		Text:              "@12025550199 /agent hack",
		MentionedMe:       true,
		MentionsSelf:      true,
		SelfMentionTokens: []string{"@12025550199"},
		At:                now.Add(4 * time.Second),
	}, Chat{Kind: "group", Name: "Release"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 3 {
		t.Fatalf("unauthorized stranger must never trigger")
	}

	// Trusted group @me /agent messages must NOT surface in inbox; stranger's mention DOES surface in inbox!
	things2, err := conn.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(things2) != 1 || things2[0].Last != "STRANGER_1" {
		t.Fatalf("expected only unauthorized stranger mention in inbox, got %+v", things2)
	}
}

func TestAgentRoutesAndTrustedValidationErrors(t *testing.T) {
	bad := []struct {
		name string
		raw  string
	}{
		{"model alias with host", `{"agent_model_aliases":[{"prefix":"/m","host":"desktop"}]}`},
		{"main route with model", `{"agent_prefix_routes":[{"prefix":"/m","target":"main","model":"x"}]}`},
		{"retry_max_ms < retry_base_ms", `{"agent_model_aliases":[{"prefix":"/m","retry_max_attempts":1,"retry_base_ms":5000,"retry_max_ms":1000}]}`},
		{"routes_list conflicts with route", `{"agent_routes_list_prefix":"/ai","agent_prefix_routes":[{"prefix":"/ai","target":"main"}]}`},
		{"trusted allow_mention + require_mention", `{"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"dm","allow_mention":true,"require_mention":true}]}`},
		{"trusted chat scope missing chat_id", `{"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"chat"}]}`},
		{"trusted dm scope with chat_id", `{"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"dm","chat_id":"12025550101@s.whatsapp.net"}]}`},
		{"trusted sender group JID", `{"agent_trusted_rules":[{"sender_id":"120363000000001@g.us","scope":"all"}]}`},
	}
	for _, tc := range bad {
		if err := ValidateConfigJSON(json.RawMessage(tc.raw)); err == nil {
			t.Errorf("%s: expected validation error, got nil", tc.name)
		}
	}
}
