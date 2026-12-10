//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestViewInvalidUpdateKeepsLastVersion(t *testing.T) {
	s, _, st := newViewService(t)
	ctx := context.Background()
	v := db.AssistantViewRow{ID: "view_example", Conversation: "conversation-a", MachineID: "server", Version: 1, View: json.RawMessage(`{"fallback":"Keep","sections":[]}`)}
	if err := st.CreateAssistantView(ctx, v, db.FeedRow{}); err != nil {
		t.Fatal(err)
	}
	_, err := s.viewsComp().ToolView(ctx, "server", "conversation-a", "view_update", json.RawMessage(`{"id":"view_example","view":{"sections":[]}}`))
	if err == nil {
		t.Fatal("invalid update accepted")
	}
	got, err := st.AssistantView(ctx, v.Conversation, v.ID)
	if err != nil || got.Version != 1 || string(got.View) != string(v.View) {
		t.Fatalf("%+v %v", got, err)
	}
}
