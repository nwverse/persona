package collab_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collab"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func setupStandardGroup(t *testing.T, store collab.Store, clock *fakeClock, policy collabwire.RunPolicy) (*collab.Engine, collabwire.Group, *[]collabwire.CollabEvent) {
	t.Helper()
	ctx := context.Background()
	var (
		evMu   sync.Mutex
		events []collabwire.CollabEvent
	)
	eng := collab.NewEngine(
		store,
		collab.WithClock(clock.Now),
		collab.WithEventListener(func(ev collabwire.CollabEvent) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
		}),
	)
	g, err := eng.CreateGroup(ctx, collabwire.CreateGroupRequest{
		ID:            "grp_core",
		Name:          "Kernel Architecture",
		Topic:         "Multi-agent scheduling invariants",
		Visibility:    collabwire.GroupVisibilityPrivate,
		DefaultPolicy: policy,
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	members := []collabwire.AddMemberRequest{
		{
			GroupID:       g.ID,
			ParticipantID: "p_owner",
			DisplayName:   "Owner",
			Kind:          collabwire.ParticipantKindHuman,
			Role:          collabwire.GroupMemberRoleOwner,
		},
		{
			GroupID:       g.ID,
			ParticipantID: "p_coder",
			DisplayName:   "Coder",
			Kind:          collabwire.ParticipantKindCodingAgent,
			Role:          collabwire.GroupMemberRoleMember,
			Binding: collabwire.ParticipantBinding{
				EndpointKind: collabwire.BindingEndpointKindCodingA2a,
				Capabilities: []collabwire.BindingCapability{
					collabwire.BindingCapabilityStructuredReply,
					collabwire.BindingCapabilityNonImpersonatingSend,
					collabwire.BindingCapabilityScopedContext,
				},
			},
		},
		{
			GroupID:       g.ID,
			ParticipantID: "p_reviewer",
			DisplayName:   "Reviewer",
			Kind:          collabwire.ParticipantKindPersonaAgent,
			Role:          collabwire.GroupMemberRoleReviewer,
			Binding: collabwire.ParticipantBinding{
				EndpointKind: collabwire.BindingEndpointKindPersonaConversation,
				Capabilities: []collabwire.BindingCapability{
					collabwire.BindingCapabilityStructuredReply,
					collabwire.BindingCapabilityNonImpersonatingSend,
				},
			},
		},
		{
			GroupID:       g.ID,
			ParticipantID: "p_observer",
			DisplayName:   "ObserverBot",
			Kind:          collabwire.ParticipantKindPersonaAgent,
			Role:          collabwire.GroupMemberRoleObserver,
		},
	}
	for _, m := range members {
		if _, err := eng.AddMember(ctx, m); err != nil {
			t.Fatalf("AddMember(%s): %v", m.ParticipantID, err)
		}
	}
	return eng, g, &events
}

func TestLinearSerialMentionHandoff(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	eng, g, _ := setupStandardGroup(t, collab.NewMemoryStore(), clock, collabwire.RunPolicy{
		Mode: collabwire.RunPolicyModeLinear,
	})

	// Multi-mention (@p_coder @p_reviewer @p_observer) schedules serially; observer is skipped.
	postRes, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "Please check the WAL patch @p_coder and then @p_reviewer (cc @p_observer)",
		ClientID: "01937d10-0001-7000-8000-000000000010",
	})
	if err != nil {
		t.Fatalf("PostMessage: %v", err)
	}
	if postRes.Run == nil || postRes.Run.ActiveTurn == nil {
		t.Fatal("expected active linear run with a single active TurnPermit")
	}
	turn1 := *postRes.Run.ActiveTurn
	if turn1.SpeakerID != "p_coder" {
		t.Fatalf("expected p_coder to hold first TurnPermit, got %s", turn1.SpeakerID)
	}
	if len(postRes.Run.PendingQueue) != 1 || postRes.Run.PendingQueue[0] != "p_reviewer" {
		t.Fatalf("expected [p_reviewer] in pending queue (observer excluded), got %v", postRes.Run.PendingQueue)
	}

	// Out-of-turn speaker is rejected.
	forged := turn1
	forged.SpeakerID = "p_reviewer"
	if _, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit: forged,
		Text:   "Jumping the queue",
	}); !errors.Is(err, collab.ErrUnauthorizedSpeaker) {
		t.Fatalf("expected ErrUnauthorizedSpeaker for out-of-turn agent, got %v", err)
	}

	// Scoped context pack contains room messages without leaking private transcripts.
	ctxPack, err := eng.BuildTurnContext(ctx, turn1)
	if err != nil {
		t.Fatalf("BuildTurnContext: %v", err)
	}
	if len(ctxPack.RecentMessages) != 1 || ctxPack.GroupName != "Kernel Architecture" {
		t.Fatalf("unexpected context pack: %+v", ctxPack)
	}

	// p_coder completes Turn 1 -> p_reviewer receives Turn 2.
	clock.Advance(2 * time.Second)
	step1, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit:       turn1,
		Text:         "Implemented WAL batching; p99 dropped to 3.9ms.",
		ReplyTo:      postRes.Message.ID,
		EvidenceRefs: []string{"bench://wal/1"},
	})
	if err != nil {
		t.Fatalf("SubmitTurn(p_coder): %v", err)
	}
	if step1.Run.Status != collabwire.GroupRunStatusRunning || step1.Run.ActiveTurn == nil {
		t.Fatalf("expected run still running for p_reviewer, got %+v", step1.Run)
	}
	turn2 := *step1.Run.ActiveTurn
	if turn2.SpeakerID != "p_reviewer" || turn2.TurnID == turn1.TurnID {
		t.Fatalf("expected distinct TurnPermit for p_reviewer, got %+v", turn2)
	}

	// Replaying turn1 is idempotent and does not re-issue or duplicate messages.
	replay1, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit: turn1,
		Text:   "Implemented WAL batching; p99 dropped to 3.9ms.",
	})
	if err != nil {
		t.Fatalf("SubmitTurn replay: %v", err)
	}
	if !replay1.DedupeHit || replay1.Message.ID != step1.Message.ID {
		t.Fatalf("expected idempotent replay hit, got %+v", replay1)
	}

	// p_reviewer finishes Turn 2 -> queue drains and run converges cleanly.
	clock.Advance(2 * time.Second)
	step2, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit: turn2,
		Text:   "LGTM, recovery invariants hold.",
	})
	if err != nil {
		t.Fatalf("SubmitTurn(p_reviewer): %v", err)
	}
	if step2.Run.Status != collabwire.GroupRunStatusConverged || step2.Run.StopReason != collabwire.RunStopReasonCompleted || step2.Run.ActiveTurn != nil {
		t.Fatalf("expected completed linear run with nil ActiveTurn, got %+v", step2.Run)
	}
	updatedGroup, err := eng.GetGroup(ctx, g.ID)
	if err != nil {
		t.Fatalf("GetGroup: %v", err)
	}
	if updatedGroup.ActiveRunID != "" {
		t.Fatalf("expected group.ActiveRunID cleared on completion, got %q", updatedGroup.ActiveRunID)
	}
}

func TestVisibilityReactionsAndReadReceiptsNeverWakeAgents(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	eng, g, _ := setupStandardGroup(t, collab.NewMemoryStore(), clock, collabwire.RunPolicy{
		Mode: collabwire.RunPolicyModeLinear,
	})

	res, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "Sharing background notes for everyone in the room.",
	})
	if err != nil {
		t.Fatalf("PostMessage: %v", err)
	}
	if res.Run != nil {
		t.Fatalf("plain unmentioned message must not wake any agent, got run %+v", res.Run)
	}

	if _, err := eng.ToggleReaction(ctx, collabwire.ToggleReactionRequest{
		GroupID:   g.ID,
		MessageID: res.Message.ID,
		ActorID:   "p_owner",
		Key:       "agree",
	}); err != nil {
		t.Fatalf("ToggleReaction: %v", err)
	}
	if _, err := eng.AddAnnotation(ctx, collabwire.AddAnnotationRequest{
		GroupID:   g.ID,
		MessageID: res.Message.ID,
		ActorID:   "p_owner",
		Kind:      collabwire.AnnotationKindComment,
		Text:      "Pinning context",
	}); err != nil {
		t.Fatalf("AddAnnotation: %v", err)
	}
	if err := eng.MarkGroupRead(ctx, g.ID, "p_owner", res.Message.Position); err != nil {
		t.Fatalf("MarkGroupRead: %v", err)
	}

	afterGroup, err := eng.GetGroup(ctx, g.ID)
	if err != nil {
		t.Fatalf("GetGroup: %v", err)
	}
	if afterGroup.ActiveRunID != "" {
		t.Fatalf("reactions, annotations, and read receipts must never wake agents; got ActiveRunID=%s", afterGroup.ActiveRunID)
	}
}

func TestLinearPingPongStormAndCausalBudgetGuardrails(t *testing.T) {
	t.Run("ping_pong_storm_guardrail", func(t *testing.T) {
		ctx := context.Background()
		clock := newFakeClock()
		eng, g, _ := setupStandardGroup(t, collab.NewMemoryStore(), clock, collabwire.RunPolicy{
			Mode:               collabwire.RunPolicyModeLinear,
			MaxAutoHandoffs:    10,
			MaxPingPongPerPair: 2,
		})

		start, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
			GroupID:  g.ID,
			SenderID: "p_owner",
			Text:     "@p_coder kick off check",
		})
		if err != nil {
			t.Fatalf("PostMessage: %v", err)
		}
		permit := *start.Run.ActiveTurn

		// Hop 1: coder -> reviewer
		r1, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: permit, Text: "@p_reviewer thoughts?"})
		if err != nil {
			t.Fatalf("hop 1: %v", err)
		}
		// Hop 2: reviewer -> coder (1st ping-pong cycle: coder -> reviewer -> coder)
		r2, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: *r1.Run.ActiveTurn, Text: "@p_coder what about edge case?"})
		if err != nil {
			t.Fatalf("hop 2: %v", err)
		}
		// Hop 3: coder -> reviewer
		r3, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: *r2.Run.ActiveTurn, Text: "@p_reviewer fixed, check again?"})
		if err != nil {
			t.Fatalf("hop 3: %v", err)
		}
		// Hop 4: reviewer -> coder (2nd consecutive ping-pong cycle -> trips MaxPingPongPerPair=2!)
		r4, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: *r3.Run.ActiveTurn, Text: "@p_coder back to you again!"})
		if err != nil {
			t.Fatalf("hop 4: %v", err)
		}
		if r4.Run.Status != collabwire.GroupRunStatusStopped || r4.Run.StopReason != collabwire.RunStopReasonPingPongGuardrail || r4.Run.ActiveTurn != nil {
			t.Fatalf("expected ping_pong_guardrail stop, got status=%s reason=%s active=%v",
				r4.Run.Status, r4.Run.StopReason, r4.Run.ActiveTurn)
		}
	})

	t.Run("causal_budget_exhausted_guardrail", func(t *testing.T) {
		ctx := context.Background()
		clock := newFakeClock()
		eng, g, _ := setupStandardGroup(t, collab.NewMemoryStore(), clock, collabwire.RunPolicy{
			Mode:               collabwire.RunPolicyModeLinear,
			MaxAutoHandoffs:    2,
			MaxPingPongPerPair: 10,
		})
		if _, err := eng.AddMember(ctx, collabwire.AddMemberRequest{
			GroupID:       g.ID,
			ParticipantID: "p_lead",
			DisplayName:   "Lead",
			Kind:          collabwire.ParticipantKindLeaderAgent,
			Role:          collabwire.GroupMemberRoleMember,
		}); err != nil {
			t.Fatalf("AddMember(p_lead): %v", err)
		}

		start, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
			GroupID:  g.ID,
			SenderID: "p_owner",
			Text:     "@p_coder start",
		})
		if err != nil {
			t.Fatalf("PostMessage: %v", err)
		}
		// Handoff 1: coder -> reviewer (CausalHops=1 <= 2)
		h1, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: *start.Run.ActiveTurn, Text: "@p_reviewer step 1"})
		if err != nil {
			t.Fatalf("h1: %v", err)
		}
		// Handoff 2: reviewer -> lead (CausalHops=2 <= 2)
		h2, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: *h1.Run.ActiveTurn, Text: "@p_lead step 2"})
		if err != nil {
			t.Fatalf("h2: %v", err)
		}
		// Handoff 3: lead -> coder (CausalHops=3 > MaxAutoHandoffs=2 -> stops!)
		h3, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: *h2.Run.ActiveTurn, Text: "@p_coder step 3"})
		if err != nil {
			t.Fatalf("h3: %v", err)
		}
		if h3.Run.Status != collabwire.GroupRunStatusStopped || h3.Run.StopReason != collabwire.RunStopReasonCausalBudgetExhausted {
			t.Fatalf("expected causal_budget_exhausted stop, got status=%s reason=%s", h3.Run.Status, h3.Run.StopReason)
		}
	})

	t.Run("wall_clock_timeout_guardrail", func(t *testing.T) {
		ctx := context.Background()
		clock := newFakeClock()
		eng, g, _ := setupStandardGroup(t, collab.NewMemoryStore(), clock, collabwire.RunPolicy{
			Mode:           collabwire.RunPolicyModeLinear,
			MaxWallClockMs: 5_000,
		})
		start, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
			GroupID:  g.ID,
			SenderID: "p_owner",
			Text:     "@p_coder quick check",
		})
		if err != nil {
			t.Fatalf("PostMessage: %v", err)
		}
		clock.Advance(6 * time.Second)
		res, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
			Permit: *start.Run.ActiveTurn,
			Text:   "Too late",
		})
		if !errors.Is(err, collab.ErrGuardrailTripped) {
			t.Fatalf("expected ErrGuardrailTripped on wall-clock timeout, got %v", err)
		}
		if res.Run.Status != collabwire.GroupRunStatusStopped || res.Run.StopReason != collabwire.RunStopReasonTimeoutGuardrail {
			t.Fatalf("expected timeout_guardrail stop, got %+v", res.Run)
		}
	})
}

func TestOwnerTakeoverEpochFenceAndQuarantine(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	eng, g, _ := setupStandardGroup(t, collab.NewMemoryStore(), clock, collabwire.RunPolicy{
		Mode: collabwire.RunPolicyModeLinear,
	})

	start, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "@p_coder @p_reviewer analyze migration",
	})
	if err != nil {
		t.Fatalf("PostMessage: %v", err)
	}
	stalePermit := *start.Run.ActiveTurn

	// Owner hits Takeover before p_coder finishes.
	clock.Advance(time.Second)
	afterGroup, pausedRun, err := eng.Takeover(ctx, g.ID, "p_owner", "changing direction")
	if err != nil {
		t.Fatalf("Takeover: %v", err)
	}
	if afterGroup.Epoch != 2 || pausedRun == nil || pausedRun.Status != collabwire.GroupRunStatusPaused || pausedRun.ActiveTurn != nil || len(pausedRun.PendingQueue) != 0 {
		t.Fatalf("unexpected post-takeover state: group=%+v run=%+v", afterGroup, pausedRun)
	}

	// Late remote reply carrying epoch=1 arrives -> quarantined with ReturnedAfterTakeover=true and 0 advances.
	lateRes, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit: stalePermit,
		Text:   "Late analysis from epoch 1 that must not wake @p_reviewer",
	})
	if err != nil {
		t.Fatalf("SubmitTurn(stale): %v", err)
	}
	if !lateRes.Quarantined || !lateRes.Message.ReturnedAfterTakeover {
		t.Fatalf("expected late turn to be quarantined with ReturnedAfterTakeover=true, got %+v", lateRes)
	}
	if lateRes.Run.ActiveTurn != nil {
		t.Fatalf("expected 0 post-takeover turn advances, got %+v", lateRes.Run.ActiveTurn)
	}

	// Start a new run in epoch 2 and verify quarantined message is omitted from agent context packs.
	nextPost, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "@p_reviewer fresh prompt in epoch 2",
	})
	if err != nil {
		t.Fatalf("PostMessage epoch 2: %v", err)
	}
	if nextPost.Run == nil || nextPost.Run.Epoch != 2 || nextPost.Run.ActiveTurn.SpeakerID != "p_reviewer" {
		t.Fatalf("expected epoch 2 run for p_reviewer, got %+v", nextPost.Run)
	}
	pack, err := eng.BuildTurnContext(ctx, *nextPost.Run.ActiveTurn)
	if err != nil {
		t.Fatalf("BuildTurnContext epoch 2: %v", err)
	}
	for _, m := range pack.RecentMessages {
		if m.ReturnedAfterTakeover {
			t.Fatalf("quarantined post-takeover message leaked into new run context pack: %+v", m)
		}
	}
}

func TestEnsemblePersonalAgentDegradesToOwnerRelayDraft(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	eng, g, _ := setupStandardGroup(t, collab.NewMemoryStore(), clock, collabwire.RunPolicy{
		Mode: collabwire.RunPolicyModeLinear,
	})
	// Add an Ensemble personal agent without structured_reply / non_impersonating_send.
	if _, err := eng.AddMember(ctx, collabwire.AddMemberRequest{
		GroupID:       g.ID,
		ParticipantID: "p_muse",
		DisplayName:   "MuseBot",
		Kind:          collabwire.ParticipantKindPersonalAgent,
		Role:          collabwire.GroupMemberRoleMember,
		Binding: collabwire.ParticipantBinding{
			EndpointKind: collabwire.BindingEndpointKindEnsembleRelay,
			Capabilities: []collabwire.BindingCapability{collabwire.BindingCapabilityScopedContext},
		},
	}); err != nil {
		t.Fatalf("AddMember(p_muse): %v", err)
	}

	res, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "@p_muse draft external note",
	})
	if err != nil {
		t.Fatalf("PostMessage: %v", err)
	}
	if res.Run != nil {
		t.Fatalf("unnegotiated personal agent must not receive autonomous run/turn, got %+v", res.Run)
	}
	if len(res.RelayDrafts) != 1 || res.RelayDrafts[0].Kind != collabwire.GroupMessageKindRelayDraft {
		t.Fatalf("expected 1 relay_draft message for owner confirmation, got %+v", res.RelayDrafts)
	}
}

func TestFileStorePersistenceAndConcurrentRaceSafety(t *testing.T) {
	ctx := context.Background()
	snapPath := filepath.Join(t.TempDir(), "collab_state.json")
	store1, err := collab.NewFileStore(snapPath)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	clock := newFakeClock()
	eng1, g, _ := setupStandardGroup(t, store1, clock, collabwire.RunPolicy{Mode: collabwire.RunPolicyModeLinear})

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := eng1.PostMessage(ctx, collabwire.PostMessageRequest{
				GroupID:  g.ID,
				SenderID: "p_owner",
				Text:     fmt.Sprintf("concurrent note %d", idx),
				ClientID: wireids.ClientMsgID(fmt.Sprintf("01937d10-0001-7000-8000-%012d", idx)),
			})
			if err != nil {
				t.Errorf("concurrent PostMessage(%d): %v", idx, err)
			}
		}(i)
	}
	wg.Wait()

	// Reload from disk snapshot and verify all 12 messages persisted with unique positions 1..12.
	store2, err := collab.NewFileStore(snapPath)
	if err != nil {
		t.Fatalf("reload NewFileStore: %v", err)
	}
	eng2 := collab.NewEngine(store2, collab.WithClock(clock.Now))
	msgs, _, _, err := eng2.ListGroupMessages(ctx, g.ID, 0, 0, 50)
	if err != nil {
		t.Fatalf("ListGroupMessages after reload: %v", err)
	}
	if len(msgs) != 12 {
		t.Fatalf("expected 12 persisted messages after reload, got %d", len(msgs))
	}
	for i, m := range msgs {
		if m.Position != int64(i+1) {
			t.Fatalf("expected strictly monotonic position %d, got %d", i+1, m.Position)
		}
	}
}
