package transcripttext

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReplyCoordinatorEmptyDeltaWithoutCandidateMakesNoCall(t *testing.T) {
	calls := 0
	c := NewReplyCoordinator("box", func(string, string) string { return "manager" },
		func(string) ManagerCall {
			return func(context.Context, assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
				calls++
				body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
					ID: "assistant-reply-test", Conversation: "s1", Kind: assistantwire.FeedNotice, Ref: "u1#0",
				}}})
				return assistantwire.HTTPResponse{Status: 200, Body: body}, nil
			}
		}, func(string, string) bool { return true }, nil, func(json.RawMessage) {},
		func(string, proto.Item) (json.RawMessage, error) { return []byte(`{}`), nil })
	got := c.MarkIncremental(t.Context(), coordinatorSession, "s1", nil, "")
	if calls != 0 || len(got) != 0 {
		t.Fatalf("calls=%d items=%+v", calls, got)
	}
}
