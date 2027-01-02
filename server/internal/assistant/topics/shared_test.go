//go:build !assistant_shard || assistant_conversation

package topics

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/db"
)

// The root's test helpers the moved tests use, copied (the root's conversation_topics_test.go keeps its own).

var conversationTopicTestAt = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func conversationTopicRow(id, title, status string) db.AssistantConversationTopicRow {
	return db.AssistantConversationTopicRow{LogicalConversationID: "conversation-a", ID: id, Title: title, Status: status,
		SourceItemID: "item-1", UpdatedAt: conversationTopicTestAt}
}

func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := context.Background()
	for _, c := range []*Component{
		{},
		{
			logicalOf: func() *logicalhistory.Component { return nil },
			guestsOf:  func() *meetingbook.Port { return nil },
		},
	} {
		if _, err := c.logicalFullItem(ctx, nil, "session.item", durablehistory.Params{}); !errors.Is(err, errLogicalHistoryUnavailable) {
			t.Fatalf("logicalFullItem err = %v, want %v", err, errLogicalHistoryUnavailable)
		}
		if _, err := c.logicalHistoryPage(ctx, nil, nil, durablehistory.Params{}); !errors.Is(err, errLogicalHistoryUnavailable) {
			t.Fatalf("logicalHistoryPage err = %v, want %v", err, errLogicalHistoryUnavailable)
		}
		if err := c.physicalHistoryCall(ctx, "m1", "session.items", nil, nil); !errors.Is(err, errLogicalHistoryUnavailable) {
			t.Fatalf("physicalHistoryCall err = %v, want %v", err, errLogicalHistoryUnavailable)
		}
		if c.isGuest(ctx, "m1", "s1") {
			t.Fatal("isGuest returned true with nil guest collaborator")
		}
	}

	// A logicalhistory.Component built without WithDeviceServices (as TP1/TP2 fixtures do) must not panic on physical
	// alias, machine-equivalence, or conversation-link lookups.
	f := newTP1Host(t).withMachine()
	c := newComponentTP1(f)
	if got := c.physicalAliases("server"); len(got) != 1 || got[0] != "server" {
		t.Fatalf("physicalAliases(server) = %v, want [server]", got)
	}
	if !c.physicalSameMachine("server", "server") || c.physicalSameMachine("server", "other") {
		t.Fatal("physicalSameMachine mismatch without device services")
	}
	if got := c.conversationLink("side-chat", "server"); got == "" {
		t.Fatal("conversationLink returned empty string without device services")
	}
}
