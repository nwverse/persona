package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type pendingReviewPushHub struct {
	*backlogHub
	pushMu sync.Mutex
	pushes []assistant.NotifyRequest
}

func (h *pendingReviewPushHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceDevicesList {
		return json.Marshal(map[string]any{"devices": []assistant.Device{{ID: "server", Name: "server", Online: true, Reachable: true}}, "complete": true})
	}
	return h.backlogHub.DeviceCall(ctx, call)
}

func (h *pendingReviewPushHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.pushMu.Lock()
	h.pushes = append(h.pushes, req)
	h.pushMu.Unlock()
	return assistant.NotifyResult{}, nil
}

func (h *pendingReviewPushHub) pushCount() int {
	h.pushMu.Lock()
	defer h.pushMu.Unlock()
	return len(h.pushes)
}

func countReviewNudgesTo(hub *backlogHub, conv string) int {
	n := 0
	for _, s := range hub.snapshotSends() {
		if s.SessionID == conv && strings.Contains(s.Text, "signal=review_nudge") {
			n++
		}
	}
	return n
}

func getTodosProjection(t *testing.T, svc *assistant.Service) (map[string]assistantwire.TodoSummary, assistantwire.TodoCounts) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Todos []struct {
			ID   string                    `json:"id"`
			View assistantwire.TodoSummary `json:"view"`
		} `json:"todos"`
		Counts assistantwire.TodoCounts `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode todos response: %v", err)
	}
	byID := make(map[string]assistantwire.TodoSummary, len(resp.Todos))
	for _, row := range resp.Todos {
		byID[row.ID] = row.View
	}
	return byID, resp.Counts
}

type pendingReviewWorld struct {
	t    *testing.T
	st   *backlogStore
	hub  *pendingReviewPushHub
	base *backlogHub
}

func newPendingReviewWorld(t *testing.T, supervisor string, pendingAge time.Duration, slaHours int) *pendingReviewWorld {
	t.Helper()
	st := newBacklogStore(false)
	now := time.Now().UTC()
	since := now.Add(-pendingAge).Truncate(time.Second)

	profile := map[string]any{
		"machine_id":                        "server",
		"main":                              rewoundChat,
		"auto_supervision_mode":             "all",
		"timezone":                          "UTC",
		"todos_v2_pending_review_sla_hours": slaHours,
	}
	if supervisor != rewoundChat {
		profile["leaders"] = []string{supervisor}
	}
	st.seedSetting("assistant", profile)
	st.todos = []db.TodoRow{{
		ID:        "todo_pr",
		Title:     "Verify deployment checklist",
		Origin:    supervisor,
		CreatedAt: since.Add(-time.Hour),
		UpdatedAt: since,
	}}
	st.supervision = []db.TodoSupervisionRow{{
		TodoID:           "todo_pr",
		Supervisor:       supervisor,
		SupervisorSource: "plan",
		State:            "pending_review",
		PendingSince:     &since,
		UpdatedAt:        since,
		CardlessToldAt:   &since, // isolate review_nudge from 10m cardless_wait
	}}
	sessions := []proto.Session{
		{SessionID: rewoundChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main chat"},
		{SessionID: "worker-1", MachineID: "server", Agent: "codex", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: since},
	}
	if supervisor != rewoundChat {
		sessions = append(sessions, proto.Session{
			SessionID: supervisor, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Lead chat",
		})
	}
	base := &backlogHub{transcript: map[string][]proto.Item{}, sessions: sessions}
	return &pendingReviewWorld{
		t:    t,
		st:   st,
		base: base,
		hub:  &pendingReviewPushHub{backlogHub: base},
	}
}

func (w *pendingReviewWorld) runLife(age time.Duration, check func(svc *assistant.Service)) {
	w.t.Helper()
	// Adjust PendingSince to match the requested age relative to current virtual now.
	now := time.Now().UTC()
	since := now.Add(-age).Truncate(time.Second)
	w.st.mu.Lock()
	for i := range w.st.supervision {
		if w.st.supervision[i].TodoID == "todo_pr" {
			// Keep the exact original PendingSince across lives by only setting it if unset;
			// callers advance virtual time with time.Sleep inside synctest instead.
			_ = since
		}
	}
	w.st.mu.Unlock()

	restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
	defer restore()
	links := []db.TodoAgentRow{{
		TodoID: "todo_pr", MachineID: "server", SessionID: "worker-1",
		LinkedAt: w.st.todos[0].CreatedAt, Agent: "codex",
	}}
	svc := assistant.New(assistant.Options{
		Hub:   w.hub,
		Store: func() assistant.Store { return keptStore{failingStore{w.st, map[string]bool{}, links}} },
		Logf:  w.t.Logf,
	})
	ctx, cancel := context.WithCancel(w.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); svc.Run(ctx) }()
	// Let startup, initial watch tick (30s), and digest gather/send (15s+) complete.
	time.Sleep(5 * time.Second) // sleep-ok: synctest virtual clock
	synctest.Wait()
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: slices.Clone(w.base.sessions)})
	for range 3 {
		time.Sleep(40 * time.Second) // sleep-ok: synctest virtual clock
		synctest.Wait()
	}
	if check != nil {
		check(svc)
	}
	cancel()
	<-done
	svc.Close()
}

func TestPendingReviewSLARemindsMainOnceAcrossRestartAndNeverNeedsYou(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const lead = "lead-conv"
		w := newPendingReviewWorld(t, lead, 3*time.Hour, 24)

		// Life 1 (at ~3h): supervisor gets 1 light nudge; main gets 0; stays in Working; 0 user pushes.
		w.runLife(3*time.Hour, func(svc *assistant.Service) {
			views, counts := getTodosProjection(t, svc)
			if views["todo_pr"].Section != assistantwire.TodoListSectionWorking || counts.NeedsYou != 0 {
				t.Fatalf("at 3h: view=%+v counts=%+v, want working and needs_you=0", views["todo_pr"], counts)
			}
		})
		if gotLead, gotMain := countReviewNudgesTo(w.base, lead), countReviewNudgesTo(w.base, rewoundChat); gotLead != 1 || gotMain != 0 {
			t.Fatalf("at 3h: lead=%d main=%d, want 1 and 0", gotLead, gotMain)
		}
		if w.hub.pushCount() != 0 {
			t.Fatalf("at 3h: user pushes=%d, want 0", w.hub.pushCount())
		}

		// Life 2 (restart at ~5h, past 30m ordinary dedup window): no duplicate nudge to lead or main.
		time.Sleep(2 * time.Hour) // sleep-ok: synctest virtual clock
		w.runLife(5*time.Hour, nil)
		if gotLead, gotMain := countReviewNudgesTo(w.base, lead), countReviewNudgesTo(w.base, rewoundChat); gotLead != 1 || gotMain != 0 {
			t.Fatalf("after restart at 5h: lead=%d main=%d, want 1 and 0", gotLead, gotMain)
		}

		// Life 3 (advance past 24h -> ~25h): main gets 1 reminder; task still stays in Working (never Needs you); 0 pushes.
		time.Sleep(20 * time.Hour) // sleep-ok: synctest virtual clock
		w.runLife(25*time.Hour, func(svc *assistant.Service) {
			views, counts := getTodosProjection(t, svc)
			if views["todo_pr"].Section != assistantwire.TodoListSectionWorking || views["todo_pr"].Phase != assistantwire.TodoPhaseWorking || counts.NeedsYou != 0 {
				t.Fatalf("at 25h: view=%+v counts=%+v, want working and needs_you=0", views["todo_pr"], counts)
			}
		})
		if gotLead, gotMain := countReviewNudgesTo(w.base, lead), countReviewNudgesTo(w.base, rewoundChat); gotLead != 1 || gotMain != 1 {
			t.Fatalf("at 25h: lead=%d main=%d, want 1 and 1", gotLead, gotMain)
		}
		// Main may not review another supervisor's task, so its reminder names that supervisor and what main can do.
		for _, sent := range w.base.snapshotSends() {
			if !strings.Contains(sent.Text, "signal=review_nudge") {
				continue
			}
			toMain := sent.SessionID == rewoundChat
			if strings.Contains(sent.Text, "用 task_review 复核") == toMain || strings.Contains(sent.Text, "agent_transfer") != toMain || toMain && !strings.Contains(sent.Text, "负责它的主管（"+lead+"）") {
				t.Fatalf("reminder to %s:\n%s", sent.SessionID, sent.Text)
			}
		}
		if w.hub.pushCount() != 0 {
			t.Fatalf("at 25h: user pushes=%d, want 0", w.hub.pushCount())
		}

		// Life 4 (restart 2h later at ~27h, well past 30m ordinary dedup window): must NOT remind main again.
		time.Sleep(2 * time.Hour) // sleep-ok: synctest virtual clock
		w.runLife(27*time.Hour, nil)
		if gotLead, gotMain := countReviewNudgesTo(w.base, lead), countReviewNudgesTo(w.base, rewoundChat); gotLead != 1 || gotMain != 1 {
			t.Fatalf("after restart at 27h: lead=%d main=%d, want 1 and 1 (no duplicate)", gotLead, gotMain)
		}
		if w.hub.pushCount() != 0 {
			t.Fatalf("after restart at 27h: user pushes=%d, want 0", w.hub.pushCount())
		}
	})
}

func TestPendingReviewSLASupervisorIsMainRemindsOnlyOnce(t *testing.T) {
	t.Run("nudged_at_2h_then_past_24h_and_restart", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			w := newPendingReviewWorld(t, rewoundChat, 3*time.Hour, 24)
			w.runLife(3*time.Hour, nil)
			if got := countReviewNudgesTo(w.base, rewoundChat); got != 1 {
				t.Fatalf("at 3h: main nudges=%d, want 1", got)
			}
			// Cross 24h and restart: main is already the supervisor, so still only 1 reminder total.
			time.Sleep(23 * time.Hour) // sleep-ok: synctest virtual clock
			w.runLife(26*time.Hour, func(svc *assistant.Service) {
				views, counts := getTodosProjection(t, svc)
				if views["todo_pr"].Section != assistantwire.TodoListSectionWorking || counts.NeedsYou != 0 {
					t.Fatalf("at 26h: view=%+v counts=%+v, want working/needs_you=0", views["todo_pr"], counts)
				}
			})
			if got := countReviewNudgesTo(w.base, rewoundChat); got != 1 {
				t.Fatalf("at 26h after restart: main nudges=%d, want 1 (never twice)", got)
			}
			if w.hub.pushCount() != 0 {
				t.Fatalf("user pushes=%d, want 0", w.hub.pushCount())
			}
		})
	})

	t.Run("first_seen_past_24h_reminds_once_and_dedups_restart", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			w := newPendingReviewWorld(t, rewoundChat, 25*time.Hour, 24)
			w.runLife(25*time.Hour, nil)
			if got := countReviewNudgesTo(w.base, rewoundChat); got != 1 {
				t.Fatalf("first seen at 25h: main nudges=%d, want 1", got)
			}
			time.Sleep(2 * time.Hour) // sleep-ok: synctest virtual clock
			w.runLife(27*time.Hour, nil)
			if got := countReviewNudgesTo(w.base, rewoundChat); got != 1 {
				t.Fatalf("after restart at 27h: main nudges=%d, want 1", got)
			}
		})
	})
}

func TestPendingReviewSLAOffSuppressesAllRemindersAndNeverNeedsYou(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const lead = "lead-conv"
		w := newPendingReviewWorld(t, lead, 3*time.Hour, 0)
		w.runLife(3*time.Hour, func(svc *assistant.Service) {
			views, counts := getTodosProjection(t, svc)
			if views["todo_pr"].Section != assistantwire.TodoListSectionWorking || counts.NeedsYou != 0 {
				t.Fatalf("SLA=0 at 3h: view=%+v counts=%+v, want working/needs_you=0", views["todo_pr"], counts)
			}
		})
		time.Sleep(25 * time.Hour) // sleep-ok: synctest virtual clock
		w.runLife(28*time.Hour, func(svc *assistant.Service) {
			views, counts := getTodosProjection(t, svc)
			if views["todo_pr"].Section != assistantwire.TodoListSectionWorking || counts.NeedsYou != 0 {
				t.Fatalf("SLA=0 at 28h: view=%+v counts=%+v, want working/needs_you=0", views["todo_pr"], counts)
			}
		})
		if gotLead, gotMain := countReviewNudgesTo(w.base, lead), countReviewNudgesTo(w.base, rewoundChat); gotLead != 0 || gotMain != 0 {
			t.Fatalf("SLA=0 emitted nudges: lead=%d main=%d, want 0 and 0", gotLead, gotMain)
		}
		if w.hub.pushCount() != 0 {
			t.Fatalf("SLA=0 user pushes=%d, want 0", w.hub.pushCount())
		}
	})
}

func TestPendingReviewSLACustom12hAndRealDecisionUnaffected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const lead = "lead-conv"
		w := newPendingReviewWorld(t, lead, 13*time.Hour, 12)
		// Also seed a second task with a real unanswered needs_user review.
		now := time.Now().UTC()
		w.st.todos = append(w.st.todos, db.TodoRow{
			ID: "todo_dec", Title: "Approve production rollout", Origin: rewoundChat,
			CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour),
		})
		w.st.supervision = append(w.st.supervision, db.TodoSupervisionRow{
			TodoID: "todo_dec", Supervisor: rewoundChat, SupervisorSource: "plan",
			State: "needs_user", UpdatedAt: now.Add(-time.Hour),
		})

		w.runLife(13*time.Hour, func(svc *assistant.Service) {
			views, counts := getTodosProjection(t, svc)
			if views["todo_pr"].Section != assistantwire.TodoListSectionWorking {
				t.Fatalf("SLA=12 at 13h pending_review section=%q, want working", views["todo_pr"].Section)
			}
			if views["todo_dec"].Section != assistantwire.TodoListSectionNeedsYou {
				t.Fatalf("real needs_user decision section=%q, want needs_you", views["todo_dec"].Section)
			}
			if counts.NeedsYou != 1 {
				t.Fatalf("counts.NeedsYou=%d, want 1 (only real decision)", counts.NeedsYou)
			}
		})
		if gotMain := countReviewNudgesTo(w.base, rewoundChat); gotMain != 1 {
			t.Fatalf("SLA=12 at 13h: main nudges=%d, want 1", gotMain)
		}
		if w.hub.pushCount() != 0 {
			t.Fatalf("SLA=12 user pushes=%d, want 0", w.hub.pushCount())
		}
	})
}
