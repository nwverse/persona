package custodyadapt_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/custody/custodyadapt"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

func conversationRow(child, parent string) db.CustodyRow {
	return db.CustodyRow{ChildMachine: "box", ChildSession: child, ParentKind: db.CustodyParentConversation, ParentSession: parent}
}

func agentRow(child, parent string) db.CustodyRow {
	return db.CustodyRow{ChildMachine: "box", ChildSession: child, ParentKind: db.CustodyParentAgent, ParentMachine: "box", ParentSession: parent}
}

func rooms() []custodyadapt.Record {
	return []custodyadapt.Record{
		{Conversation: "research", Space: "trip"},
		{Conversation: "writing", Space: "trip"},
		{Conversation: "lead", Space: "trip", Lead: true},
		{Conversation: "", Space: "trip", Lead: true}, // does not parse: left out
	}
}

func TestResolveReadsRowsAndRoomsIntoTheFourLevels(t *testing.T) {
	rows := []db.CustodyRow{
		agentRow("helper", "researcher"),
		conversationRow("researcher", "research"),
		conversationRow("researcher", "writing"),                                                // an older source: the first row wins
		{ChildMachine: "box", ChildSession: "broken", ParentKind: db.CustodyParentConversation}, // no parent: left out
	}
	chain := domaintest.Ok(t, custodyadapt.Resolve("main", "box", "helper", rows, rooms()))
	want := []db.CustodyLevel{
		{Kind: "agent", Machine: "box", Session: "researcher"},
		{Kind: "session", Session: "research"},
		{Kind: "lead", Session: "lead"},
		{Kind: "main", Session: "main"},
	}
	if got := custodyadapt.Levels(chain); !slices.Equal(got, want) {
		t.Errorf("levels %+v, want %+v", got, want)
	}
	if got, want := custodyadapt.Log(chain), "agent:box/researcher > session:research > lead:lead > main:main"; got != want {
		t.Errorf("log %q, want %q", got, want)
	}

	covers := func(kind, machine, session string) bool {
		t.Helper()
		return chain.Covers(domaintest.Ok(t, custodyadapt.Party(kind, machine, session)))
	}
	if !covers(db.CustodyParentConversation, "", "lead") || !covers(db.CustodyParentConversation, "", "research") ||
		!covers(db.CustodyParentConversation, "", "main") || !covers(db.CustodyParentAgent, "box", "researcher") {
		t.Error("the dispatcher, its parent agent, the space lead or main does not cover the helper")
	}
	if covers(db.CustodyParentConversation, "", "writing") {
		t.Error("another member conversation of the space covers an agent it did not start")
	}
}

func TestResolveFailsForAnAgentNoRowNames(t *testing.T) {
	if got, want := domaintest.Fails(t, custodyadapt.Resolve("main", "box", "stranger", nil, nil)), "missing custody.agent.unowned"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := domaintest.Fails(t, custodyadapt.Resolve("", "box", "stranger", nil, nil)), "invalid custody.conversation.empty conversation"; got != want {
		t.Errorf("no main: got %q, want %q", got, want)
	}
}

func TestLinkAndPartyRefuseIncompleteRows(t *testing.T) {
	domaintest.Ok(t, custodyadapt.Link(conversationRow("a", "main")))
	if _, f := outcome.Unpack(custodyadapt.Link(agentRow("a", "a"))); f == nil {
		t.Error("an agent started by itself was read as a link")
	}
	// An unknown kind is an agent only with a machine: it never names a conversation.
	if _, f := outcome.Unpack(custodyadapt.Party("owner", "", "main")); f == nil {
		t.Error("an unknown kind without a machine was read as a party")
	}
}
