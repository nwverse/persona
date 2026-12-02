package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAskEscalateUnattendedCard(t *testing.T) {
	for _, tc := range []struct {
		name, why, level string
		held             bool
	}{
		{"quiet", "priority", assistantwire.LevelP1, true},
		{"urgent", "only_owner_knows", assistantwire.LevelP0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, OriginTask)
			pushQuietFor(t, e.s, true)
			done := e.raise(ix)
			t.Cleanup(func() {
				_ = e.s.resolve(ix.ID, proto.Resolution{Dismiss: true})
			})
			first := e.noticeWith("conv1", "interaction_id="+ix.ID)
			wakeID := prompts.RelayMessageID(first)
			if wakeID == "" || !e.lastShown(ix.ID).Delegating || e.pushesOf(ix.ID) != 0 {
				t.Fatal("unattended approval did not stay with its reviewer")
			}
			args := map[string]any{"interaction_id": ix.ID, "reason": "The owner needs to choose.", "recommend": "Allow", "why_owner": tc.why}
			if _, err := runJSON(t, e.s, "conv1", "ask_escalate", args); err != nil {
				t.Fatalf("designated reviewer could not return a pending no-task card: %v", err)
			}
			shown := e.lastShown(ix.ID)
			if shown.Delegating || shown.Delegate == nil || shown.Delegate.Reason != args["reason"] || shown.Delegate.Recommend != args["recommend"] || !shown.ExpiresAt.Equal(ix.ExpiresAt) {
				t.Fatalf("owner card did not keep the decision context and expiry: %+v, delegate %+v", shown, shown.Delegate)
			}
			waitFor(t, "the hub's escalation notification", func() bool { return len(e.cardPushes(ix.ID)) == 1 })
			if level := e.cardPushes(ix.ID)[0]; level != tc.level {
				t.Fatalf("notification level = %s, want %s", level, tc.level)
			}
			events := workEventsOf(e.s, "ask_escalated")
			if len(events) != 1 || events[0]["card"] != ix.ID || events[0]["held"] != tc.held {
				t.Fatalf("wrong escalation ledger: %+v", events)
			}
			e.s.relays.mu.Lock()
			wake := e.s.relays.st.CardWakes[wakeID]
			e.s.relays.mu.Unlock()
			if !wake.Done {
				t.Fatal("handoff left an active reviewer wake")
			}
			if err := e.s.answeredApproval(context.Background(), "", "conv1", ix, true, "Reviewed before handoff"); err == nil {
				t.Fatal("an answer admitted before the handoff could still approve the card")
			}
			e.f.setItems(cardWakeInput(first), proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Done."})
			e.s.recoverCardWakes(context.Background(), "server", proto.Session{SessionID: "conv1", Status: proto.StatusIdle})
			if got := len(e.f.noticesTo("conv1")); got != 1 || len(queuedRelays(e.s, "conv1")) != 0 {
				t.Fatalf("handoff woke the reviewer again: %d notices", got)
			}
			if _, err := runJSON(t, e.s, "conv1", "ask_escalate", args); err == nil {
				t.Fatal("the same card was escalated twice")
			}
			allow := true
			if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
				t.Fatal(err)
			}
			if got := answerOf(t, done); !got.UserAllowed() {
				t.Fatalf("the pending card did not receive the owner's answer: %+v", got)
			}
		})
	}
}

func TestAskEscalateResumableCardStaysWithOwner(t *testing.T) {
	database := todoTestDB(t)
	e := newRouteEnv(t, database, false)
	ix := askPermission("ix_restart_handoff", "standalone-agent")
	ix.Resumable = true
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan proto.Resolution, 1)
	go func() { r, _ := e.s.waitInteraction(ctx, ix); done <- r }()
	e.noticeWith("conv1", "interaction_id="+ix.ID)
	args := map[string]any{"interaction_id": ix.ID, "reason": "Owner choice", "recommend": "Allow"}
	if _, err := runJSON(t, e.s, "conv1", "ask_escalate", args); err != nil {
		t.Fatal(err)
	}
	cancel()
	answerOf(t, done)

	s2 := newRestartedService(t, Options{Hub: e.f, Store: func() Store { return database }, Logf: testLogf(t), Devices: e.d})
	s2.restoreInteractions(t.Context())
	shown, ok := s2.pendingIx(ix.ID)
	if !ok || shown.Delegating || shown.Delegate == nil || shown.Delegate.Reason != "Owner choice" || shown.Delegate.Recommend != "Allow" {
		t.Fatalf("restarted card lost the owner's handoff: %+v", shown)
	}
	if _, routed := s2.routedTo(ix.ID, "conv1", true); routed {
		t.Fatal("the owner card returned to the reviewer after restart")
	}
}

func TestOwnerApprovalRefusalNamesStandaloneInteraction(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ix := askPermission("ix_standalone_owner_only", "worker-1")
	ix.ToolInput = []byte(`{"command":"gh pr comment 12 --body done"}`)
	e.f.withQueue(ix)
	// A retained route can reach the owner-only answer check even though current
	// internal-card admission filters out this kind of permission.
	e.s.fleet.mu.Lock()
	e.s.ixMapLocked()[ix.ID] = &pending{ix: ix, route: &askRoute{ladder: []string{"lead1"}}}
	e.s.fleet.mu.Unlock()
	_, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{
		"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID, "allow": true,
	})
	if err == nil || !strings.Contains(err.Error(), "ask_escalate (interaction_id "+ix.ID+")") {
		t.Fatalf("owner-only refusal did not identify the standalone card: %v", err)
	}
}

func TestAskEscalateCardChecksCurrentReviewer(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	for _, tc := range []struct {
		name, caller, holder string
		claimed, told        bool
	}{
		{name: "unrelated", caller: "conv2", holder: "lead1"},
		{name: "main is not the holder", caller: "conv1", holder: "lead1"},
		{name: "asker", caller: "worker-1", holder: "worker-1"},
		{name: "no current rung", holder: ""},
		{name: "claimed", caller: "lead1", holder: "lead1", claimed: true},
		{name: "already told", caller: "lead1", holder: "lead1", told: true},
		{name: "expired", caller: "lead1", holder: "lead1"},
		{name: "unrouted", caller: "lead1", holder: "lead1"},
		{name: "task card", caller: "lead1", holder: "lead1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix := askPermission("ix_candidate", "worker-1")
			ix.Delegating = true
			p := &pending{ix: ix, claimed: tc.claimed, told: tc.told, route: &askRoute{ladder: []string{tc.holder}}}
			want := "not a pending card held by you"
			switch tc.name {
			case "expired":
				p.ix.ExpiresAt = p.ix.CreatedAt
			case "unrouted":
				p.route = nil
			case "task card":
				p.route.todo = e.todo.ID
				want = "escalate with todo_id " + e.todo.ID
			}
			e.s.fleet.mu.Lock()
			e.s.ixMapLocked()[ix.ID] = p
			e.s.fleet.mu.Unlock()
			if _, err := runJSON(t, e.s, tc.caller, "ask_escalate", map[string]any{"interaction_id": ix.ID, "reason": "Owner choice"}); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("escalation refusal = %v, want %q", err, want)
			}
			if got, _ := e.s.pendingIx(ix.ID); !got.Delegating || got.Delegate != nil || e.pushesOf(ix.ID) != 0 {
				t.Fatalf("refused escalation changed the card: %+v", got)
			}
		})
	}
	for _, args := range []map[string]any{
		{"reason": "Owner choice"},
		{"reason": "Owner choice", "todo_id": e.todo.ID, "interaction_id": "ix_candidate"},
	} {
		if _, err := runJSON(t, e.s, "lead1", "ask_escalate", args); err == nil || !strings.Contains(err.Error(), "exactly one") {
			t.Fatalf("ambiguous selector refusal = %v", err)
		}
	}
}
