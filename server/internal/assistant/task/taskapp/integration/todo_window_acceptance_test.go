package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type acceptanceReadFault struct{ *windowStore }

func (s acceptanceReadFault) TodoGroup(ctx context.Context, id string) ([]string, error) {
	if id == "retry_unknown" || id == "remind_unknown" {
		return nil, errors.New("temporary task read failure")
	}
	return s.windowStore.TodoGroup(ctx, id)
}

// Each loop visits the unavailable task before its missing control in a
// sorted sweep. Wait for both control deletions to be durable before reading.
func TestTodoWindowAcceptanceReadFailure(t *testing.T) {
	st := acceptanceReadFault{newWindowStore(t)}
	ctx := t.Context()
	now := time.Now().UTC()
	asks := map[string]any{}
	for _, suffix := range []string{"unknown", "verified_missing"} {
		asks["retry_"+suffix] = map[string]any{"asked_at": now.Add(-time.Minute), "changed": "Example result", "how": "Check the report"}
		asks["remind_"+suffix] = map[string]any{"asked_at": now.Add(-48 * time.Hour), "message_id": "sample_card", "changed": "Example result", "how": "Check the report"}
	}
	mustSeedSetting(t, st.PutSetting(ctx, "assistant.acceptance", asks))
	mustSeedSetting(t, st.PutSetting(ctx, schedule.TasksKey, []schedule.Task{{ID: "morning", Title: "Morning briefing", Enabled: true, Repeat: schedule.RepeatDaily, Time: "00:00"}}))
	hub := newStopGateHub(t)
	hub.hookMu.Lock()
	hub.onAppCall = func(ctx context.Context, call assistant.AppCall) (bool, json.RawMessage, error) {
		if call.AppID == assistantwire.AppFeishu && call.Method == assistantwire.FeishuStatusGet {
			return true, feishuReadyStatusJSON(), nil
		}
		return false, nil, nil
	}
	hub.hookMu.Unlock()
	svc := newStopGateService(t, hub, st, &testTaskTimings{AcceptTick: 20 * time.Millisecond}, nil)
	stop, stopped, _ := startBusHubRun(t, svc, helloHub(t))
	defer stop()
	read := func() map[string]json.RawMessage {
		t.Helper()
		var saved map[string]json.RawMessage
		if ok, err := st.Setting(ctx, "assistant.acceptance", &saved); !ok || err != nil {
			t.Fatal("missing acceptance book", err)
		}
		return saved
	}
	waitUntil(t, "retry and reminder missing controls", func() bool {
		saved := read()
		return saved["retry_verified_missing"] == nil && saved["remind_verified_missing"] == nil
	})
	stop()
	waitChan(t, "manager stop", 8*time.Second, stopped)
	saved := read()
	if len(saved) != 2 || saved["retry_unknown"] == nil || saved["remind_unknown"] == nil {
		t.Fatal("unavailable tasks lost acceptance cards")
	}
}
