package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var reversibleLabIDs = []string{
	"todo_detail_layout", "verify_drawer", "review_report", "sidebar_keep_place", "code_projects", "sidebar_main_tasks",
	"todos_v2", "timeline_highlights", "agents_highlights", "settings_v2", "visual_answers_density", "intelligent_ui_v1",
}

func TestLabsProfileOptionalValuesAndConflict(t *testing.T) {
	hub := newFakeHub().withMachine()
	s := newServiceOn(t, hub, &memStore{})
	request := func(method, role, manager, body string, status int) map[string]json.RawMessage {
		t.Helper()
		w, _ := permissionSettingsRequest(t, s, method, "/api/v1/assistant", manager, role, body)
		if w.Code != status {
			t.Fatalf("%s %s: status %d, want %d: %s", method, body, w.Code, status, w.Body)
		}
		var view map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	manager := s.managerIdentity()
	view := request(http.MethodGet, "full", manager, "", http.StatusOK)
	for _, id := range reversibleLabIDs[:6] {
		if string(view[id]) != "null" {
			t.Fatalf("fresh %s must advertise support without a saved choice, got %s", id, view[id])
		}
		on := fmt.Sprintf(`{%q:true,"expected_ui_labs":{%q:null}}`, id, id)
		off := fmt.Sprintf(`{%q:false,"expected_ui_labs":{%q:true}}`, id, id)
		if got := request(http.MethodPut, "full", manager, on, http.StatusOK)[id]; string(got) != "true" {
			t.Fatalf("%s was not saved: %s", id, got)
		}
		request(http.MethodPut, "full", manager, on, http.StatusConflict)
		if got := request(http.MethodPut, "full", manager, off, http.StatusOK)[id]; string(got) != "false" {
			t.Fatalf("%s must retain explicit false: %s", id, got)
		}
	}
	if string(view["auto_approve_reversible_settings"]) != "false" || view["terminal_renderer"] != nil {
		t.Fatalf("unexpected default autonomy or terminal renderer on hub")
	}
	request(http.MethodPut, "read", manager, `{"auto_approve_reversible_settings":true}`, http.StatusForbidden)
	request(http.MethodPut, "full", "", `{"auto_approve_reversible_settings":true}`, http.StatusBadRequest)
	if got := request(http.MethodPut, "full", manager, `{"auto_approve_reversible_settings":true}`, http.StatusOK)["auto_approve_reversible_settings"]; string(got) != "true" {
		t.Fatalf("owner setting was not saved: %s", got)
	}
	if !slices.Contains(hub.events, string(assistantwire.SettingsChangedEventType)) {
		t.Fatal("settings changes were not broadcast")
	}
}

func TestLabsToolCatalogAndReversibleRestore(t *testing.T) {
	s, st := newReversibleSettingService(t, false)
	ctx := t.Context()
	_, _ = permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", `{"auto_approve_reversible_settings":true}`)
	list := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "conv1",
		Arguments: json.RawMessage(`{"action":"list","category":"labs"}`)})
	catalog := reversibleResultText(list)
	all := append(slices.Clone(reversibleLabIDs), "visual_answers_lane2b", "tasks_kernel")
	if list.IsError || strings.Count(catalog, "- labs.") != len(all) ||
		strings.Contains(catalog, "terminal_renderer") || strings.Contains(catalog, autoApproveReversibleSettingsKey) {
		t.Fatalf("Labs catalog: %s", catalog)
	}
	hub := s.hub.(*fakeHub)
	for _, id := range all {
		key := "labs." + id
		value, before, effective, tier, reversible := "true", "null", "false", 1, true
		switch id {
		case "todos_v2":
			value, effective = "false", "true"
		case "visual_answers_density":
			value, before, effective = `"compact"`, `""`, `"auto"`
		case "visual_answers_lane2b", "tasks_kernel":
			tier, reversible = 2, false
		}
		want := fmt.Sprintf("Current: %s. Default: %s. Tier: %d. Reversible: %t.", effective, effective, tier, reversible)
		line := slices.IndexFunc(strings.Split(catalog, "\n"), func(line string) bool {
			return strings.HasPrefix(line, "- "+key+" ")
		})
		if line < 0 || !strings.Contains(strings.Split(catalog, "\n")[line], want) {
			t.Fatalf("%s: missing %s in %s", key, want, catalog)
		}
		get := callReversibleSettingAction(ctx, s, "get", key, "null", "conv1")
		if get.IsError || reversibleResultText(get) != want {
			t.Fatalf("%s get: %s", key, reversibleResultText(get))
		}
		if !reversible {
			continue
		}
		priorEvents := len(hub.events)
		priorRecords := len(reversibleRecords(st))
		requireAutomaticReversibleSet(t, s, key, value)
		records := reversibleRecords(st)
		if len(records) != priorRecords+1 || !slices.Contains(hub.events[priorEvents:], string(assistantwire.SettingsChangedEventType)) {
			t.Fatalf("%s did not publish after its audited save", key)
		}
		record := records[len(records)-1]
		restore := requireReversibleRestore(t, record)
		requireReversibleOutcome(t, record, "saved")
		if restore.Arguments.Key != key || string(restore.Arguments.Value) != before ||
			!strings.Contains(string(record.Interaction.ToolInput), `"card_skipped":true`) ||
			record.Resolution.AnsweredBy != proto.AnsweredByAssistant {
			t.Fatalf("%s: wrong audit or restore value: %s", key, record.Interaction.ToolInput)
		}
		requireAutomaticReversibleSet(t, s, key, string(restore.Arguments.Value))
		get = callReversibleSettingAction(ctx, s, "get", key, "null", "conv1")
		if get.IsError || reversibleResultText(get) != want {
			t.Fatalf("%s after restore: %s", key, reversibleResultText(get))
		}
	}
}

func TestLabsToolConfirmationBoundaries(t *testing.T) {
	s, st := newReversibleSettingService(t, false)
	requireReversibleApproval(t, s, "labs.verify_drawer", "true", false)
	requireReversibleApproval(t, s, autoApproveReversibleSettingsKey, "true", false)
	if s.autoApproveReversibleSettings(t.Context(), s.settings(t.Context())) {
		t.Fatal("denied card enabled automatic settings changes")
	}
	requireReversibleApproval(t, s, autoApproveReversibleSettingsKey, "true", true)
	for _, key := range []string{"labs.visual_answers_lane2b", "labs.tasks_kernel"} {
		card := requireReversibleApproval(t, s, key, "true", true)
		if card.DecisionClass != proto.DecisionInPerson {
			t.Fatalf("%s confirmation class = %s", key, card.DecisionClass)
		}
	}
	requireReversibleApproval(t, s, autoApproveReversibleSettingsKey, "false", true)
	requireReversibleApproval(t, s, "labs.verify_drawer", "true", true)
	if len(reversibleRecords(st)) != 0 {
		t.Fatal("a user-confirmed settings change was recorded as automatic")
	}
}

func TestLabsAutomaticSaveRejectsConcurrentChanges(t *testing.T) {
	for _, patch := range []string{`{"verify_drawer":false}`, `{"auto_approve_reversible_settings":false}`} {
		t.Run(patch, func(t *testing.T) {
			s, st := newReversibleSettingService(t, true)
			st.resolvedInsertGate = make(chan struct{})
			st.resolvedInsertStarted = make(chan struct{})
			result := make(chan proto.ToolResult, 1)
			go func() { result <- callReversibleSetting(t.Context(), s, "labs.verify_drawer", "true") }()
			select {
			case <-st.resolvedInsertStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("automatic history write did not start")
			}
			response, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", patch)
			close(st.resolvedInsertGate)
			if response.Code != http.StatusOK {
				t.Fatalf("concurrent profile write: %s", response.Body)
			}
			select {
			case r := <-result:
				if !r.IsError || !strings.Contains(reversibleResultText(r), "stale") {
					t.Fatalf("expected stale save: %s", reversibleResultText(r))
				}
			case <-time.After(5 * time.Second):
				t.Fatal("automatic settings write did not finish")
			}
			if saved := s.settings(t.Context()).VerifyDrawer; saved != nil && *saved {
				t.Fatal("stale write enabled the lab")
			}
			records := reversibleRecords(st)
			if len(records) != 1 {
				t.Fatalf("history records = %d, want one", len(records))
			}
			requireReversibleOutcome(t, records[0], "not_saved")
		})
	}
}
