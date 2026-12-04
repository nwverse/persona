package custodyadapt_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/custody/custodyadapt"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

func conversation(session string) custodyadapt.Record {
	return custodyadapt.Record{Kind: "conversation", Session: session}
}

func agent(session string) custodyadapt.Record {
	return custodyadapt.Record{Kind: "agent", Machine: "box", Session: session}
}

func fact(child string, parent custodyadapt.Record) custodyadapt.Custody {
	return custodyadapt.Custody{ChildMachine: "box", ChildSession: child, Parent: parent}
}

func places() []custodyadapt.Place {
	return []custodyadapt.Place{
		{Conversation: "research", Space: "trip"},
		{Conversation: "writing", Space: "trip"},
		{Conversation: "lead", Space: "trip", Lead: true},
		{Conversation: "", Space: "trip", Lead: true}, // does not parse: left out
	}
}

func TestResolveReadsFactsAndPlacesIntoTheFourLevels(t *testing.T) {
	facts := []custodyadapt.Custody{
		fact("helper", agent("researcher")),
		fact("researcher", conversation("research")),
		fact("researcher", conversation("writing")), // an older source: the first fact wins
		fact("broken", conversation("")),            // no parent: left out
	}
	chain := domaintest.Ok(t, custodyadapt.Resolve("main", "box", "helper", facts, places()))
	want := []custodyadapt.Record{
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

	covers := func(r custodyadapt.Record) bool {
		t.Helper()
		return chain.Covers(domaintest.Ok(t, custodyadapt.Party(r)))
	}
	if !covers(conversation("lead")) || !covers(conversation("research")) || !covers(conversation("main")) || !covers(agent("researcher")) {
		t.Error("the dispatcher, its parent agent, the space lead or main does not cover the helper")
	}
	if covers(conversation("writing")) {
		t.Error("another member conversation of the space covers an agent it did not start")
	}
}

func TestResolveFailsForAnAgentNoFactNames(t *testing.T) {
	if got, want := domaintest.Fails(t, custodyadapt.Resolve("main", "box", "stranger", nil, nil)), "missing custody.agent.unowned"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := domaintest.Fails(t, custodyadapt.Resolve("", "box", "stranger", nil, nil)), "invalid custody.conversation.empty conversation"; got != want {
		t.Errorf("no main: got %q, want %q", got, want)
	}
}

func TestLinkAndPartyRefuseIncompleteFacts(t *testing.T) {
	domaintest.Ok(t, custodyadapt.Link(fact("a", conversation("main"))))
	if _, f := outcome.Unpack(custodyadapt.Link(fact("a", agent("a")))); f == nil {
		t.Error("an agent started by itself was read as a link")
	}
	// An unknown kind is an agent only with a machine: it never names a conversation.
	if _, f := outcome.Unpack(custodyadapt.Party(custodyadapt.Record{Kind: "owner", Session: "main"})); f == nil {
		t.Error("an unknown kind without a machine was read as a party")
	}
}
