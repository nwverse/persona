package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

func TestMeetingCompanionBooleanTogglesSupportBatchWrite(t *testing.T) {
	ctx := t.Context()
	hub := newBatchTestHub("en", false, assistant.Device{ID: "server", Online: true})
	store := newDurableBatchMemStore()
	if err := store.PutSetting(ctx, settings.ProfileKey, map[string]any{"main": "main-1", "machine_id": "server"}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})

	const batch = `{"action":"batch","changes":[
		{"action":"set","key":"assistant.meeting_live_explainer","value":true},
		{"action":"set","key":"assistant.meeting_private_ask_enabled","value":false}
	]}`
	done := make(chan proto.ToolResult, 1)
	go func() { done <- callSettingsTool(ctx, s, "main-1", json.RawMessage(batch)) }()

	card := awaitBatchCard(t, hub)
	answerCard(t, ctx, s, card.ID, true)
	got := toolResultText(<-done)
	if !strings.Contains(got, "Applied 2 setting changes") || strings.Contains(got, "requires a separate settings call") {
		t.Fatalf("unexpected batch result: %s", got)
	}

	var saved settings.MeetingCompanionSettings
	found, err := store.Setting(ctx, settings.ProfileKey, &saved)
	if err != nil || !found {
		t.Fatalf("read saved settings: found=%v err=%v", found, err)
	}
	if !settings.MeetingLiveExplainerOn(saved) {
		t.Fatalf("meeting_live_explainer was not applied in batch: %+v", saved)
	}
	if settings.MeetingPrivateAskEnabled(saved) {
		t.Fatalf("meeting_private_ask_enabled=false was not applied in batch: %+v", saved)
	}
}

// The settings of the live explainer and of direct private questions are the recording extension's: with the previous
// writer a client gets none of them, and shows no switch that would do nothing.
func TestCompanionSettingsFollowTheWriter(t *testing.T) {
	if !recordinghost.InBuild(moduleswitch.Set{}) {
		t.Skip("the recording module is not in this build")
	}
	for writer, want := range map[meetingbook.WriterMode]bool{"": false, meetingbook.WriterLegacy: false, meetingbook.WriterCandidate: true} {
		store := newDurableBatchMemStore()
		if err := store.PutSetting(t.Context(), meetingbook.WriterSettingKey, meetingbook.WriterSetting{Mode: writer}); err != nil {
			t.Fatal(err)
		}
		s := newBatchService(t, newBatchTestHub("en", false, assistant.Device{ID: "server", Online: true}), store)
		r := httptest.NewRequest("GET", "/api/v1/assistant", nil)
		r.Header.Set(assistant.RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var top map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &top); w.Code != http.StatusOK || err != nil {
			t.Fatalf("writer %q: %d %v", writer, w.Code, err)
		}
		for _, key := range []string{"meeting_live_explainer", "meeting_live_explainer_context", "meeting_private_ask_enabled", "meeting_private_ask_mode"} {
			if _, ok := top[key]; ok != want {
				t.Errorf("writer %q: %s there: %t", writer, key, ok)
			}
		}
	}
}
