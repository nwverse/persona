package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type queueVisibilityHub struct {
	*backlogHub
	snapMu sync.Mutex
	snaps  []assistant.Snapshot
}

func (h *queueVisibilityHub) Snapshot(_ context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.snapMu.Lock()
	h.snaps = append(h.snaps, snap)
	h.snapMu.Unlock()
	return assistant.SnapshotResult{}, nil
}

func (h *queueVisibilityHub) lastSessionView(id string) (assistant.SessionView, bool) {
	h.snapMu.Lock()
	defer h.snapMu.Unlock()
	if len(h.snaps) == 0 {
		return assistant.SessionView{}, false
	}
	for _, sv := range h.snaps[len(h.snaps)-1].Sessions {
		if sv.SessionID == id {
			return sv, true
		}
	}
	return assistant.SessionView{}, false
}

// TestSupervisionQueueOmittedFromSnapshotAndDeliveredWhenIdle verifies end-to-end that queued
// supervise relays (in both Queue and Later) stay out of SessionView.Queued (and thus
// Session.Queued / Session.QueuedRelayed) while keeping conversation deletion protection and
// delivering normally once the conversation turns idle.
func TestSupervisionQueueOmittedFromSnapshotAndDeliveredWhenIdle(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)

	t.Run("supervision alone hidden from snapshot, blocks delete, delivers when idle", func(t *testing.T) {
		st := newBacklogStore(false)
		st.seedSetting("assistant.settings", assistant.Settings{MachineID: "server", Main: "main-conv"})
		st.seedSetting(relaySettingKey, map[string]any{
			"later": map[string][]map[string]any{
				"side-conv": {{
					"from": "supervise", "from_title": "督办", "tool": "supervise",
					"text": "later supervision note", "at": now,
				}},
			},
			"queue": map[string][]map[string]any{
				"side-conv": {{
					"from": "supervise", "from_title": "督办", "tool": "supervise",
					"text": "queued supervision digest", "at": now,
				}},
			},
		})
		baseHub := &backlogHub{
			sessions: []proto.Session{
				{SessionID: "main-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				{SessionID: "side-conv", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
			},
		}
		hub := &queueVisibilityHub{backlogHub: baseHub}
		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})

		svc.Publish(ctx)
		if sv, ok := hub.lastSessionView("side-conv"); ok && len(sv.Queued) != 0 {
			t.Fatalf("supervision relay leaked into SessionView.Queued: %v", sv.Queued)
		}

		// Conversation deletion must still see the waiting supervision relay via relayWaitingFor().
		baseHub.sessions[1].Status = proto.StatusIdle
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/conversations/side-conv", strings.NewReader(`{"machine_id":"server"}`))
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("DELETE busy-with-supervision status = %d body=%s, want 409 conflict", rec.Code, rec.Body.String())
		}

		// Once idle, the queued supervision digest still drains and reaches the conversation.
		waitQueueDrained(t, svc, st, baseHub, "side-conv", 6)
		sends := baseHub.snapshotSends()
		if !slices.ContainsFunc(sends, func(s recordedSend) bool {
			return s.SessionID == "side-conv" && strings.Contains(s.Text, "queued supervision digest")
		}) {
			t.Fatalf("queued supervision digest was not delivered when idle: sends=%+v", sends)
		}
	})

	t.Run("mixed supervision and visible relays expose only visible relays", func(t *testing.T) {
		st := newBacklogStore(false)
		st.seedSetting("assistant.settings", assistant.Settings{MachineID: "server", Main: "main-conv"})
		st.seedSetting(relaySettingKey, map[string]any{
			"later": map[string][]map[string]any{
				"side-conv": {
					{"from": "supervise", "from_title": "督办", "tool": "supervise", "text": "later supervision", "at": now},
					{"from": "lead-conv", "from_title": "Lead", "tool": "conversation_send", "text": "visible later note", "no_wake": true, "at": now},
				},
			},
			"queue": map[string][]map[string]any{
				"side-conv": {
					{"from": "supervise", "from_title": "督办", "tool": "supervise", "text": "queued supervision", "at": now},
					{"from": "lead-conv", "from_title": "Lead", "tool": "conversation_send", "text": "visible queue note", "at": now},
				},
			},
		})
		baseHub := &backlogHub{
			sessions: []proto.Session{
				{SessionID: "main-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				{SessionID: "side-conv", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
			},
		}
		hub := &queueVisibilityHub{backlogHub: baseHub}
		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})

		svc.Publish(ctx)
		sv, ok := hub.lastSessionView("side-conv")
		if !ok {
			t.Fatal("missing SessionView for side-conv")
		}
		if len(sv.Queued) != 2 {
			t.Fatalf("SessionView.Queued = %v, want exactly 2 visible relays", sv.Queued)
		}
		joined := strings.Join(sv.Queued, "\n")
		if strings.Contains(joined, "督办") || strings.Contains(joined, "supervision") {
			t.Fatalf("supervision relay leaked into mixed SessionView.Queued: %v", sv.Queued)
		}
		if !strings.Contains(joined, "visible later note") || !strings.Contains(joined, "visible queue note") {
			t.Fatalf("visible relays missing from SessionView.Queued: %v", sv.Queued)
		}
		if got := queueLenFor(st, "side-conv"); got != 2 {
			t.Fatalf("persisted queue length = %d, want 2 (supervision + visible)", got)
		}
	})
}
