//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

// toolSearchRefusal is a gateway edge's words for Claude Code's tool search, as Claude Code writes the failed turn
// (#10365).
const toolSearchRefusal = "API Error: 400 request is not representable on this edge: ToolSearch is not supported on this endpoint (defer_loading:true, tool_search_*, tool_reference); resend with all tools loaded"

// A turn a gateway refused for tool search that the node's one retry did not get past has its own code: not a model
// route (the model is fine) and not the user's to fix (the node starts that launcher and model with every tool from
// now on, so a retry works); not a launcher health class either.
func TestToolSearchRefusalIsItsOwnTurnError(t *testing.T) {
	for text, want := range map[string]string{
		toolSearchRefusal: proto.TurnErrorToolSearchUnsupported,
		"API Error: 400 tools.3.defer_loading: Extra inputs are not permitted": proto.TurnErrorToolSearchUnsupported,
		// A gateway that puts "model" and "not supported" in the same words: still tool search.
		"API Error: 400 model x: tool_reference blocks are not supported": proto.TurnErrorToolSearchUnsupported,
		"API Error: 400 invalid request":                                  "",
	} {
		if got := turnErrorCode(text); got != want {
			t.Errorf("turnErrorCode(%q) = %q, want %q", text, got, want)
		}
	}
	if userTurnError(proto.TurnErrorToolSearchUnsupported) {
		t.Error("a tool-search refusal is not the user's to fix")
	}
	if got := models.ClassifyLauncherError(toolSearchRefusal); got == models.ErrKindModelRoute || got == models.ErrKindAuth {
		t.Errorf("launcher health class %q", got)
	}

	ft := newFleetTestNoStore(t)
	ft.d.setSessions("mac", []proto.Session{stopped("s1", toolSearchRefusal)})
	sess := listed(t, ft.s, "mac", "s1")
	if sess.TurnError != toolSearchRefusal || sess.TurnErrorCode != proto.TurnErrorToolSearchUnsupported || sess.TurnErrorKind == proto.TurnErrorUser {
		t.Fatalf("listed: %q %q %q", sess.TurnError, sess.TurnErrorKind, sess.TurnErrorCode)
	}
}
