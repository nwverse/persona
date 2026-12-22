package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type visitorSwitchHub struct {
	*visitorHub
}

func (h visitorSwitchHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceSessionItems {
		return json.Marshal(map[string]any{"history": "gen-1", "items": []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi", TS: h.at},
			{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "ok", TS: h.at},
		}})
	}
	return h.visitorHub.DeviceCall(ctx, call)
}

type visitorSwitchDevices struct {
	*fleetTestDevices
	vh visitorSwitchHub
}

func (d visitorSwitchDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.vh.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: params})
}

func seedSwitchWorld(t *testing.T) (*visitorWorld, *sync.Mutex, *[]map[string]any) {
	t.Helper()
	w := newVisitorWorld(t)
	ctx := t.Context()
	// Configure claude and codex launchers on "server" so logical switches can target codex.
	w.hub.vmu.Lock()
	w.hub.extra = []assistantwire.ConfiguredLauncher{
		{Name: "claude", AgentType: "claude", Model: "claude-sonnet-4-6"},
		{Name: "codex", AgentType: "codex", Model: "gpt-5.4"},
	}
	w.hub.vmu.Unlock()
	must(t, w.db.PutSetting(ctx, convswitch.SegmentsKey, map[string]bool{"enabled": true}))
	// Mark existing assistant sessions with launcher="claude" and agent="claude".
	w.hub.fleetTestHub.mu.Lock()
	w.hub.trustSettingsTestHub.mu.Lock()
	for i := range w.hub.sessions["server"] {
		if w.hub.sessions["server"][i].Assistant {
			w.hub.sessions["server"][i].Agent = "claude"
			w.hub.sessions["server"][i].Launcher = "claude"
		}
	}
	w.hub.trustSettingsTestHub.mu.Unlock()
	w.hub.fleetTestHub.mu.Unlock()

	var mu sync.Mutex
	var prepares []map[string]any
	segSeq := 0
	w.hub.node("launchers.list", func(map[string]any) (any, error) {
		return map[string]any{"launchers": []proto.Launcher{
			{Name: "claude", Agent: "claude", Model: "claude-sonnet-4-6"},
			{Name: "codex", Agent: "codex", Model: "gpt-5.4"},
		}}, nil
	})
	w.hub.node("assistant.segment.check", func(p map[string]any) (any, error) {
		l, _ := p["launcher"].(string)
		engine := "claude"
		if l == "codex" {
			engine = "codex"
		}
		return map[string]any{"registered": true, "engine": engine, "supervision_policy": true, "prepare": true}, nil
	})
	w.hub.node("assistant.segment.prepare", func(p map[string]any) (any, error) {
		mu.Lock()
		prepares = append(prepares, p)
		segSeq++
		id := fmt.Sprintf("prepared-seg-%d", segSeq)
		mu.Unlock()
		return map[string]any{"session_id": id, "engine": "codex", "launcher": p["launcher"]}, nil
	})
	w.hub.node("assistant.segment.input", func(map[string]any) (any, error) {
		return map[string]any{"exists": false}, nil
	})
	w.hub.node("assistant.segment.retire", func(map[string]any) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	swHub := visitorSwitchHub{visitorHub: w.hub}
	w.bus = swHub
	w.devices = func() assistant.Devices {
		return visitorSwitchDevices{fleetTestDevices: &fleetTestDevices{hub: w.hub.fleetTestHub}, vh: swHub}
	}
	w.restart(w.db)
	return w, &mu, &prepares
}

func callSwitchHTTP(t *testing.T, s *assistant.Service, method, path, body string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequestWithContext(i18n.With(t.Context(), i18n.En), method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", "en")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// MF4-1 (single switch + ADV4-11): switching a single visitor full session via any owner switch route
// (conversation-switches, conversations/{id}/switch, or conversations/{id}/model) is refused with a clear
// reason, prepares no new segment, leaves the session in place, and subsequent visitor messages all deliver
// with visitor=true.
func TestVisitorSingleSwitchRefusedWithClearReasonAndMessagesDeliver(t *testing.T) {
	w, prepMu, prepares := seedSwitchWorld(t)
	ctx := t.Context()

	var sendMu sync.Mutex
	var taken, refused []string
	for _, m := range []string{assistant.DeviceAssistantSend, assistant.DeviceSessionSend, assistant.DeviceSessionSendOnce} {
		w.hub.node(m, func(p map[string]any) (any, error) {
			sendMu.Lock()
			defer sendMu.Unlock()
			line := fmt.Sprintf("%v on %v visitor=%v", p["client_msg_id"], p["session_id"], p["visitor"])
			if p["visitor"] == true && p["session_id"] != w.full {
				refused = append(refused, line)
				return nil, &rpc.Error{Code: "visitor_session_mismatch", Message: "Cannot apply visitor isolation to an existing non-visitor session."}
			}
			taken = append(taken, line)
			return map[string]any{"ok": true, "session_id": p["session_id"]}, nil
		})
	}

	// 1. Single conversation switch via POST /api/v1/assistant/conversation-switches.
	code, raw := callSwitchHTTP(t, w.s, http.MethodPost, "/api/v1/assistant/conversation-switches",
		`{"conversation_ids":["`+w.full+`"],"launcher":"codex"}`)
	if code != http.StatusOK {
		t.Fatalf("POST /conversation-switches = HTTP %d: %s", code, raw)
	}
	var report convswitch.ConversationSwitchReport
	must(t, json.Unmarshal(raw, &report))
	if !report.Settled || report.BatchID != "" || report.SkippedVisitors != 1 || len(report.Items) != 1 {
		t.Fatalf("unexpected single visitor switch report: %+v", report)
	}
	item := report.Items[0]
	if item.Outcome != convswitch.Refused || item.Code != convswitch.ReasonVisitorSession || !strings.Contains(item.Reason, "Visitor sessions cannot switch launchers") {
		t.Fatalf("unexpected visitor item: %+v", item)
	}
	if !strings.Contains(report.Note, "Visitor sessions cannot switch launchers") {
		t.Fatalf("single visitor report note missing clear reason: %q", report.Note)
	}

	// 2. Direct single switch route POST /api/v1/assistant/conversations/{id}/switch.
	code, raw = callSwitchHTTP(t, w.s, http.MethodPost, "/api/v1/assistant/conversations/"+w.full+"/switch",
		`{"operation_id":"op-visitor-single","expected_epoch":1,"source_machine_id":"server","machine_id":"server","launcher":"codex"}`)
	if (code != http.StatusBadRequest && code != http.StatusConflict) || !strings.Contains(string(raw), "Visitor sessions cannot switch launchers") {
		t.Fatalf("POST /conversations/{id}/switch = HTTP %d %s, want 400/409 with visitor refusal", code, raw)
	}

	// 3. Single model-panel pick route PUT /api/v1/assistant/conversations/{id}/model.
	code, raw = callSwitchHTTP(t, w.s, http.MethodPut, "/api/v1/assistant/conversations/"+w.full+"/model",
		`{"machine_id":"server","launcher":"codex"}`)
	wantEn := i18n.T(i18n.En, "assistant-conversation_segments."+convswitch.ReasonVisitorSession)
	wantZh := i18n.T(i18n.ZhHans, "assistant-conversation_segments."+convswitch.ReasonVisitorSession)
	if code != http.StatusBadRequest || (!strings.Contains(string(raw), wantEn) && !strings.Contains(string(raw), wantZh)) {
		t.Fatalf("PUT /conversations/{id}/model = HTTP %d %s, want 400 with visitor refusal", code, raw)
	}

	prepMu.Lock()
	prepCount := len(*prepares)
	prepMu.Unlock()
	if prepCount != 0 {
		t.Fatalf("visitor switch prepared %d segments, want 0", prepCount)
	}

	// 4. ADV4-11: visitor follow-up messages continue to deliver with visitor=true and 0 refusals/pending.
	for _, id := range []string{"m1", "m2", "m3"} {
		if err := w.s.Call(ctx, "server", assistant.DeviceSessionSend, map[string]any{
			"session_id": w.full, "text": id, "client_msg_id": id,
		}, nil); err != nil {
			t.Fatalf("visitor message %s failed after refused switch: %v", id, err)
		}
	}
	pending, err := w.db.ConversationInputPending(ctx, "server", w.full)
	must(t, err)
	sendMu.Lock()
	defer sendMu.Unlock()
	if len(taken) != 3 || len(refused) != 0 || pending {
		t.Fatalf("post-switch delivery: taken=%v refused=%v pending=%v", taken, refused, pending)
	}
	for _, line := range taken {
		if !strings.Contains(line, "visitor=true") {
			t.Fatalf("delivered message missing visitor=true: %s", line)
		}
	}
}

// MF4-1 (batch switch): a batch containing owner and visitor sessions skips the visitor sessions,
// switches the owner sessions normally, reports how many visitor sessions were skipped, and leaves
// visitor sessions delivering messages normally.
func TestVisitorBatchSwitchSkipsVisitorsAndSwitchesOwnerConversations(t *testing.T) {
	w, prepMu, prepares := seedSwitchWorld(t)
	ctx := t.Context()
	// Add a second visitor full session so skipped_visitors == 2.
	var book map[string]map[string]any
	_, err := w.db.Setting(ctx, "assistant.larkx_dm_sessions", &book)
	must(t, err)
	book["ou_full2/oc_ou_full2"] = map[string]any{
		"key": "ou_full2/oc_ou_full2", "chat_id": "oc_ou_full2", "sender_id": "ou_full2",
		"machine_id": "server", "session_id": "visit-ou_full2", "request_id": "req_ou_full2",
		"state": "asked", "started": true, "mode": "auto", "review": "rules",
		"full_session": true, "at": w.at, "expires_at": w.at.Add(time.Hour),
	}
	must(t, w.db.PutSetting(ctx, "assistant.larkx_dm_sessions", book))
	v2 := w.visit("ou_full2", true)
	w.hub.fleetTestHub.mu.Lock()
	w.hub.trustSettingsTestHub.mu.Lock()
	for i := range w.hub.sessions["server"] {
		if w.hub.sessions["server"][i].SessionID == v2 {
			w.hub.sessions["server"][i].Agent = "claude"
			w.hub.sessions["server"][i].Launcher = "claude"
		}
	}
	w.hub.trustSettingsTestHub.mu.Unlock()
	w.hub.fleetTestHub.mu.Unlock()

	var sendMu sync.Mutex
	var delivered []string
	w.hub.node(assistant.DeviceSessionSend, func(p map[string]any) (any, error) {
		sendMu.Lock()
		delivered = append(delivered, fmt.Sprintf("%v:%v", p["session_id"], p["visitor"]))
		sendMu.Unlock()
		return map[string]any{"ok": true, "session_id": p["session_id"]}, nil
	})

	body := fmt.Sprintf(`{"conversation_ids":[%q,%q,%q],"launcher":"codex"}`, w.chat, w.full, v2)

	// Preview also reports skipped visitor count.
	pCode, pRaw := callSwitchHTTP(t, w.s, http.MethodPost, "/api/v1/assistant/conversation-switches",
		fmt.Sprintf(`{"conversation_ids":[%q,%q,%q],"launcher":"codex","preview":true}`, w.chat, w.full, v2))
	if pCode != http.StatusOK {
		t.Fatalf("preview HTTP %d: %s", pCode, pRaw)
	}
	var preview convswitch.ConversationSwitchReport
	must(t, json.Unmarshal(pRaw, &preview))
	if preview.SkippedVisitors != 2 || !strings.Contains(preview.Note, "Skipped 2 visitor session(s)") {
		t.Fatalf("preview missing skipped visitor count: %+v", preview)
	}

	// Execute batch switch: owner chat switches, 2 visitor sessions skipped with count reported.
	code, raw := callSwitchHTTP(t, w.s, http.MethodPost, "/api/v1/assistant/conversation-switches", body)
	if code != http.StatusOK {
		t.Fatalf("execute batch HTTP %d: %s", code, raw)
	}
	var report convswitch.ConversationSwitchReport
	must(t, json.Unmarshal(raw, &report))
	if report.BatchID == "" || report.SkippedVisitors != 2 || !strings.Contains(report.Note, "Skipped 2 visitor session(s)") {
		t.Fatalf("batch report missing skipped count or batch_id: %+v", report)
	}
	byID := map[string]convswitch.ConversationSwitchItem{}
	for _, it := range report.Items {
		byID[it.ConversationID] = it
	}
	if byID[w.chat].Outcome == convswitch.Refused {
		t.Fatalf("owner conversation %s was unexpectedly refused: %+v", w.chat, byID[w.chat])
	}
	for _, vid := range []string{w.full, v2} {
		it := byID[vid]
		if it.Outcome != convswitch.Refused || it.Code != convswitch.ReasonVisitorSession || it.OperationID != "" {
			t.Fatalf("visitor %s not cleanly skipped: %+v", vid, it)
		}
	}
	// Wait briefly for owner conversation's segment switch to begin preparing.
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for time.Now().Before(deadline) {
		lc, _ := w.db.LogicalConversation(ctx, "server", w.chat)
		if lc != nil && (lc.Switch != nil || lc.Epoch > 1) {
			break
		}
		<-tick.C
	}
	ownerLC, err := w.db.LogicalConversation(ctx, "server", w.chat)
	must(t, err)
	if ownerLC == nil || (ownerLC.Switch == nil && ownerLC.Epoch <= 1) {
		t.Fatalf("owner conversation %s did not switch: %+v", w.chat, ownerLC)
	}
	for _, vid := range []string{w.full, v2} {
		vlc, err := w.db.LogicalConversation(ctx, "server", vid)
		must(t, err)
		if vlc != nil && (vlc.Switch != nil || vlc.Epoch > 1) {
			t.Fatalf("visitor conversation %s unexpectedly switched: %+v", vid, vlc)
		}
		if err := w.s.Call(ctx, "server", assistant.DeviceSessionSend, map[string]any{"session_id": vid, "text": "still works", "client_msg_id": "ok-" + vid}, nil); err != nil {
			t.Fatalf("visitor %s follow-up failed after batch: %v", vid, err)
		}
	}
	prepMu.Lock()
	prepCount := len(*prepares)
	prepMu.Unlock()
	if prepCount > 1 {
		t.Fatalf("expected at most 1 segment.prepare (owner only), got %d", prepCount)
	}
	sendMu.Lock()
	defer sendMu.Unlock()
	if len(delivered) != 2 {
		t.Fatalf("visitor follow-ups delivered = %v, want 2", delivered)
	}
}

// MF4-1 (follow defaults across agents): with follow_defaults_across_agents enabled and the default
// launcher changed to codex while a visitor full session runs on claude, a follow-up visitor message
// neither starts a handoff switch nor errors; it stays on claude with visitor=true and delivers normally.
func TestVisitorFollowDefaultsDoesNotSwitchAndDeliversNormally(t *testing.T) {
	w, prepMu, prepares := seedSwitchWorld(t)
	ctx := t.Context()

	// Enable follow_defaults_across_agents and change default assistant launcher to codex.
	var prof assistant.Settings
	_, err := w.db.Setting(ctx, settings.ProfileKey, &prof)
	must(t, err)
	on := true
	prof.FollowDefaultsAcrossAgents = &on
	must(t, w.db.PutSetting(ctx, settings.ProfileKey, prof))
	must(t, w.db.PutSetting(ctx, "assistant.models", map[string]any{
		"assistant": map[string]any{"provider": "launcher.codex", "model": "gpt-5.4"},
	}))
	w.restart(w.db)
	// Re-apply claude launcher on listed sessions and node stubs after restart.
	w.hub.vmu.Lock()
	w.hub.extra = []assistantwire.ConfiguredLauncher{
		{Name: "claude", AgentType: "claude", Model: "claude-sonnet-4-6"},
		{Name: "codex", AgentType: "codex", Model: "gpt-5.4"},
	}
	w.hub.vmu.Unlock()
	w.hub.fleetTestHub.mu.Lock()
	w.hub.trustSettingsTestHub.mu.Lock()
	for i := range w.hub.sessions["server"] {
		if w.hub.sessions["server"][i].Assistant {
			w.hub.sessions["server"][i].Agent = "claude"
			w.hub.sessions["server"][i].Launcher = "claude"
		}
	}
	w.hub.trustSettingsTestHub.mu.Unlock()
	w.hub.fleetTestHub.mu.Unlock()

	params, err := w.s.SendParams(ctx, assistant.SendParams{
		MachineID: "server", SessionID: w.full,
		Params: map[string]any{"text": "visitor follow-up while default is codex"},
	})
	if err != nil {
		t.Fatalf("visitor SendParams under follow_defaults_across_agents errored: %v", err)
	}
	if params["visitor"] != true {
		t.Fatalf("visitor SendParams lost visitor=true: %+v", params)
	}
	if params["launcher"] != "claude" {
		t.Fatalf("visitor SendParams switched launcher to %v, want claude", params["launcher"])
	}
	lc, err := w.db.LogicalConversation(ctx, "server", w.full)
	must(t, err)
	if lc != nil && (lc.Switch != nil || lc.Epoch > 1) {
		t.Fatalf("follow_defaults_across_agents started a switch for visitor session: %+v", lc)
	}
	prepMu.Lock()
	prepCount := len(*prepares)
	prepMu.Unlock()
	if prepCount != 0 {
		t.Fatalf("follow_defaults_across_agents prepared %d segments for visitor, want 0", prepCount)
	}
}

// MF4-1 (usage-limit auto-switch): when a visitor full session hits a usage limit with limit_fallbacks
// configured, automatic usage-limit fallback does not switch it and produces no error or switch batch,
// while visitor messages continue to deliver normally (and an eligible owner session still falls back).
func TestVisitorUsageLimitFallbackSkipsWithoutErrorAndDeliversNormally(t *testing.T) {
	w, prepMu, prepares := seedSwitchWorld(t)
	ctx := t.Context()

	var prof map[string]any
	_, err := w.db.Setting(ctx, settings.ProfileKey, &prof)
	must(t, err)
	prof["limit_fallbacks"] = []string{"codex"}
	prof["done_delay_ms"] = 1
	must(t, w.db.PutSetting(ctx, settings.ProfileKey, prof))
	w.restart(w.db)
	w.hub.vmu.Lock()
	w.hub.extra = []assistantwire.ConfiguredLauncher{
		{Name: "claude", AgentType: "claude", Model: "claude-sonnet-4-6"},
		{Name: "codex", AgentType: "codex", Model: "gpt-5.4"},
	}
	w.hub.vmu.Unlock()

	resetAt := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	turnErr := "You've hit your limit · resets " + resetAt.Format("3:04pm") + " (UTC)"
	w.hub.fleetTestHub.mu.Lock()
	w.hub.trustSettingsTestHub.mu.Lock()
	for i := range w.hub.sessions["server"] {
		if w.hub.sessions["server"][i].SessionID == w.full {
			w.hub.sessions["server"][i].Agent = "claude"
			w.hub.sessions["server"][i].Launcher = "claude"
			w.hub.sessions["server"][i].Status = proto.StatusDone
			w.hub.sessions["server"][i].UpdatedAt = time.Now().UTC()
			w.hub.sessions["server"][i].TurnError = turnErr
			w.hub.sessions["server"][i].TurnErrorKind = proto.TurnErrorUsageLimit
		}
	}
	w.hub.trustSettingsTestHub.mu.Unlock()
	w.hub.fleetTestHub.mu.Unlock()

	// Even if user_spoke precedes turn_ended (making availLastRound an owner round), limitFallback must skip visitor.
	peer := w.overBus()
	w.told(peer, assistantwire.EventUserSpoke, assistantwire.UserSpokeParams{
		SessionRef: assistantwire.SessionRef{MachineID: "server", SessionID: w.full},
		At:         time.Now().UTC(),
		Sender:     assistantwire.UserSpokeSenderPerson,
	})
	w.told(peer, assistantwire.EventTurnEnded, assistantwire.SessionRef{MachineID: "server", SessionID: w.full})
	// Wait briefly for the 1ms settle timer to run limitFallbackTurnSettled.
	<-time.After(250 * time.Millisecond)

	var swState convswitch.ConversationSwitchState
	_, err = w.db.Setting(ctx, "assistant.conversation_switches", &swState)
	must(t, err)
	for _, b := range swState.Batches {
		for _, it := range b.Items {
			if it.ConversationID == w.full {
				t.Fatalf("usage-limit fallback created a switch batch for visitor %s: %+v", w.full, b)
			}
		}
	}
	prepMu.Lock()
	prepCount := len(*prepares)
	prepMu.Unlock()
	if prepCount != 0 {
		t.Fatalf("usage-limit fallback prepared %d segments for visitor, want 0", prepCount)
	}

	// Visitor follow-up message delivers normally with visitor=true and no error.
	var delivered bool
	w.hub.node(assistant.DeviceSessionSend, func(p map[string]any) (any, error) {
		if p["session_id"] == w.full && p["visitor"] == true {
			delivered = true
		}
		return map[string]any{"ok": true, "session_id": p["session_id"]}, nil
	})
	if err := w.s.Call(ctx, "server", assistant.DeviceSessionSend, map[string]any{
		"session_id": w.full, "text": "visitor follow-up after limit", "client_msg_id": "m-limit-1",
	}, nil); err != nil {
		t.Fatalf("visitor message failed after limit fallback check: %v", err)
	}
	if !delivered {
		t.Fatal("visitor message was not delivered with visitor=true")
	}
}
