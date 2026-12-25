package replystatus

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/transcripttext"
	"github.com/nwverse/persona/server/internal/proto"
)

func testSession(_ string) (proto.Session, bool) {
	return proto.Session{SessionID: "s1", Assistant: true}, true
}

func noticeCall() transcripttext.ManagerCall {
	return func(_ context.Context, req assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		_ = req
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: "assistant-reply-test", Conversation: "s1", Kind: assistantwire.FeedNotice, Ref: "u1#0",
		}}})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}, nil
	}
}

func testCoordinator(t *testing.T, node NodeCall) (*Coordinator, *[]json.RawMessage) {
	t.Helper()
	var sent []json.RawMessage
	c := New("box",
		func(string, string) string { return "manager" },
		func(string) transcripttext.ManagerCall { return noticeCall() },
		func(string, string) bool { return true },
		node,
		func(raw json.RawMessage) { sent = append(sent, raw) },
		func(string, proto.Item) (json.RawMessage, error) {
			return json.Marshal(map[string]any{"items": []proto.Item{{ID: "a1#0"}}})
		},
	)
	return c, &sent
}

func owner() proto.Item {
	return proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText}
}

func placeholder() proto.Item {
	return proto.Item{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true}
}

func TestMarkIncrementalUpdatesRegisteredPlaceholder(t *testing.T) {
	c, _ := testCoordinator(t, nil)
	c.Record(testSession, "s1", []proto.Item{owner(), placeholder()})
	got := c.MarkIncremental(t.Context(), testSession, "s1", []proto.Item{placeholder()}, "")
	if len(got) != 1 || got[0].Kind != proto.KindNotice {
		t.Fatalf("items=%+v", got)
	}
}

func TestMarkIncrementalEmptyDeltaUsesRegisteredOwner(t *testing.T) {
	c, _ := testCoordinator(t, nil)
	c.Record(testSession, "s1", []proto.Item{owner(), placeholder()})
	got := c.MarkIncremental(t.Context(), testSession, "s1", nil, "")
	if len(got) != 1 || got[0].ID != "a1#0" || got[0].Kind != proto.KindNotice {
		t.Fatalf("items=%+v", got)
	}
}

func TestMarkIncrementalDeclaredIDResolvesOwnerAfterRestart(t *testing.T) {
	var nodeCalls int
	node := func(_ context.Context, _ string, _ any, out any) error {
		nodeCalls++
		page := out.(*struct {
			Items []proto.Item `json:"items"`
		})
		page.Items = []proto.Item{owner(), placeholder()}
		return nil
	}
	c, _ := testCoordinator(t, node)
	got := c.MarkIncremental(t.Context(), testSession, "s1", nil, "a1#0")
	if nodeCalls != 1 || len(got) != 1 || got[0].Kind != proto.KindNotice {
		t.Fatalf("nodeCalls=%d items=%+v", nodeCalls, got)
	}
}

func TestRefreshSendsOnlyChangedItem(t *testing.T) {
	c, sent := testCoordinator(t, nil)
	c.Record(testSession, "s1", []proto.Item{owner(), placeholder()})
	c.Refresh(t.Context(), "s1", "u1#0")
	if len(*sent) != 1 {
		t.Fatalf("frames=%d, want one", len(*sent))
	}
}

func TestRefreshWithoutPendingSendsNothing(t *testing.T) {
	c, sent := testCoordinator(t, nil)
	c.Refresh(t.Context(), "s1", "u1#0")
	if len(*sent) != 0 {
		t.Fatalf("frames=%d, want none", len(*sent))
	}
}
