package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// heldBySupervisor reports whether card id is on its way to a supervising conversation (a route on the pending card).
func heldBySupervisor(s *Service, id string) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id]
	return p != nil && p.route != nil
}

func cardsToOwner(t *testing.T, s *Service, on bool) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { v.AgentCardsToOwner = &on })
}

// With the switch on, a supervised task's Agent's question and permission skip the leader and the main conversation:
// the apps show them as the owner's (not delegating) and the owner is pushed, as for any card (#20354).
func TestAgentCardsToOwnerSkipTheSupervisor(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	cardsToOwner(t, e.s, true)
	q, p := askQuestion("ix_owner_q", "worker-1"), askPermission("ix_owner_p", "worker-2")
	e.raise(q)
	e.raise(p)
	for _, id := range []string{q.ID, p.ID} {
		waitFor(t, "card "+id+" shown", func() bool { _, ok := e.shown(id); return ok })
		if e.lastShown(id).Delegating {
			t.Fatalf("card %s is shown as delegating", id)
		}
		if heldBySupervisor(e.s, id) {
			t.Fatalf("card %s was routed to a supervisor", id)
		}
		waitFor(t, "card "+id+" pushed", func() bool { return e.pushesOf(id) > 0 })
	}
	e.settle()
	for _, to := range []string{"lead1", "conv1"} {
		for _, n := range e.f.noticesTo(to) {
			if strings.Contains(n, "ix_owner_") {
				t.Fatalf("%s was told of an Agent's card:\n%s", to, n)
			}
		}
	}
}

// The switch also covers an Agent on no task, whose card otherwise goes to the main conversation as a reviewer.
func TestAgentCardsToOwnerSkipTheReviewerForAStandaloneAgent(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	cardsToOwner(t, e.s, true)
	for _, ix := range []proto.Interaction{askQuestion("ix_alone_q", "standalone-agent"), askPermission("ix_alone_p", "standalone-agent")} {
		ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
		e.raise(ix)
		waitFor(t, "card "+ix.ID+" shown", func() bool { _, ok := e.shown(ix.ID); return ok })
		if e.lastShown(ix.ID).Delegating || heldBySupervisor(e.s, ix.ID) {
			t.Fatalf("card %s was handed to a reviewer", ix.ID)
		}
		if hasRelayFrom(e.s, "conv1", e.s.inputCardSource(ix, false), "interaction_id="+ix.ID) {
			t.Fatalf("card %s was relayed to the main conversation", ix.ID)
		}
	}
}

// The assistant's own conversations keep their independent reviewer with the switch on: it is about Agents' cards.
func TestAgentCardsToOwnerKeepsSupervisorsOwnReviewer(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	cardsToOwner(t, e.s, true)
	ix := askPermission("ix_lead_own", "lead1")
	ix.MachineID = "server"
	ix.ToolInput = json.RawMessage(`{"command":"ls /tmp | head"}`)
	e.raise(ix)
	waitFor(t, "the lead's own card reaches its reviewer", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentPermission, "interaction_id="+ix.ID)
	})
	if e.pushesOf(ix.ID) != 0 {
		t.Fatal("the lead's internal permission was pushed to the owner")
	}
}

// Turning the switch on hands the owner the cards a supervisor already holds, instead of leaving them for the hold.
func TestTurningAgentCardsToOwnerOnReleasesHeldCards(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	q := askQuestion("ix_held_q", "worker-1")
	e.raise(q)
	e.noticeWith("lead1", "interaction_id="+q.ID)
	if !heldBySupervisor(e.s, q.ID) || !e.lastShown(q.ID).Delegating {
		t.Fatal("with the switch off, the card is not held by the leader")
	}
	cardsToOwner(t, e.s, true)
	e.s.settingsChanged(context.Background())
	if heldBySupervisor(e.s, q.ID) {
		t.Fatal("the card is still held by the leader")
	}
	waitFor(t, "the released card shown as the owner's", func() bool {
		ix, ok := e.shown(q.ID)
		return ok && !ix.Delegating
	})
	waitFor(t, "the released card pushed", func() bool { return e.pushesOf(q.ID) > 0 })
}

// The default is off: the switch's absence leaves today's routing (TestAskGoesToTheLeaderFirst), and the settings tool
// reads and writes it.
func TestAgentCardsToOwnerSetting(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ctx := context.Background()
	if e.s.agentCardsToOwner(ctx) {
		t.Fatal("the switch is on by default")
	}
	ch, err := e.s.setAgentCardsToOwner(ctx, json.RawMessage(`true`))
	if err != nil || ch.apply == nil {
		t.Fatalf("set = %+v, %v", ch, err)
	}
	if _, err := ch.apply(ctx); err != nil {
		t.Fatal(err)
	}
	if !e.s.agentCardsToOwner(ctx) {
		t.Fatal("the switch did not turn on")
	}
	if got := e.s.view(ctx, false).AgentCardsToOwner; !got {
		t.Fatal("GET /api/v1/assistant does not report the switch")
	}
}
