package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type busyRefusalPayload struct {
	Delivered            string                         `json:"delivered"`
	Reason               assistantwire.BusyReason       `json:"reason"`
	BackgroundTasks      []proto.BlockingBackgroundTask `json:"background_tasks"`
	BackgroundTasksCount int                            `json:"background_tasks_count"`
}

func decodeBusyRefusal(t *testing.T, err error) (*rpc.Error, busyRefusalPayload) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want *rpc.Error", err)
	}
	if re.Code != assistantwire.CodeConversationBusy {
		t.Fatalf("code = %q, want %q", re.Code, assistantwire.CodeConversationBusy)
	}
	var payload busyRefusalPayload
	if err := json.Unmarshal(re.Data, &payload); err != nil {
		t.Fatalf("unmarshal refusal data %s: %v", re.Data, err)
	}
	if payload.Delivered != sessionexec.DeliveredNone {
		t.Fatalf("delivered = %q, want %q", payload.Delivered, sessionexec.DeliveredNone)
	}
	return re, payload
}

func TestBusyRefusalDistinguishesBackgroundTasksTurnAndCompacting(t *testing.T) {
	started := time.Now().UTC().Add(-15 * time.Minute).Truncate(time.Second)
	longDesc := strings.Repeat("build-step-", 12) + "tail"

	t.Run("background_tasks_only", func(t *testing.T) {
		p := NewProcess(agentexec.ProcessStart{}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
		running, _ := json.Marshal([]map[string]any{
			{"task_id": "t1", "task_type": "shell", "description": longDesc, "started_at": started},
			{"task_id": "t2", "task_type": "monitor", "description": "tail server logs", "started_at": started.Add(5 * time.Minute)},
		})
		snapshot := NewTaskSnapshot(running)
		p.Observe(snapshot, false, false)
		if _, _, err := snapshot.Outcome(); err != nil {
			t.Fatalf("task snapshot: %v", err)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			ctx := i18n.With(context.Background(), lang)
			re, payload := decodeBusyRefusal(t, BusyRefusal(ctx, p, "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks"))
			if payload.Reason != assistantwire.BusyReasonBackgroundTasks {
				t.Fatalf("lang=%s reason=%q, want %q", lang, payload.Reason, assistantwire.BusyReasonBackgroundTasks)
			}
			if payload.BackgroundTasksCount != 2 || len(payload.BackgroundTasks) != 2 {
				t.Fatalf("lang=%s tasks=%+v count=%d, want 2", lang, payload.BackgroundTasks, payload.BackgroundTasksCount)
			}
			if utf8.RuneCountInString(payload.BackgroundTasks[0].Description) > subagentlife.BlockingDescRunes {
				t.Fatalf("description not truncated: len=%d %q", utf8.RuneCountInString(payload.BackgroundTasks[0].Description), payload.BackgroundTasks[0].Description)
			}
			if !strings.HasSuffix(payload.BackgroundTasks[0].Description, "…") {
				t.Fatalf("truncated description missing ellipsis: %q", payload.BackgroundTasks[0].Description)
			}
			if !payload.BackgroundTasks[0].StartedAt.Equal(started) {
				t.Fatalf("started_at = %v, want %v", payload.BackgroundTasks[0].StartedAt, started)
			}
			if !strings.Contains(re.Message, "tail server logs") || !strings.Contains(re.Message, "2") {
				t.Fatalf("lang=%s message %q should name task count and descriptions", lang, re.Message)
			}
		}
	})

	t.Run("turn_running_overrides_background_tasks", func(t *testing.T) {
		p := NewProcess(agentexec.ProcessStart{}, agentexec.ProcessRun{Busy: true, Tasks: []string{"tail server logs"}}, modelswitch.Execution{}, nil)
		re, payload := decodeBusyRefusal(t, BusyRefusal(i18n.With(context.Background(), i18n.En), p, "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks"))
		if payload.Reason != assistantwire.BusyReasonTurn {
			t.Fatalf("reason = %q, want %q", payload.Reason, assistantwire.BusyReasonTurn)
		}
		if len(payload.BackgroundTasks) != 0 || payload.BackgroundTasksCount != 0 {
			t.Fatalf("turn-running refusal should not report background_tasks: %+v", payload)
		}
		if want := i18n.T(i18n.En, "rpc-errors.assistant_categories_busy"); re.Message != want {
			t.Fatalf("message = %q, want %q", re.Message, want)
		}
	})

	t.Run("compacting_only", func(t *testing.T) {
		p := NewProcess(agentexec.ProcessStart{}, agentexec.ProcessRun{Tasks: []string{"tail server logs"}}, modelswitch.Execution{}, nil)
		p.CompactionAsked("", time.Now())
		_, payload := decodeBusyRefusal(t, BusyRefusal(i18n.With(context.Background(), i18n.En), p, "rpc-errors.assistant_categories_busy", "rpc-errors.assistant_categories_background_tasks"))
		if payload.Reason != assistantwire.BusyReasonCompacting {
			t.Fatalf("reason = %q, want %q", payload.Reason, assistantwire.BusyReasonCompacting)
		}
		if len(payload.BackgroundTasks) != 0 {
			t.Fatalf("compacting refusal should not report background_tasks: %+v", payload)
		}
	})
}
