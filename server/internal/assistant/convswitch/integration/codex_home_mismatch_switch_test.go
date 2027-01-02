package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type codexHomeSwitchHub struct {
	*switchHealthTestHub
	sendMu    sync.Mutex
	attempts  map[string]int
	delivered map[string][]string
	pushes    []assistant.NotifyRequest
}

func (h *codexHomeSwitchHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceAssistantSend || p.Method == assistant.DeviceSessionSend || p.Method == assistant.DeviceSessionSendOnce {
		var in struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		_ = json.Unmarshal(p.Params, &in)
		h.sendMu.Lock()
		h.attempts[in.SessionID]++
		if in.SessionID == "phys-old" {
			h.sendMu.Unlock()
			return nil, nodeassistant.CodexHomeMismatch(ctx)
		}
		h.delivered[in.SessionID] = append(h.delivered[in.SessionID], in.Text)
		h.sendMu.Unlock()
		return json.Marshal(map[string]any{"ok": true})
	}
	return h.switchHealthTestHub.DeviceCall(ctx, p)
}

func (h *codexHomeSwitchHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.sendMu.Lock()
	h.pushes = append(h.pushes, req)
	h.sendMu.Unlock()
	return assistant.NotifyResult{OK: true}, nil
}

func (h *codexHomeSwitchHub) attemptCount(sid string) int {
	h.sendMu.Lock()
	defer h.sendMu.Unlock()
	return h.attempts[sid]
}

func (h *codexHomeSwitchHub) deliveredTo(sid string) []string {
	h.sendMu.Lock()
	defer h.sendMu.Unlock()
	return append([]string(nil), h.delivered[sid]...)
}

func (h *codexHomeSwitchHub) pushSnapshot() []assistant.NotifyRequest {
	h.sendMu.Lock()
	defer h.sendMu.Unlock()
	return append([]assistant.NotifyRequest(nil), h.pushes...)
}

// TestCodexHomeMismatchPausedRelayAllowsFreshSegmentSwitchInMemory verifies without Postgres
// that a relay paused on codex_home_mismatch stops background retries, does not block starting
// a fresh segment even more than 3 hours later, and delivers once on the new segment.
func TestCodexHomeMismatchPausedRelayAllowsFreshSegmentSwitchInMemory(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second)
	var clockMu sync.Mutex
	clockNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	baseHub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5"}, "codex-chat", "main-chat")
	baseHub.launchers = []proto.Launcher{
		{Name: "codex-a", Agent: "codex", Assistant: true, SupervisionPolicy: true},
		{Name: "codex-b", Agent: "codex", Assistant: true, SupervisionPolicy: true},
	}
	baseHub.engines["codex-a"] = "codex"
	baseHub.engines["codex-b"] = "codex"
	baseHub.sessions[[2]string{"server", "codex-chat"}] = proto.Session{
		SessionID: "codex-chat", MachineID: "server", Assistant: true, Agent: "codex", Launcher: "codex-b", Status: proto.StatusIdle, Title: "Codex Chat",
	}
	baseHub.sessions[[2]string{"server", "phys-old"}] = proto.Session{
		SessionID: "phys-old", MachineID: "server", Assistant: true, Agent: "codex", Launcher: "codex-b", Status: proto.StatusIdle, Title: "Codex Chat",
	}
	hub := &codexHomeSwitchHub{
		switchHealthTestHub: baseHub,
		attempts:            map[string]int{},
		delivered:           map[string][]string{},
	}

	store := newSwitchHealthMemStore()
	store.putConv(&db.LogicalConversation{
		MachineID: "server",
		SessionID: "codex-chat",
		Epoch:     1,
		History:   "h-codex",
		Segments: []logwire.Segment{{
			ID:            "seg-1",
			Ordinal:       1,
			MachineID:     "server",
			SessionID:     "phys-old",
			Engine:        "codex",
			Launcher:      "codex-b",
			SourceHistory: "hist-old",
			State:         "active",
		}},
	})
	must(t, store.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"machine_id":      "server",
		"main":            "main-chat",
		"main_machine_id": "server",
		"transient_retry": false,
	}))
	must(t, store.PutSetting(ctx, "assistant.segments", map[string]bool{"enabled": true}))
	must(t, store.PutSetting(ctx, models.LaunchersHealthKey, models.HealthStore{Records: []models.LauncherHealth{
		{Machine: "server", Launcher: "codex-a", Channel: proto.NativeChannel("codex-a"), ChannelKind: proto.ChannelNative, Agent: "codex", State: models.HealthOK, CheckedAt: time.Now().UTC()},
		{Machine: "server", Launcher: "codex-b", Channel: proto.NativeChannel("codex-b"), ChannelKind: proto.ChannelNative, Agent: "codex", State: models.HealthOK, CheckedAt: time.Now().UTC()},
	}}))
	must(t, store.PutSetting(ctx, models.ModelRecordKey("assistant"), models.ModelRecord{
		Revision: 1,
		Binding:  assistantwire.ModelBinding{Provider: "launcher.codex-b"},
	}))
	must(t, store.PutSetting(ctx, "assistant.relay", map[string]any{
		"queue": map[string]any{
			"codex-chat": []map[string]any{{
				"from":       "main-chat",
				"from_title": "Main",
				"tool":       "conversation_send",
				"text":       "follow-up after task completed",
				"at":         clockNow().Add(-time.Minute),
				"queued_at":  clockNow().Add(-time.Minute),
			}},
		},
	}))

	svc := assistant.New(assistant.Options{
		Hub:      hub,
		Store:    func() assistant.Store { return store },
		Modules:  []modapi.Module{},
		RelayNow: clockNow,
		Logf:     t.Logf,
	})
	t.Cleanup(svc.Close)

	trigger := func() {
		hub.mu.Lock()
		list := make([]proto.Session, 0, len(hub.sessions))
		for _, s := range hub.sessions {
			list = append(list, s)
		}
		hub.mu.Unlock()
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: list})
	}
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		if cond() {
			return
		}
		deadline := time.Now().Add(5 * time.Second)
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for time.Now().Before(deadline) {
			<-tick.C
			if cond() {
				return
			}
		}
		t.Fatalf("timed out waiting for %s", what)
	}

	// Step 1: First drain hits codex_home_mismatch and pauses background retries with one path-free owner notice.
	trigger()
	waitFor("initial codex_home_mismatch attempt and owner push", func() bool {
		return hub.attemptCount("phys-old") == 1 && len(hub.pushSnapshot()) == 1
	})
	notice := hub.pushSnapshot()[0].Notification
	if strings.Contains(notice.Title+notice.Body, "/") || strings.Contains(notice.Title+notice.Body, "\\") {
		t.Fatalf("owner notice leaked path: title=%q body=%q", notice.Title, notice.Body)
	}

	// Step 2: Advance 5 hours (> unbroken 3h) with repeated idle drains: zero extra spawns.
	for range 5 {
		advance(time.Hour)
		trigger()
	}
	if got := hub.attemptCount("phys-old"); got != 1 {
		t.Fatalf("paused relay kept spawning old segment: attempts=%d, want 1", got)
	}

	// Step 3: Start a fresh segment while paused (>3h later); switch is allowed and delivers once on target-seg.
	runCtx, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() { stop(); <-stopped })

	reqBody := `{"operation_id":"op-fresh-codex","expected_epoch":1,"source_machine_id":"server","machine_id":"server","launcher":"codex-b","fresh_segment":true}`
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/assistant/conversations/codex-chat/switch", bytes.NewBufferString(reqBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("fresh_segment switch while paused failed: status=%d body=%s", rec.Code, rec.Body.String())
	}

	waitFor("held relay delivered once on fresh segment", func() bool {
		return len(hub.deliveredTo("target-seg")) == 1
	})
	if got := hub.attemptCount("phys-old"); got != 1 {
		t.Fatalf("old incompatible segment retried after switch: attempts=%d, want 1", got)
	}
	delivered := hub.deliveredTo("target-seg")
	if len(delivered) != 1 || !strings.Contains(delivered[0], "follow-up after task completed") {
		t.Fatalf("fresh segment deliveries = %+v, want 1 containing held message", delivered)
	}
}

type noSwitchSendErrHub struct {
	*switchHealthTestHub
	sendMu   sync.Mutex
	sendErr  error
	sends    int
	lastSnap *assistant.Snapshot
	snapCh   chan assistant.Snapshot
}

func (h *noSwitchSendErrHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceAssistantSend {
		h.sendMu.Lock()
		h.sends++
		err := h.sendErr
		h.sendMu.Unlock()
		return nil, err
	}
	return h.switchHealthTestHub.DeviceCall(ctx, p)
}

func (h *noSwitchSendErrHub) Snapshot(_ context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.sendMu.Lock()
	cp := snap
	h.lastSnap = &cp
	h.sendMu.Unlock()
	select {
	case h.snapCh <- snap:
	default:
	}
	return assistant.SnapshotResult{}, nil
}

// noSwitchUndeliveredStore mirrors db.DB.ResolveClaimedConversationDelivery and
// db.DB.ConversationUndeliveredInputs so no-switch (epoch-1) startup_refused settlement
// can be verified unconditionally without Postgres.
type noSwitchUndeliveredStore struct {
	*switchHealthMemStore
	outcomeMu sync.Mutex
	outcomes  map[string]struct {
		operation string
		outcome   string
	}
	expiredAt map[string]time.Time
}

func newNoSwitchUndeliveredStore() *noSwitchUndeliveredStore {
	return &noSwitchUndeliveredStore{
		switchHealthMemStore: newSwitchHealthMemStore(),
		outcomes: map[string]struct {
			operation string
			outcome   string
		}{},
		expiredAt: map[string]time.Time{},
	}
}

func (s *noSwitchUndeliveredStore) ResolveClaimedConversationDelivery(_ context.Context, machine, sid string, _ int64, input db.ConversationInput, operation, outcome string) error {
	s.outcomeMu.Lock()
	s.outcomes[input.ClientMsgID] = struct {
		operation string
		outcome   string
	}{operation: operation, outcome: outcome}
	s.outcomeMu.Unlock()

	s.swMu.Lock()
	k := [2]string{machine, sid}
	for i := range s.inputs[k] {
		if s.inputs[k][i].ClientMsgID != input.ClientMsgID {
			continue
		}
		if outcome == db.ConversationDeliveryStartupRefused {
			// Mirrors db/logical_conversations.go:1405: expire with blocked_reason=startup_refused and preserve payload.
			s.inputs[k][i].State = "expired"
			s.inputs[k][i].BlockedReason = outcome
			s.expiredAt[input.ClientMsgID] = time.Now().UTC()
		} else {
			s.inputs[k][i].State = outcome
			// Mirrors db/logical_conversations.go:1455: terminal accepted/rejected clears payload.
			if outcome == "accepted" || outcome == "rejected" {
				s.inputs[k][i].Payload = json.RawMessage(`{}`)
			}
		}
	}
	s.receipts[[3]string{machine, sid, input.ClientMsgID}] = outcome
	s.swMu.Unlock()
	select {
	case s.drainedCh <- input.ClientMsgID:
	default:
	}
	return nil
}

func (s *noSwitchUndeliveredStore) ExpireConversationInput(context.Context, string, string, int64, db.ConversationInput, string, time.Time) (bool, error) {
	return false, nil
}

func (s *noSwitchUndeliveredStore) ConversationUndeliveredInputs(_ context.Context, limit int) ([]db.ConversationUndeliveredInput, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	var out []db.ConversationUndeliveredInput
	for key, list := range s.inputs {
		for _, in := range list {
			// Mirrors db/conversation_input_deadline.go:117: only queued/sending/in_doubt/expired remain visible.
			switch in.State {
			case "queued", "sending", "in_doubt", "expired":
			default:
				continue
			}
			var doc struct {
				Params struct {
					Text string `json:"text"`
				} `json:"params"`
			}
			_ = json.Unmarshal(in.Payload, &doc)
			exp := s.expiredAt[in.ClientMsgID]
			if exp.IsZero() {
				exp = in.ClaimedAt
			}
			out = append(out, db.ConversationUndeliveredInput{
				LogicalMachine: key[0],
				LogicalSession: key[1],
				Input:          in,
				Text:           doc.Params.Text,
				CreatedAt:      in.ClaimedAt,
				ExpiredAt:      exp,
			})
			if limit > 0 && len(out) >= limit {
				return out, nil
			}
		}
	}
	return out, nil
}

func (s *noSwitchUndeliveredStore) ConversationInputOwners(_ context.Context, sid, id string) ([]string, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	var machines []string
	for key, list := range s.inputs {
		if key[1] != sid {
			continue
		}
		for _, in := range list {
			if in.ClientMsgID == id {
				machines = append(machines, key[0])
			}
		}
	}
	return machines, nil
}

func (s *noSwitchUndeliveredStore) ResolveExpiredConversationInput(context.Context, string, string, string, string, bool) (bool, error) {
	return false, nil
}

func (s *noSwitchUndeliveredStore) rawPayload(machine, sid, id string) string {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	for _, in := range s.inputs[[2]string{machine, sid}] {
		if in.ClientMsgID == id {
			return string(in.Payload)
		}
	}
	return ""
}

// TestCodexHomeMismatchNoSwitchPreservesUndeliveredInputInMemory verifies that in a normal
// epoch-1 conversation with no active switch, CODEX_HOME mismatch (both wire assistant_start_failed+reason
// and direct codex_home_mismatch) settles as startup_refused, preserves conversation_inputs.payload,
// and remains visible in ConversationUndeliveredInputs and the snapshot undelivered view for owner retry.
func TestCodexHomeMismatchNoSwitchPreservesUndeliveredInputInMemory(t *testing.T) {
	for _, tc := range []struct {
		name               string
		sendErr            error
		wantStartupRefused bool
	}{
		{
			name:               "wire_start_failed_reason",
			sendErr:            nodeassistant.CodexHomeMismatch(context.Background()),
			wantStartupRefused: true,
		},
		{
			name: "direct_codex_home_mismatch",
			sendErr: &rpc.Error{
				Code:    assistantwire.CodeCodexHomeMismatch,
				Message: "This Codex launcher uses a different Codex home than this conversation.",
				Data:    json.RawMessage(`{"delivered":"none","retryable":false}`),
			},
			wantStartupRefused: true,
		},
		{
			name: "direct_codex_home_mismatch_without_data",
			sendErr: &rpc.Error{
				Code:    assistantwire.CodeCodexHomeMismatch,
				Message: "This Codex launcher uses a different Codex home than this conversation.",
			},
			wantStartupRefused: true,
		},
		{
			name: "control_non_startup_refusal_clears_payload",
			sendErr: &rpc.Error{
				Code:    assistantwire.CodeBadRequest,
				Message: "invalid request",
				Data:    json.RawMessage(`{"delivered":"none"}`),
			},
			wantStartupRefused: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			baseHub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5"}, "codex-chat", "main-chat")
			baseHub.sessions[[2]string{"server", "codex-chat"}] = proto.Session{
				SessionID: "codex-chat", MachineID: "server", Assistant: true, Agent: "codex", Launcher: "codex-b", Status: proto.StatusIdle, Title: "Codex Chat",
			}
			baseHub.sessions[[2]string{"server", "phys-old"}] = proto.Session{
				SessionID: "phys-old", MachineID: "server", Assistant: true, Agent: "codex", Launcher: "codex-b", Status: proto.StatusIdle, Title: "Codex Chat",
			}
			hub := &noSwitchSendErrHub{
				switchHealthTestHub: baseHub,
				sendErr:             tc.sendErr,
				snapCh:              make(chan assistant.Snapshot, 8),
			}

			store := newNoSwitchUndeliveredStore()
			store.putConv(&db.LogicalConversation{
				MachineID: "server",
				SessionID: "codex-chat",
				Epoch:     1, // ordinary epoch-1 conversation, Switch == nil
				History:   "h-codex",
				Segments: []logwire.Segment{{
					ID:            "seg-1",
					Ordinal:       1,
					MachineID:     "server",
					SessionID:     "phys-old",
					Engine:        "codex",
					Launcher:      "codex-b",
					SourceHistory: "hist-old",
					State:         "active",
				}},
			})
			must(t, store.PutSetting(ctx, settings.ProfileKey, map[string]any{
				"machine_id":      "server",
				"main":            "main-chat",
				"main_machine_id": "server",
				"transient_retry": false,
			}))
			const msgID = "owner-msg-1"
			const promptText = "preserve this owner prompt"
			payload, err := json.Marshal(map[string]any{
				"method": assistantwire.DeviceAssistantSend,
				"params": map[string]any{"text": promptText, "client_msg_id": msgID},
			})
			must(t, err)
			must(t, store.EnqueueConversationInput(ctx, "server", "codex-chat", msgID, 1, payload))

			svc := assistant.New(assistant.Options{
				Hub:     hub,
				Store:   func() assistant.Store { return store },
				Modules: []modapi.Module{},
				Logf:    t.Logf,
			})
			t.Cleanup(svc.Close)

			runCtx, stop := context.WithCancel(ctx)
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				svc.Run(runCtx)
			}()
			t.Cleanup(func() { stop(); <-stopped })

			select {
			case gotID := <-store.drainedCh:
				if gotID != msgID {
					t.Fatalf("settled id=%q, want %q", gotID, msgID)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for epoch-1 logical input settlement")
			}

			store.outcomeMu.Lock()
			settled := store.outcomes[msgID]
			store.outcomeMu.Unlock()
			if settled.operation != "" {
				t.Fatalf("no-switch conversation recorded switch operation %q", settled.operation)
			}

			rows, err := store.ConversationUndeliveredInputs(ctx, 10)
			must(t, err)
			raw := store.rawPayload("server", "codex-chat", msgID)
			// Trigger a snapshot publish after settlement and inspect the real SessionView.Undelivered projection.
			for len(hub.snapCh) > 0 {
				<-hub.snapCh
			}
			svc.SessionsChanged(ctx, assistant.DeviceSessions{
				MachineID: "server",
				Sessions: []proto.Session{
					baseHub.sessions[[2]string{"server", "codex-chat"}],
					baseHub.sessions[[2]string{"server", "phys-old"}],
				},
			})
			var snap assistant.Snapshot
			select {
			case snap = <-hub.snapCh:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for published snapshot after settlement")
			}
			var shown []proto.UndeliveredMessage
			for _, sess := range snap.Sessions {
				if sess.SessionID == "codex-chat" {
					shown = sess.Undelivered
				}
			}

			if tc.wantStartupRefused {
				if settled.outcome != db.ConversationDeliveryStartupRefused {
					t.Fatalf("outcome = %q, want %q", settled.outcome, db.ConversationDeliveryStartupRefused)
				}
				if !strings.Contains(raw, promptText) {
					t.Fatalf("payload was cleared on startup refusal: %s", raw)
				}
				if len(rows) != 1 || rows[0].Input.ClientMsgID != msgID ||
					rows[0].Input.State != "expired" || rows[0].Input.BlockedReason != db.ConversationDeliveryStartupRefused ||
					rows[0].Text != promptText {
					t.Fatalf("ConversationUndeliveredInputs = %+v, want expired startup_refused row with text %q", rows, promptText)
				}
				if len(shown) != 1 || shown[0].ID != msgID || shown[0].State != proto.UndeliveredFailed || shown[0].Text != promptText {
					t.Fatalf("snapshot undelivered = %+v, want failed row with text %q for owner retry", shown, promptText)
				}
			} else {
				if settled.outcome != "rejected" {
					t.Fatalf("control outcome = %q, want rejected", settled.outcome)
				}
				if raw != "{}" {
					t.Fatalf("control payload = %s, want cleared {}", raw)
				}
				if len(rows) != 0 || len(shown) != 0 {
					t.Fatalf("control non-startup refusal stayed in undelivered: rows=%+v shown=%+v", rows, shown)
				}
			}
		})
	}
}

// TestCodexHomeMismatchNoSwitchPreservesUndeliveredInputDB exercises the real Postgres
// ResolveClaimedConversationDelivery and ConversationUndeliveredInputs SQL on an epoch-1
// conversation with no active switch.
func TestCodexHomeMismatchNoSwitchPreservesUndeliveredInputDB(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sendErr error
	}{
		{"wire_start_failed_reason", nodeassistant.CodexHomeMismatch(context.Background())},
		{"direct_codex_home_mismatch", &rpc.Error{Code: assistantwire.CodeCodexHomeMismatch, Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			d, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
			const machine, session, msgID, promptText = "server", "codex-chat", "owner-msg-db", "preserve this owner prompt"
			must(t, d.AdoptConversation(ctx, machine, session, "seg-1", "codex", "h-codex"))
			payload, err := json.Marshal(map[string]any{
				"method": assistantwire.DeviceAssistantSend,
				"params": map[string]any{"text": promptText, "client_msg_id": msgID},
			})
			must(t, err)
			must(t, d.EnqueueConversationInput(ctx, machine, session, msgID, 1, payload))

			baseHub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5"}, session, "main-chat")
			baseHub.sessions[[2]string{machine, session}] = proto.Session{
				SessionID: session, MachineID: machine, Assistant: true, Agent: "codex", Launcher: "codex-b", Status: proto.StatusIdle, Title: "Codex Chat",
			}
			hub := &noSwitchSendErrHub{
				switchHealthTestHub: baseHub,
				sendErr:             tc.sendErr,
				snapCh:              make(chan assistant.Snapshot, 8),
			}
			svc := assistant.New(assistant.Options{
				Hub:     hub,
				Store:   func() assistant.Store { return d },
				Modules: []modapi.Module{},
				Logf:    t.Logf,
			})
			t.Cleanup(svc.Close)

			runCtx, stop := context.WithCancel(ctx)
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				svc.Run(runCtx)
			}()
			t.Cleanup(func() { stop(); <-stopped })

			deadline := time.Now().Add(5 * time.Second)
			tick := time.NewTicker(15 * time.Millisecond)
			defer tick.Stop()
			for time.Now().Before(deadline) {
				rows, err := d.ConversationUndeliveredInputs(ctx, 10)
				must(t, err)
				if len(rows) == 1 && rows[0].Input.State == "expired" && rows[0].Input.BlockedReason == db.ConversationDeliveryStartupRefused {
					if rows[0].Text != promptText {
						t.Fatalf("DB payload text lost: got %q, want %q", rows[0].Text, promptText)
					}
					return
				}
				<-tick.C
			}
			rows, _ := d.ConversationUndeliveredInputs(ctx, 10)
			t.Fatalf("timed out waiting for DB startup_refused settlement; rows=%+v", rows)
		})
	}
}
