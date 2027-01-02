package sessionops_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

type b2BusyPayload struct {
	Delivered            string                         `json:"delivered"`
	Reason               assistantwire.BusyReason       `json:"reason"`
	BackgroundTasks      []proto.BlockingBackgroundTask `json:"background_tasks"`
	BackgroundTasksCount int                            `json:"background_tasks_count"`
}

func b2DecodeBusy(t *testing.T, rep reply) b2BusyPayload {
	t.Helper()
	if rep.code != assistantwire.CodeConversationBusy {
		t.Fatalf("code = %q, want %q (%+v)", rep.code, assistantwire.CodeConversationBusy, rep)
	}
	var payload b2BusyPayload
	if err := json.Unmarshal([]byte(rep.data), &payload); err != nil {
		t.Fatalf("unmarshal refusal data %q: %v", rep.data, err)
	}
	if payload.Delivered != sessionexec.DeliveredNone {
		t.Fatalf("delivered = %q, want %q", payload.Delivered, sessionexec.DeliveredNone)
	}
	return payload
}

func TestAgyBackgroundRefusalAndStop(t *testing.T) {
	const convRow = "agy-11111111-2222-3333-4444-555555555555"
	n, rp := assistantRuntime(t, "agy", "agy", map[string]bool{"queue_send_now": true}, nil)
	cwd := runtimeHomeDir()
	list := func(status string) {
		bg := []map[string]any{{
			"id": "task-1", "kind": "shell", "command": "make check",
			"started_at": time.Now().UTC().Format(time.RFC3339),
		}}
		rp.conn.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{
			"session_id":   convRow,
			"cwd":          cwd,
			"status":       status,
			"title":        "Stopped conversation",
			"updated_at":   time.Now().UTC().Format(time.RFC3339Nano),
			"background":   bg,
			"capabilities": map[string]any{"read": true, "send": true, "a2a_wake_on_send": true},
		}}})
		n.untilRow("row "+status, convRow, func(s proto.Session) bool {
			return s.SessionID == convRow && s.Status == status && len(s.Background) == 1
		})
	}
	list(proto.StatusDone)

	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.queue.send_now" {
			return nil, &rpc.Error{Code: "busy", Message: "Antigravity session is busy", Data: json.RawMessage(`{"delivered":"none","reason":"background_tasks","retryable":true}`)}
		}
		return map[string]any{"ok": true}, nil
	})
	rep := n.call("session.queue.send_now", map[string]any{"session_id": convRow})
	p := b2DecodeBusy(t, rep)
	if p.Reason != assistantwire.BusyReasonBackgroundTasks || p.BackgroundTasksCount != 1 ||
		p.BackgroundTasks[0].Description != "make check" || !strings.Contains(rep.message, "make check") {
		t.Fatalf("refusal %q %+v, want the background task named", rep.message, p)
	}

	rp.setAnswer(nil)
	stopped := n.call(assistantwire.DeviceAssistantStopBackgroundTasks, map[string]any{"session_id": convRow})
	if stopped.result == "" {
		t.Fatalf("stop background tasks failed: %+v", stopped)
	}
	var stopResult struct {
		StoppedTasks []string `json:"stopped_tasks"`
	}
	if err := json.Unmarshal([]byte(stopped.result), &stopResult); err != nil {
		t.Fatal(err)
	}
	if len(stopResult.StoppedTasks) != 1 || stopResult.StoppedTasks[0] != "make check" {
		t.Fatalf("stop = %+v", stopResult.StoppedTasks)
	}
	if sends := rp.conn.asked("session.queue.send_now"); len(sends) != 2 ||
		strings.Contains(sends[0], `"stop_background":true`) || !strings.Contains(sends[1], `"stop_background":true`) {
		t.Fatalf("send_now calls = %s", sends)
	}

	list(proto.StatusWorking)
	rep = n.call(assistantwire.DeviceAssistantStopBackgroundTasks, map[string]any{"session_id": convRow})
	p = b2DecodeBusy(t, rep)
	if p.Reason != assistantwire.BusyReasonTurn || len(rp.conn.asked("session.queue.send_now")) != 2 {
		t.Fatalf("stop during a turn = %+v", p)
	}
}
