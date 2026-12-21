package platformtest

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const relayText = "Placeholder ID TEST-0001"

func RelayTracks() []db.Track {
	return []db.Track{
		{Slug: "confirm", Template: "space", ConfigOverride: []byte(`{"usage":[{"scene":"hand_off","category":"*","rule":"confirm"}]}`)},
		{Slug: "redact", Template: "space", ConfigOverride: []byte(`{"usage":[{"scene":"lock_screen","category":"*","rule":"redact"}]}`)},
		{Slug: "restricted", Template: "space", ConfigOverride: []byte(`{"usage":[{"scene":"elsewhere","category":"*","rule":"minimal"}]}`)},
	}
}

func RelayConversations() []proto.Session {
	var rows []proto.Session
	add := func(id, space string) {
		rows = append(rows, proto.Session{SessionID: id, MachineID: "qa-machine", Space: space, Assistant: true, Status: proto.StatusIdle})
	}
	for _, id := range []string{"qa-main", "other", "outward", "private", "guest", "noted"} {
		add(id, "")
	}
	for _, id := range []string{"qa-plain-1", "peer", "outward-source", "private-source", "guest-source"} {
		add(id, "qa-plain")
	}
	add("qa-health-1", "health")
	for _, slug := range []string{"confirm", "redact", "restricted", "unregistered"} {
		add(slug, slug)
	}
	return append(rows, proto.Session{MachineID: "qa-machine", SessionID: "agent"},
		proto.Session{MachineID: "qa-machine", SessionID: "foreign", Assistant: true, Manager: "other-manager"})
}

// OutboundChecks exercises the real conversation tool and the gate behind its destination lookup.
// The gate can see a stale destination even when a fresh tool lookup would refuse it earlier.
type OutboundChecks struct {
	Confirm  func(context.Context, string, string, string, string, bool, string, string, string, json.RawMessage) (bool, string, error)
	Mutate   func(context.Context, string, proto.Session, string, string, string, json.RawMessage, string) error
	Send     func(context.Context, string, json.RawMessage) (string, error)
	Await    func() (proto.Interaction, bool)
	Action   func(context.Context, assistantwire.Action) (assistantwire.ActionResult, error)
	Kept     func(target, source, text string) bool
	Main     func(*testing.T, string)
	Pending  func() []proto.Interaction
	TagCalls func() int
}

func (c OutboundChecks) answer(t *testing.T, ctx context.Context, source, tool string, expired bool) {
	t.Helper()
	card, got := c.Await()
	if !got || !card.OwnerProposal || card.ToolName != tool || card.SessionID != source || card.ExpiresAt.Sub(card.CreatedAt) != 15*time.Minute {
		t.Fatalf("expected a 15 minute owner proposal for %s from %s, got %+v", tool, source, card)
	}
	answer := json.RawMessage(`{"allow":false}`)
	if expired {
		answer, _ = json.Marshal(proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired})
	}
	if _, err := c.Action(ctx, assistantwire.Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
		t.Fatal(err)
	}
}

func (c OutboundChecks) CheckTagTimeout(t *testing.T, ctx context.Context) {
	t.Helper()
	for i := range 2 {
		ok, outcome, err := c.Confirm(ctx, "qa-machine", "qa-plain-1", "box", "stranger-agent", false,
			"agent_send", "Summarize the findings.", "summary", nil)
		if err != nil || !ok || outcome != "" {
			t.Fatalf("attempt %d: timeout in ordinary space got ok=%v outcome=%q err=%v", i+1, ok, outcome, err)
		}
	}
	if len(c.Pending()) != 0 {
		t.Fatalf("timeout in ordinary space raised unexpected card: %+v", c.Pending())
	}
	// An unlisted source has no track defaults to fall back to, even when its empty slug matches main.
	c.checkMutation(t, ctx, "missing_source_tag_timeout", "missing-source", "qa-main", "qa-main", "conversation_send")
}

func (c OutboundChecks) CheckDescendant(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, tool := range []string{"agent_send", "conversation_send"} {
		ok, outcome, err := c.Confirm(ctx, "qa-machine", "qa-plain-1", "box", "child-plain", false, tool, relayText, "summary", nil)
		if err != nil || !ok || outcome != "" {
			t.Fatalf("%s to own custody descendant got ok=%v outcome=%q err=%v", tool, ok, outcome, err)
		}
	}
}

func (c OutboundChecks) CheckHandoffs(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, tc := range []struct{ source, machine, target, tool, text string }{
		{"qa-main", "", "", "task_create", relayText},
		{"qa-plain-1", "box", "stranger-agent", "agent_send", relayText},
		{"qa-health-1", "box", "child-health", "agent_send", "Sleep duration 7h"},
		{"qa-health-1", "", "", "task_create", "Sleep duration 7h"},
		{"qa-main", "qa-machine", "qa-health-1", "a2a_send", relayText},
		{"qa-main", "", "", "message_send", relayText},
	} {
		done := make(chan bool, 1)
		go func() {
			allowed, outcome, err := c.Confirm(ctx, "qa-machine", tc.source, tc.machine, tc.target, false, tc.tool, tc.text, "summary", nil)
			done <- !allowed && err == nil && outcome == proto.OutcomeDeclined
		}()
		c.answer(t, ctx, tc.source, tc.tool, false)
		if !<-done {
			t.Fatalf("expected a declined transfer for %+v", tc)
		}
	}
}

func (c OutboundChecks) CheckRelays(t *testing.T, ctx context.Context) {
	const source, main, send = "qa-plain-1", "qa-main", "conversation_send"
	for _, target := range []string{main, "peer"} {
		t.Run("keep_"+target, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"id": target, "text": relayText, "wake": false})
			before := c.TagCalls()
			out, err := c.Send(ctx, source, raw)
			if c.TagCalls() != before || len(c.Pending()) != 0 {
				t.Fatal("internal relay invoked the handoff classifier or requested approval")
			}
			if err != nil || !strings.Contains(out, "without waking it") || !c.Kept(target, source, relayText) {
				t.Fatalf("quiet relay was not kept for %s: %q %v", target, out, err)
			}
		})
	}
	for _, expire := range []bool{false, true} {
		done := make(chan error, 1)
		go func() {
			raw, _ := json.Marshal(map[string]any{"id": "other", "text": relayText, "wake": false})
			_, err := c.Send(ctx, source, raw)
			done <- err
		}()
		c.answer(t, ctx, source, send, expire)
		err := <-done
		if err == nil || !strings.Contains(err.Error(), "nothing was sent") || c.Kept("other", source, relayText) {
			t.Fatalf("refused relay, expired=%t: %v", expire, err)
		}
		if expire {
			if strings.Contains(err.Error(), "declined") || !strings.Contains(err.Error(), "did NOT decline") {
				t.Fatalf("expiry was reported as a decision: %v", err)
			}
		} else if err.Error() != "The user declined on the phone: nothing was sent." {
			t.Fatalf("unexpected decline: %v", err)
		}
	}
	for _, from := range []string{"qa-health-1", "confirm", "redact", "restricted", "unregistered", "missing-source", "guest-source", "outward-source"} {
		c.checkMutation(t, ctx, "from_"+from, from, main, main, send)
	}
	for _, to := range []string{"missing", "agent", "foreign", "outward", "guest", "noted", "qa-health-1"} {
		c.checkMutation(t, ctx, "to_"+to, source, to, to, send)
	}
	c.checkMutation(t, ctx, "unconfigured", source, main, "", send)
	c.checkMutation(t, ctx, "from_main", main, source, main, send)
	for _, tool := range []string{"conversation_rename", "conversation_archive", "conversation_unarchive", "conversation_tags_set"} {
		c.checkMutation(t, ctx, tool, source, main, main, tool)
	}
}

func (c OutboundChecks) CheckPrivate(t *testing.T, ctx context.Context) {
	c.checkMutation(t, ctx, "private_source", "private-source", "qa-main", "qa-main", "conversation_send")
	c.checkMutation(t, ctx, "private_main", "qa-plain-1", "private", "private", "conversation_send")
}

func (c OutboundChecks) CheckOutwardContext(t *testing.T, ctx context.Context) {
	c.checkMutation(t, ctx, "outward_context", "qa-plain-1", "qa-main", "qa-main", "conversation_send")
}

func (c OutboundChecks) checkMutation(t *testing.T, ctx context.Context, name, from, to, configured, tool string) {
	t.Run(name, func(t *testing.T) {
		c.Main(t, configured)
		target := proto.Session{MachineID: "qa-machine", SessionID: to, Assistant: true}
		if to == "qa-plain-1" {
			target.Space = "qa-plain"
		}
		done := make(chan error, 1)
		go func() { done <- c.Mutate(ctx, from, target, tool, relayText, "summary", nil, "nothing changed") }()
		c.answer(t, ctx, from, tool, false)
		if err := <-done; err == nil || !strings.Contains(err.Error(), "declined") {
			t.Fatalf("expected the owner decline, got %v", err)
		}
	})
}
