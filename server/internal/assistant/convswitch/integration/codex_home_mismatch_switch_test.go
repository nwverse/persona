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
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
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
