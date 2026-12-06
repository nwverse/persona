package assistant

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestConversationTopicsContextSettingGatesInjection: the topics section and the RecoveryOnly topics entry reach the
// model only while assistant.conversation_topics_context is on (#24589). Unset is off.
func TestConversationTopicsContextSettingGatesInjection(t *testing.T) {
	ctx := context.Background()
	s, _, st := topicContextFixture(t, "English")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	addLogicalTopicBoard(st, "server", "", "main-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "main-chat", ID: "t1", Title: "Finalize travel itinerary", Status: "needs_action", UpdatedAt: now},
	})
	// setSettings refreshes the snapshot, whose language may differ from the fixture's; match either heading.
	hasHeading := func(text string) bool {
		return strings.Contains(text, "Conversation topics") || strings.Contains(text, "当前对话议题")
	}
	live := func() string {
		return s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"}).Text
	}
	recovery := func(id string) string {
		return html.UnescapeString(s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat", RecoveryID: id, RecoveryOnly: true}).Recovery)
	}

	for _, off := range []struct {
		name  string
		value *bool
	}{{"unset", nil}, {"false", new(false)}} {
		t.Run(off.name, func(t *testing.T) {
			setSettings(t, s, func(v *Settings) { v.ConversationTopicsContext = off.value })
			if s.conversationTopicsContextOn(ctx) {
				t.Fatal("setting reads as on")
			}
			if text := live(); hasHeading(text) || strings.Contains(text, "Finalize travel itinerary") {
				t.Fatalf("off: live context carries topics:\n%s", text)
			}
			if _, ok := s.conversationTopicsRecoveryEntry(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"}); ok {
				t.Fatal("off: recovery entry rendered")
			}
			if rec := recovery("chk-off-" + off.name); rec == "" || strings.Contains(rec, "conversation/main-chat/topics") {
				t.Fatalf("off: RecoveryOnly block missing or carries topics:\n%s", rec)
			}
		})
	}

	setSettings(t, s, func(v *Settings) { v.ConversationTopicsContext = new(true) })
	if text := live(); !hasHeading(text) || !strings.Contains(text, "Finalize travel itinerary") {
		t.Fatalf("on: live context lacks topics:\n%s", text)
	}
	if rec := recovery("chk-on"); !strings.Contains(rec, "[state | conversation/main-chat/topics]") {
		t.Fatalf("on: RecoveryOnly block lacks topics:\n%s", rec)
	}
}

func TestConversationTopicsContextSettings(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	ctx := t.Context()
	request := func(method, body string) bool {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/assistant?manager=assistant", strings.NewReader(body)).WithContext(ctx)
		r.Header.Set(RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var profile struct {
			ConversationTopicsContext *bool `json:"conversation_topics_context"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &profile) != nil || profile.ConversationTopicsContext == nil {
			t.Fatalf("%s profile = %d %s", method, w.Code, w.Body.String())
		}
		return *profile.ConversationTopicsContext
	}
	tool := func(args string) proto.ToolResult {
		return s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "c1", Arguments: json.RawMessage(args)})
	}
	get := func(want bool) {
		t.Helper()
		out := tool(`{"action":"get","key":"assistant.conversation_topics_context"}`)
		if out.IsError || len(out.Content) != 1 || out.Content[0].Text != strconv.FormatBool(want) {
			t.Fatalf("persona_settings get = %+v, want %t", out, want)
		}
	}
	if request(http.MethodGet, "") {
		t.Fatal("the switch is on by default")
	}
	get(false)
	if !request(http.MethodPatch, `{"conversation_topics_context":true}`) {
		t.Fatal("PATCH did not enable the switch")
	}
	get(true)
	if !tool(`{"action":"set","key":"assistant.conversation_topics_context","value":null}`).IsError {
		t.Fatal("persona_settings accepted null as a boolean")
	}

	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- tool(`{"action":"set","key":"assistant.conversation_topics_context","value":false}`)
	}()
	card, ok := awaitCard(s)
	if !ok || !strings.Contains(string(card.ToolInput), conversationTopicsContextKey) {
		t.Fatal("persona_settings did not ask the owner to approve the change")
	}
	if !request(http.MethodGet, "") {
		t.Fatal("setting changed before approval")
	}
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-done:
		if out.IsError {
			t.Fatalf("approved persona_settings set = %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("persona_settings did not finish after approval")
	}
	get(false)
	var saved Settings
	if _, err := s.store().Setting(ctx, settingsKey, &saved); err != nil || saved.ConversationTopicsContext == nil || *saved.ConversationTopicsContext {
		t.Fatalf("approved false value was not persisted: %v", err)
	}
}
