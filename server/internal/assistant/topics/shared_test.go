//go:build !assistant_shard || assistant_conversation

package topics

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's test helpers the moved tests use, copied (the root's conversation_topics_test.go keeps its own).

var conversationTopicTestAt = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func conversationTopicRow(id, title, status string) db.AssistantConversationTopicRow {
	return db.AssistantConversationTopicRow{LogicalConversationID: "conversation-a", ID: id, Title: title, Status: status,
		SourceItemID: "item-1", UpdatedAt: conversationTopicTestAt}
}

func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := context.Background()
	deletedAt := conversationTopicTestAt
	rows := []db.AssistantConversationTopicRow{
		{ID: "t-open", TodoID: "todo-1"},
		{ID: "t-deleted", TodoID: "todo-del", DeletedAt: &deletedAt},
		{ID: "t-no-todo"},
	}
	resolved := ConversationTopicResolved{
		Key:     db.AssistantConversationTopicKey{MachineID: "m1", Space: "", LogicalConversationID: "conv-1"},
		Logical: &db.LogicalConversation{MachineID: "m1", SessionID: "sess-1"},
	}

	h := newTP1Host(t).withMachine()
	for _, c := range []*Component{
		{},
		New(h),
		New(h,
			nil,
			WithCollaborators(
				func() *logicalhistory.Component { return nil },
				func() *models.Component { return nil },
				func() *meetingbook.Port { return nil },
				nil,
			),
			WithDefaultLauncher(nil),
			WithTodoProjections(nil, nil, nil),
			WithBoardPolicy(nil, nil),
			WithRecoverySpace(nil),
			WithBackgroundSession(nil),
		),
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
		if c.knowledgeModel() != nil {
			t.Fatal("knowledgeModel returned non-nil with nil models collaborator")
		}
		if c.todoOpen(ctx, "todo-1") {
			t.Fatal("todoOpen returned true with nil collaborator")
		}
		if _, err := c.todoJourney(ctx, "todo-1"); !errors.Is(err, errTodoJourneyUnavailable) {
			t.Fatalf("todoJourney err = %v, want %v", err, errTodoJourneyUnavailable)
		}
		views := c.todoViews(ctx, rows)
		if len(views) != 1 || views["todo-1"].State != "unavailable" {
			t.Fatalf("todoViews with nil collaborator = %+v, want todo-1 unavailable only", views)
		}
		if got := c.requestMachine(ctx, "conv-1"); got != "" {
			t.Fatalf("requestMachine = %q, want empty", got)
		}
		if c.boardPersistent(ctx, "m1", "conv-1") {
			t.Fatal("boardPersistent returned true with nil collaborator")
		}
		if sp, ok := c.recoverySpace(ctx, assistantwire.ContextParams{MachineID: "m1", SessionID: "conv-1"}); ok || sp != "" {
			t.Fatalf("recoverySpace = (%q, %v), want (\"\", false)", sp, ok)
		}
		if c.isBackgroundSession(ctx, "conv-1") {
			t.Fatal("isBackgroundSession returned true with nil collaborator")
		}
		if !c.resolvedBackground(ctx, resolved) {
			t.Fatal("resolvedBackground returned false with nil background collaborator (must fail closed for memory bridge)")
		}
		eng, launcher := c.sourceExecutionIdentity(ctx, "m1", proto.Session{}, false)
		wantEng := proto.AssistantExecutionIdentity("claude", "", "", "")
		if eng != wantEng || launcher != "" {
			t.Fatalf("sourceExecutionIdentity(unlisted) = (%q, %q), want (%q, \"\")", eng, launcher, wantEng)
		}
		listedRow := proto.Session{Agent: "codex", Launcher: "codex-cli", SourceKind: "local"}
		gotEng, gotLauncher := c.sourceExecutionIdentity(ctx, "m1", listedRow, true)
		wantListedEng := proto.AssistantExecutionIdentity("codex", "local", "", "codex-cli")
		if gotEng != wantListedEng || gotLauncher != "codex-cli" {
			t.Fatalf("sourceExecutionIdentity(listed) = (%q, %q), want (%q, codex-cli)", gotEng, gotLauncher, wantListedEng)
		}
	}

	// Verify RecoveryEntry fails closed (no entry, no panic) when Context is enabled and RecoverySpace /
	// BackgroundSession are omitted.
	recHost := &contextEnabledHost{tp1Host: newTP1Host(t).withMachine()}
	recComp := New(recHost)
	if entry, ok := recComp.RecoveryEntry(ctx, assistantwire.ContextParams{MachineID: "server", SessionID: "main-chat"}); ok || entry != (prompts.RecoveryEntry{}) {
		t.Fatalf("RecoveryEntry with nil options = (%+v, %v), want empty false", entry, ok)
	}

	// Verify wired options delegate cleanly to each callback.
	var gotOpenID, gotJourneyID, gotReqID, gotPersistM, gotPersistID, gotBgID string
	var gotRecParams assistantwire.ContextParams
	wired := New(h,
		WithDefaultLauncher(func(context.Context) string { return "custom-launcher" }),
		WithTodoProjections(
			func(_ context.Context, id string) bool { gotOpenID = id; return true },
			func(_ context.Context, id string) (topicprogress.JourneyInput, error) {
				gotJourneyID = id
				return topicprogress.JourneyInput{}, nil
			},
			func(_ context.Context, r []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection {
				return map[string]assistantwire.ConversationTopicTodoProjection{r[0].TodoID: {State: "available"}}
			},
		),
		WithBoardPolicy(
			func(_ context.Context, id string) string { gotReqID = id; return "box-1" },
			func(_ context.Context, m, id string) bool { gotPersistM, gotPersistID = m, id; return true },
		),
		WithRecoverySpace(func(_ context.Context, p assistantwire.ContextParams) (string, bool) {
			gotRecParams = p
			return "work", true
		}),
		WithBackgroundSession(func(_ context.Context, id string) bool { gotBgID = id; return id == "bg-1" }),
	)
	if !wired.todoOpen(ctx, "todo-42") || gotOpenID != "todo-42" {
		t.Fatalf("wired todoOpen failed: id=%q", gotOpenID)
	}
	if _, err := wired.todoJourney(ctx, "todo-42"); err != nil || gotJourneyID != "todo-42" {
		t.Fatalf("wired todoJourney failed: err=%v id=%q", err, gotJourneyID)
	}
	if got := wired.todoViews(ctx, rows); got["todo-1"].State != "available" {
		t.Fatalf("wired todoViews = %+v, want available", got)
	}
	if got := wired.requestMachine(ctx, "conv-9"); got != "box-1" || gotReqID != "conv-9" {
		t.Fatalf("wired requestMachine = %q (id=%q), want box-1", got, gotReqID)
	}
	if !wired.boardPersistent(ctx, "box-1", "conv-9") || gotPersistM != "box-1" || gotPersistID != "conv-9" {
		t.Fatalf("wired boardPersistent failed: %q/%q", gotPersistM, gotPersistID)
	}
	wantParams := assistantwire.ContextParams{MachineID: "box-1", SessionID: "conv-9"}
	if sp, ok := wired.recoverySpace(ctx, wantParams); !ok || sp != "work" || gotRecParams.MachineID != wantParams.MachineID || gotRecParams.SessionID != wantParams.SessionID {
		t.Fatalf("wired recoverySpace = (%q, %v) params=%+v", sp, ok, gotRecParams)
	}
	if !wired.isBackgroundSession(ctx, "bg-1") || gotBgID != "bg-1" {
		t.Fatalf("wired isBackgroundSession failed: id=%q", gotBgID)
	}
	if wired.resolvedBackground(ctx, resolved) {
		t.Fatal("wired resolvedBackground returned true for non-background session")
	}
	bgResolved := resolved
	bgResolved.Key.LogicalConversationID = "bg-1"
	if !wired.resolvedBackground(ctx, bgResolved) {
		t.Fatal("wired resolvedBackground returned false for background logical session")
	}
	eng, launcher := wired.sourceExecutionIdentity(ctx, "box-1", proto.Session{}, false)
	wantCustomEng := proto.AssistantExecutionIdentity("claude", "", "", "custom-launcher")
	if eng != wantCustomEng || launcher != "" {
		t.Fatalf("wired sourceExecutionIdentity = (%q, %q), want (%q, \"\")", eng, launcher, wantCustomEng)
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

type contextEnabledHost struct{ *tp1Host }

func (contextEnabledHost) Settings(context.Context) TopicSettings {
	var s TopicSettings
	s.Turn(AutoKey, true)
	s.Turn(ContextKey, true)
	return s
}
