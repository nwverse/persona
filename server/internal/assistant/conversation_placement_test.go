//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

func TestConversationPlacementRoute(t *testing.T) {
	ctx := context.Background()
	s, _ := directionRouteEnv(t, "lark-agent-1", "larkx-1", "feishu-1", "user-1", "lead-1", "archived-lark")
	s.noteOrigin(ctx, "lark-agent-1", convOrigin{MachineID: "server", Origin: OriginLarkAgent, Ref: "ext-lark"})
	s.noteOrigin(ctx, "larkx-1", convOrigin{MachineID: "server", Origin: OriginChannel, Ref: "larkx"})
	s.noteOrigin(ctx, "feishu-1", convOrigin{MachineID: "server", Origin: OriginChannel, Ref: channel.Feishu})
	s.noteOrigin(ctx, "user-1", convOrigin{MachineID: "server", Origin: OriginUser})
	s.noteOrigin(ctx, "lead-1", convOrigin{MachineID: "server", Origin: OriginLarkAgent})
	s.noteOrigin(ctx, "archived-lark", convOrigin{MachineID: "server", Origin: OriginLarkAgent})

	// Pin lark-agent-1 and make lead-1 a direction before testing placement.
	if _, err := s.updateProfile(ctx, func(v *Settings, _ settings.ProfileEdit) error {
		v.Leaders = []string{"lead-1"}
		v.PinnedConversations = []assistantwire.ConversationPin{{ConversationID: "lark-agent-1", MachineID: "server"}}
		return nil
	}, profileEditOptions{}); err != nil {
		t.Fatal(err)
	}
	if code, _ := doRoute(t, s, http.MethodPost, "/api/v1/assistant/conversations/archived-lark/archive", "", ""); code != http.StatusOK {
		t.Fatalf("archive setup status = %d, want 200", code)
	}

	// Read-only and extension callers are rejected.
	if code, _ := doRoute(t, s, http.MethodPut, "/api/v1/assistant/conversations/lark-agent-1/placement", `{"placement":"agents"}`, "readonly"); code != http.StatusForbidden {
		t.Fatalf("readonly caller status = %d, want 403", code)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/conversations/lark-agent-1/placement", strings.NewReader(`{"placement":"agents"}`))
	req.Header.Set(assistantwire.ExtensionHeader, "some-ext")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("extension caller status = %d, want 403", rec.Code)
	}

	// Invalid placement is rejected with 400.
	if code, _ := doRoute(t, s, http.MethodPut, "/api/v1/assistant/conversations/lark-agent-1/placement", `{"placement":"elsewhere"}`, ""); code != http.StatusBadRequest {
		t.Fatalf("invalid placement status = %d, want 400", code)
	}

	// Non-Lark user chat is ineligible.
	if code, out := doRoute(t, s, http.MethodPut, "/api/v1/assistant/conversations/user-1/placement", `{"placement":"agents"}`, ""); code != http.StatusConflict || string(out["code"]) != `"conversation_origin_ineligible"` {
		t.Fatalf("user chat status=%d out=%+v, want 409 conversation_origin_ineligible", code, out)
	}

	// Main chat and directions cannot move to Agents.
	for _, id := range []string{"conv1", "lead-1"} {
		if code, out := doRoute(t, s, http.MethodPut, "/api/v1/assistant/conversations/"+id+"/placement", `{"placement":"agents"}`, ""); code != http.StatusConflict || string(out["code"]) != `"conversation_role_conflict"` {
			t.Fatalf("%s status=%d out=%+v, want 409 conversation_role_conflict", id, code, out)
		}
	}

	// Archived Lark chat cannot move to Agents.
	if code, out := doRoute(t, s, http.MethodPut, "/api/v1/assistant/conversations/archived-lark/placement", `{"placement":"agents"}`, ""); code != http.StatusConflict || string(out["code"]) != `"conversation_archived"` {
		t.Fatalf("archived lark status=%d out=%+v, want 409 conversation_archived", code, out)
	}

	// All three Lark origins succeed and clear any ordinary pin.
	for _, id := range []string{"lark-agent-1", "larkx-1", "feishu-1"} {
		code, out := doRoute(t, s, http.MethodPut, "/api/v1/assistant/conversations/"+id+"/placement", `{"placement":"agents"}`, "")
		if code != http.StatusOK || string(out["listed_in_agents"]) != "true" || string(out["changed"]) != "true" {
			t.Fatalf("move %s to agents: code=%d out=%+v", id, code, out)
		}
	}
	if len(s.settings(ctx).PinnedConversations) != 0 {
		t.Fatalf("moving lark-agent-1 to agents should drop its ordinary pin: %+v", s.settings(ctx).PinnedConversations)
	}

	// Moving again is idempotent (changed=false).
	if code, out := doRoute(t, s, http.MethodPut, "/api/v1/assistant/conversations/lark-agent-1/placement", `{"placement":"agents"}`, ""); code != http.StatusOK || string(out["changed"]) != "false" {
		t.Fatalf("repeat move to agents: code=%d out=%+v", code, out)
	}

	// Snapshot session views project ListedInAgents=true for moved conversations only.
	views, _, _, _ := s.seedBookSessionViews(ctx, s.settings(ctx))
	for _, id := range []string{"lark-agent-1", "larkx-1", "feishu-1"} {
		if views[id] == nil || !views[id].ListedInAgents {
			t.Fatalf("seedBookSessionViews[%s].ListedInAgents = false, want true", id)
		}
	}
	if views["user-1"] != nil && views["user-1"].ListedInAgents {
		t.Fatalf("user-1 unexpectedly marked ListedInAgents")
	}

	// Moving back to chats succeeds and clears ListedInAgents.
	if code, out := doRoute(t, s, http.MethodPut, "/api/v1/assistant/conversations/lark-agent-1/placement", `{"placement":"chats"}`, ""); code != http.StatusOK || string(out["listed_in_agents"]) != "false" || string(out["changed"]) != "true" {
		t.Fatalf("move back to chats: code=%d out=%+v", code, out)
	}
	views, _, _, _ = s.seedBookSessionViews(ctx, s.settings(ctx))
	if views["lark-agent-1"] != nil && views["lark-agent-1"].ListedInAgents {
		t.Fatalf("lark-agent-1 still ListedInAgents after moving back to chats")
	}
	if code, out := doRoute(t, s, http.MethodPut, "/api/v1/assistant/conversations/lark-agent-1/placement", `{"placement":"chats"}`, ""); code != http.StatusOK || string(out["changed"]) != "false" {
		t.Fatalf("repeat move back to chats: code=%d out=%+v", code, out)
	}
}
