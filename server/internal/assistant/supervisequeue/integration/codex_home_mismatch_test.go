package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func serveFullJSONRequest(t *testing.T, svc *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(assistantwire.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func TestCodexHomeMismatchPausesBackgroundRelayAndResumesOnFixOrRetry(t *testing.T) {
	newFixture := func(t *testing.T) (*assistant.Service, *setupTestStore, *setupTestHub, *fakeClock) {
		t.Helper()
		clock := newFakeClock(time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second))
		st := newSetupTestStore()
		hub := newSetupTestHub(clock)
		hub.sessions = []proto.Session{
			{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
			{SessionID: "conv_codex", MachineID: "server", Assistant: true, Agent: "codex", Status: proto.StatusIdle, Title: "Codex Lead", Launcher: "codex-b"},
			{SessionID: "worker-1", MachineID: "server", Assistant: false, Status: proto.StatusDone, Title: "Worker"},
		}
		hub.launchers = []proto.Launcher{
			{Name: "codex-a", Agent: "codex", Assistant: true, SupervisionPolicy: true},
			{Name: "codex-b", Agent: "codex", Assistant: true, SupervisionPolicy: true},
		}
		hub.setFail("conv_codex", nodeassistant.CodexHomeMismatch(context.Background()))

		now := clock.Now()
		st.todos = []db.TodoRow{{
			ID:        "todo_codex_1",
			Title:     "Fix CODEX_HOME relay pause",
			Origin:    "conv_codex",
			CreatedAt: now.Add(-10 * time.Minute),
			UpdatedAt: now.Add(-5 * time.Minute),
		}}
		st.agents = []db.TodoAgentRow{{
			TodoID:    "todo_codex_1",
			MachineID: "server",
			SessionID: "worker-1",
			Title:     "Worker",
			LinkedAt:  now.Add(-9 * time.Minute),
		}}
		st.supervision = []db.TodoSupervisionRow{{
			TodoID:           "todo_codex_1",
			Supervisor:       "conv_codex",
			SupervisorSource: "explicit",
			DoneWhen:         []string{"Tests pass"},
			State:            "pending_review",
			UpdatedAt:        now.Add(-3 * time.Minute),
		}}
		st.seedSetting("assistant", map[string]any{
			"machine_id":            "server",
			"main":                  "conv_main",
			"leaders":               []string{"conv_codex"},
			"auto_supervision_mode": "all",
			"transient_retry":       false,
		})
		st.seedSetting("assistant.directions", map[string]any{
			"conv_codex": map[string]any{"name": "Codex Lead", "machine_id": "server", "by": "user", "at": now},
		})
		sigRaw, _ := json.Marshal([]map[string]any{{
			"todo":   "todo_codex_1",
			"kind":   "review",
			"to":     "conv_codex",
			"key":    "review-todo_codex_1",
			"detail": "Worker completed task and awaits review",
			"at":     clock.Now().Add(-time.Minute),
		}})
		st.seedSetting(relaySettingKey, map[string]any{
			"queue": map[string]any{
				"conv_codex": []map[string]any{{
					"from":       "supervise",
					"from_title": "Supervision",
					"tool":       "supervise",
					"text":       "Supervision report for todo_codex_1",
					"signals":    string(sigRaw),
					"at":         clock.Now().Add(-time.Minute),
					"queued_at":  clock.Now().Add(-time.Minute),
				}},
			},
		})
		svc := assistant.New(assistant.Options{
			Hub:      hub,
			Store:    func() assistant.Store { return st },
			Modules:  []modapi.Module{},
			RelayNow: clock.Now,
		})
		return svc, st, hub, clock
	}

	t.Run("pauses_repeated_spawns_notifies_once_without_paths_and_resumes_on_launcher_restore", func(t *testing.T) {
		svc, st, hub, clock := newFixture(t)
		ctx := context.Background()
		trigger := func() {
			svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		}

		// Initial drain hits codex_home_mismatch once, leaves no doubt marks, and notifies the owner once.
		trigger()
		waitUntil(t, "first codex_home_mismatch attempt settled", func() bool {
			return hub.attemptCount("conv_codex") == 1
		})
		waitUntil(t, "one-time owner notice recorded", func() bool {
			return len(hub.pushSnapshot()) == 1
		})
		heads := savedQueueHeads(st, "conv_codex")
		if len(heads) != 1 || heads[0]["tried_at"] != nil || heads[0]["doubted_at"] != nil {
			t.Fatalf("expected untried queued supervision message, got %+v", heads)
		}
		notice := hub.pushSnapshot()[0].Notification
		if !strings.Contains(notice.Body, "Codex Lead") ||
			!strings.Contains(strings.ToLower(notice.Body), "original launcher") ||
			!strings.Contains(strings.ToLower(notice.Body), "fresh segment") {
			t.Fatalf("owner notice body %q must name conversation and offer restoring original launcher or starting a fresh segment", notice.Body)
		}
		if strings.Contains(notice.Title+notice.Body, "/") || strings.Contains(notice.Title+notice.Body, "\\") {
			t.Fatalf("owner notice must not leak filesystem paths: title=%q body=%q", notice.Title, notice.Body)
		}

		// Repeated session updates over hours/days must NOT spawn the incompatible launcher again.
		for _, step := range []time.Duration{
			30 * time.Second,
			time.Minute,
			5 * time.Minute,
			time.Hour,
			6 * time.Hour,
			24 * time.Hour,
		} {
			clock.Advance(step)
			trigger()
			trigger()
		}
		if got := hub.attemptCount("conv_codex"); got != 1 {
			t.Fatalf("paused codex_home_mismatch retried in background: attempts=%d, want 1", got)
		}
		if got := len(hub.pushSnapshot()); got != 1 {
			t.Fatalf("owner pushes=%d, want 1", got)
		}

		// Restoring the original launcher clears the pause immediately (even >24h later) and delivers once.
		hub.setFail("conv_codex", nil)
		rec := serveJSONRequest(t, svc, http.MethodPut, "/api/v1/assistant/conversations/conv_codex/model",
			`{"launcher":"codex-a","machine_id":"server"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT model pick to restore launcher failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
		waitUntil(t, "restoring launcher delivers held supervision message once", func() bool {
			return len(hub.deliveredTo("conv_codex")) == 1 && len(savedQueueHeads(st, "conv_codex")) == 0
		})
		if got := hub.attemptCount("conv_codex"); got != 2 {
			t.Fatalf("total attempts=%d, want 2 (1 failed + 1 delivered)", got)
		}
		if got := len(hub.pushSnapshot()); got != 1 {
			t.Fatalf("restoring launcher emitted duplicate push: pushes=%d, want 1", got)
		}
	})

	t.Run("explicit_owner_deliver_retries_once_repauses_if_still_broken_and_delivers_when_fixed", func(t *testing.T) {
		svc, st, hub, clock := newFixture(t)
		ctx := context.Background()
		trigger := func() {
			svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		}

		trigger()
		waitUntil(t, "initial pause settled", func() bool {
			return hub.attemptCount("conv_codex") == 1 && len(hub.pushSnapshot()) == 1
		})

		// Explicit owner retry while mismatch persists: attempts exactly once more, re-pauses, no duplicate push.
		rec := serveFullJSONRequest(t, svc, http.MethodPost, "/api/v1/assistant/conversations/conv_codex/relays/deliver", `{}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("explicit relays/deliver failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
		waitUntil(t, "single explicit retry settled", func() bool {
			return hub.attemptCount("conv_codex") == 2
		})
		clock.Advance(4 * time.Hour)
		trigger()
		trigger()
		if got := hub.attemptCount("conv_codex"); got != 2 {
			t.Fatalf("re-paused conversation kept retrying after explicit retry: attempts=%d, want 2", got)
		}
		if got := len(hub.pushSnapshot()); got != 1 {
			t.Fatalf("explicit retry sent duplicate owner push: pushes=%d, want 1", got)
		}

		// Once the mismatch is resolved on disk, explicit owner retry delivers exactly once.
		hub.setFail("conv_codex", nil)
		rec = serveFullJSONRequest(t, svc, http.MethodPost, "/api/v1/assistant/conversations/conv_codex/relays/deliver", `{}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("explicit relays/deliver after fix failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
		waitUntil(t, "explicit retry delivers held message once", func() bool {
			return len(hub.deliveredTo("conv_codex")) == 1 && len(savedQueueHeads(st, "conv_codex")) == 0
		})
		if got := hub.attemptCount("conv_codex"); got != 3 {
			t.Fatalf("total attempts=%d, want 3", got)
		}
	})

	t.Run("user_spoke_unpauses_held_relay_after_fix", func(t *testing.T) {
		svc, _, hub, clock := newFixture(t)
		ctx := context.Background()
		trigger := func() {
			svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		}

		trigger()
		waitUntil(t, "initial pause settled", func() bool {
			return hub.attemptCount("conv_codex") == 1 && len(hub.pushSnapshot()) == 1
		})

		hub.setFail("conv_codex", nil)
		svc.UserSpoke(ctx, assistant.SessionRef{MachineID: "server", SessionID: "conv_codex"})
		// UserSpoke records wall-clock time.Now(); simulate the owner's turn completing
		// (working -> idle) and advance past ownerPresentFor so the held supervision message drains.
		working := append([]proto.Session(nil), hub.sessions...)
		working[1].Status = proto.StatusWorking
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: working})
		clock.Advance(time.Now().UTC().Sub(clock.Now()) + 3*time.Minute)
		trigger()
		waitUntil(t, "user spoke unpauses and delivers held message once", func() bool {
			return len(hub.deliveredTo("conv_codex")) == 1
		})
		if got := hub.attemptCount("conv_codex"); got != 2 {
			t.Fatalf("total attempts=%d, want 2 (1 failed + 1 delivered)", got)
		}
	})
}
