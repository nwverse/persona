package transcripttext

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func coordinatorSession(_ string) (proto.Session, bool) {
	return proto.Session{SessionID: "s1", Assistant: true}, true
}

func coordinatorCall() ManagerCall {
	return func(_ context.Context, req assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		_ = req
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: "assistant-reply-test", Conversation: "s1", Kind: assistantwire.FeedNotice, Ref: "u1#0",
		}}})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}, nil
	}
}

func newTestCoordinator(t *testing.T, node NodeCall) (*ReplyCoordinator, *[]json.RawMessage) {
	t.Helper()
	var sent []json.RawMessage
	c := NewReplyCoordinator("box",
		func(string, string) string { return "manager" },
		func(string) ManagerCall { return coordinatorCall() },
		func(string, string) bool { return true },
		node,
		func(raw json.RawMessage) { sent = append(sent, raw) },
		func(string, proto.Item) (json.RawMessage, error) {
			return json.Marshal(map[string]any{"items": []proto.Item{{ID: "a1#0"}}})
		},
	)
	return c, &sent
}

func TestReplyCoordinatorIncrementalAndRefresh(t *testing.T) {
	c, sent := newTestCoordinator(t, nil)
	c.Record(coordinatorSession, "s1", []proto.Item{pendingOwner(), pendingPlaceholder()})

	got := c.MarkIncremental(t.Context(), coordinatorSession, "s1", []proto.Item{pendingPlaceholder()}, "")
	if len(got) != 1 || got[0].Kind != proto.KindNotice {
		t.Fatalf("incremental=%+v", got)
	}

	c.Record(coordinatorSession, "s1", []proto.Item{pendingOwner(), pendingPlaceholder()})
	c.Refresh(t.Context(), "s1", "u1#0")
	if len(*sent) != 1 {
		t.Fatalf("frames=%d, want one", len(*sent))
	}
}

func TestReplyCoordinatorEmptyDeltaUsesRegisteredOwner(t *testing.T) {
	c, _ := newTestCoordinator(t, nil)
	c.Record(coordinatorSession, "s1", []proto.Item{pendingOwner(), pendingPlaceholder()})
	got := c.MarkIncremental(t.Context(), coordinatorSession, "s1", nil, "")
	if len(got) != 1 || got[0].ID != "a1#0" || got[0].Kind != proto.KindNotice {
		t.Fatalf("items=%+v", got)
	}
}

func TestReplyCoordinatorDeclaredIDResolvesOwner(t *testing.T) {
	var nodeCalls int
	node := func(_ context.Context, _ string, _ any, out any) error {
		nodeCalls++
		page := out.(*struct {
			Items []proto.Item `json:"items"`
		})
		page.Items = []proto.Item{pendingOwner(), pendingPlaceholder()}
		return nil
	}
	c, _ := newTestCoordinator(t, node)
	got := c.MarkIncremental(t.Context(), coordinatorSession, "s1", nil, "a1#0")
	if nodeCalls != 1 || len(got) != 1 || got[0].Kind != proto.KindNotice {
		t.Fatalf("nodeCalls=%d items=%+v", nodeCalls, got)
	}
}

func TestReplyCoordinatorWithoutPendingSendsNothing(t *testing.T) {
	c, sent := newTestCoordinator(t, nil)
	c.Refresh(t.Context(), "s1", "u1#0")
	if len(*sent) != 0 {
		t.Fatalf("frames=%d, want none", len(*sent))
	}
}
