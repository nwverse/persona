package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type deadlineWatchHub struct {
	*waitUntilIntegrationHub
	noticeMu sync.Mutex
	notices  []string
}

func (h *deadlineWatchHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.DeviceSessionSend, assistantwire.DeviceSessionSendOnce, assistantwire.DeviceAssistantSend:
		var m struct {
			Session string `json:"session_id"`
			Text    string `json:"text"`
		}
		if raw, err := json.Marshal(p.Params); err == nil {
			_ = json.Unmarshal(raw, &m)
		}
		if m.Session == "lead0001" {
			h.noticeMu.Lock()
			h.notices = append(h.notices, m.Text)
			h.noticeMu.Unlock()
			return json.RawMessage(`{"ok":true,"queued":true,"queued_durable":true}`), nil
		}
	}
	return h.waitUntilIntegrationHub.DeviceCall(ctx, p)
}

func (h *deadlineWatchHub) parkedDueCount() int {
	h.noticeMu.Lock()
	defer h.noticeMu.Unlock()
	n := 0
	for _, msg := range h.notices {
		if strings.Contains(msg, "parked_due") {
			n++
		}
	}
	return n
}

type deadlineWatchDevices struct {
	*waitUntilDevices
	h *deadlineWatchHub
}

func (d *deadlineWatchDevices) CallNode(ctx context.Context, machine, method string, args json.RawMessage) (json.RawMessage, error) {
	return d.h.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: args})
}

func getTodoWaitState(t *testing.T, svc *assistant.Service, todoID string) todobook.Todo {
	t.Helper()
	code, body := resumeHTTPJSON(t, svc, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []todobook.Todo `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("unmarshal todos: %v", err)
	}
	for _, td := range list.Todos {
		if td.ID == todoID {
			return td
		}
	}
	t.Fatalf("todo %s not found", todoID)
	return todobook.Todo{}
}

func TestReportedFractionalSecondWaitDeadlineParksAndWakes(t *testing.T) {
	for _, tc := range []struct {
		name         string
		rawTS        string
		wantDeadline time.Time
		lateBackfill bool
	}{
		{
			name:         "zero milliseconds UTC",
			rawTS:        "2000-01-02T18:21:30.000Z",
			wantDeadline: time.Date(2000, 1, 2, 18, 21, 30, 0, time.UTC),
		},
		{
			name:         "non-zero milliseconds UTC",
			rawTS:        "2000-01-02T18:21:30.123Z",
			wantDeadline: time.Date(2000, 1, 2, 18, 21, 30, 123_000_000, time.UTC),
		},
		{
			name:         "non-zero milliseconds late backfill",
			rawTS:        "2000-01-02T18:21:30.123Z",
			wantDeadline: time.Date(2000, 1, 2, 18, 21, 30, 123_000_000, time.UTC),
			lateBackfill: true,
		},
		{
			name:         "non-zero milliseconds with timezone offset",
			rawTS:        "2000-01-02T18:21:30.123+08:00",
			wantDeadline: time.Date(2000, 1, 2, 10, 21, 30, 123_000_000, time.UTC),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t.Cleanup(assistant.SetSuperviseTimings(time.Second, time.Second, time.Second))
				advanceWaitClock(21 * time.Hour) // 2000-01-01T21:00:00Z
				baseNow := time.Now().UTC()
				misreadAt := time.Date(2000, 1, 1, 21, 30, 0, 0, time.UTC)

				svc, hub, st, todoID := setupWaitUntilEnv(t)
				hub.setSessions("box",
					proto.Session{SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, PaneID: "%1", Cwd: "/code/app", UpdatedAt: baseNow},
				)
				reason := "Wait until " + tc.rawTS + " for the observation window"
				raw, err := json.Marshal(map[string]any{"kind": "blocked", "text": reason})
				if err != nil {
					t.Fatal(err)
				}
				if res := callAgentTool(t, svc, "box", "wrk00001", "report_to_supervisor", raw); res.IsError {
					t.Fatalf("report_to_supervisor: %+v", res.Content)
				}
				got := getTodoWaitState(t, svc, todoID)
				if got.WaitState == nil || got.WaitState.WaitingOn != assistantwire.WaitDate || !got.WaitState.Until.Equal(tc.wantDeadline) {
					t.Fatalf("persisted wait = %+v, want WaitDate until %v", got.WaitState, tc.wantDeadline)
				}
				svc.Close()

				// Worker settles after reporting; start a fresh service with watch hub to exercise automatic closeout parking and waking.
				advanceWaitClock(time.Minute)
				stoppedAt := time.Now().UTC()
				hub.setSessions("box",
					proto.Session{SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateIdle, PaneID: "%1", Cwd: "/code/app", UpdatedAt: stoppedAt},
				)
				if tc.lateBackfill {
					// Advance within 30s of the deadline (< ParkMin) before backfill runs.
					advanceWaitClock(tc.wantDeadline.Sub(time.Now().UTC()) - 30*time.Second)
				}
				watchHub := &deadlineWatchHub{waitUntilIntegrationHub: hub}
				runProbe := func(window time.Duration) {
					t.Helper()
					runSvc := newService(assistant.Options{
						Hub:     watchHub,
						Devices: &deadlineWatchDevices{newWaitUntilDevices(hub), watchHub},
						Store:   func() assistant.Store { return st },
						Logf:    safeTestLogf(t),
					})
					ctx, cancel := context.WithCancel(t.Context())
					done := make(chan struct{})
					go func() { defer close(done); runSvc.Run(ctx) }()
					advanceWaitClock(window)
					cancel()
					<-done
					runSvc.Close()
				}

				runProbe(5 * time.Second)
				row, reviews := readStoredSupervision(t, st, todoID)
				if row.State != "parked" || len(reviews) == 0 || !reviews[len(reviews)-1].Until.Equal(tc.wantDeadline) {
					t.Fatalf("stored supervision = state=%q reviews=%+v, want parked until %v", row.State, reviews, tc.wantDeadline)
				}
				if !tc.lateBackfill {
					// Passing the old misread clock (21:30Z) must NOT wake the supervisor.
					if d := misreadAt.Add(time.Minute).Sub(time.Now().UTC()); d > 0 {
						advanceWaitClock(d)
					}
					runProbe(5 * time.Second)
					if n := watchHub.parkedDueCount(); n != 0 {
						t.Fatalf("premature parked_due at misread clock %v: got %d notices, want 0", misreadAt, n)
					}
				}
				// Still silent right before the true deadline.
				if d := tc.wantDeadline.Add(-10 * time.Second).Sub(time.Now().UTC()); d > 0 {
					advanceWaitClock(d)
				}
				runProbe(5 * time.Second)
				if n := watchHub.parkedDueCount(); n != 0 {
					t.Fatalf("early parked_due before %v: got %d notices, want 0", tc.wantDeadline, n)
				}
				// Wakes once the true deadline arrives.
				if d := tc.wantDeadline.Sub(time.Now().UTC()); d > 0 {
					advanceWaitClock(d)
				}
				runProbe(5 * time.Second)
				if n := watchHub.parkedDueCount(); n != 1 {
					t.Fatalf("parked_due after %v: got %d notices, want 1", tc.wantDeadline, n)
				}
			})
		})
	}

	t.Run("structured wait_state takes precedence over prose timestamp", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			advanceWaitClock(21 * time.Hour)
			baseNow := time.Now().UTC()
			structuredUntil := time.Date(2000, 1, 3, 12, 0, 0, 250_000_000, time.UTC)

			svc, hub, _, todoID := setupWaitUntilEnv(t)
			defer svc.Close()
			hub.setSessions("box",
				proto.Session{SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, PaneID: "%1", Cwd: "/code/app", UpdatedAt: baseNow},
			)
			raw, err := json.Marshal(map[string]any{
				"kind": "blocked",
				"text": "Wait until 2000-01-02T18:21:30.000Z for the observation window",
				"wait_state": assistantwire.TaskWaitState{
					WaitingOn: assistantwire.WaitDate,
					Target:    assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetTime, Ref: structuredUntil.Format(time.RFC3339Nano)},
					Reason:    "Wait for structured observation window",
					Until:     structuredUntil,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if res := callAgentTool(t, svc, "box", "wrk00001", "report_to_supervisor", raw); res.IsError {
				t.Fatalf("report_to_supervisor: %+v", res.Content)
			}
			got := getTodoWaitState(t, svc, todoID)
			if got.WaitState == nil || !got.WaitState.Until.Equal(structuredUntil) {
				t.Fatalf("structured wait = %+v, want %v", got.WaitState, structuredUntil)
			}
		})
	})
}
