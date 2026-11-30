package assistantwire

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/wireids"
)

func TestConversationTopicRoutes(t *testing.T) {
	for _, route := range []string{
		"GET /api/v1/assistant/conversations/{id}/topics",
		"POST /api/v1/assistant/conversations/{id}/topics/refresh",
		"POST /api/v1/assistant/conversations/{id}/topics/items",
		"PATCH /api/v1/assistant/conversations/{id}/topics/items/{item_id}",
	} {
		if !slices.Contains(Routes, route) {
			t.Errorf("Routes does not include %q", route)
		}
	}
}

func TestConversationTopicsEventWire(t *testing.T) {
	raw, err := json.Marshal(ConversationTopicsEvent{Conversation: wireids.ConversationID("conversation-a"), Type: ConversationTopicsChanged, Version: 3})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"conversation":"conversation-a","type":"conversation_topics","version":3}`; string(raw) != want {
		t.Fatalf("event = %s, want %s", raw, want)
	}
}

func TestConversationTopicsReadKeepsUnknownDistinctFromZero(t *testing.T) {
	read := ConversationTopicsRead{Capability: ConversationTopicsUnavailable, Labels: ConversationTopicLabels{NeedsAction: "Needs action"}}
	raw, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if _, exists := got["counts"]; exists {
		t.Fatal("an unavailable projection must not serialize a zero count")
	}
	if got["capability"] != "unavailable" {
		t.Fatalf("capability = %v", got["capability"])
	}
}
