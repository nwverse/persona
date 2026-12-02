package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Path 1: Private ("Just me") non-six-class IxPermission must stay app-only (0 phone pushes,
// 0 agent_permission in card ledger, never routed to a supervisor) across supervising
// conversations, unsupervised open-todo sessions, and supervised open-todo sessions.
// Six-class private permissions (e.g. OutwardWrite) still push under their six-class source.
func TestPrivatePermissionStaysAppOnlyAcrossAllSessions(t *testing.T) {
	t.Run("supervising_conversation_private_permission_no_push", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor = "bg1" })
		now := time.Now().UTC()

		ix := proto.Interaction{
			ID: "ix_priv_main", MachineID: "server", SessionID: "conv1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
			Private:   true,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		waitFor(t, "private main permission shown on apps", func() bool {
			return e.lastShown(ix.ID).ID == ix.ID
		})
		e.settle()

		if shown := e.lastShown(ix.ID); shown.Delegating {
			t.Fatalf("private main permission should not be delegating: %+v", shown)
		}
		if hasRelayFrom(e.s, "bg1", cardAgentPermission, "interaction_id="+ix.ID) {
			t.Fatal("private main permission leaked to background supervisor")
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("private main permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("private main permission recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := true
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("unsupervised_open_todo_private_permission_no_push", func(t *testing.T) {
		e := newRouteEnv(t, nil, false)
		ctx := context.Background()
		unsupervisedTodo, err := e.s.createTodo(ctx, "Unsupervised work", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.s.linkTodoAgent(ctx, unsupervisedTodo.ID, "mac", "unsup-worker", "Worker", "/code/app", "claude"); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_priv_unsup_todo", MachineID: "mac", SessionID: "unsup-worker",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "go test ./...",
			Private:   true,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		waitFor(t, "private unsupervised-todo permission shown", func() bool {
			return e.lastShown(ix.ID).ID == ix.ID
		})
		e.settle()

		if shown := e.lastShown(ix.ID); shown.Delegating {
			t.Fatalf("private unsupervised-todo permission should not be delegating: %+v", shown)
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("private unsupervised-todo permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("private unsupervised-todo permission recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := true
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("supervised_open_todo_private_permission_never_routes_or_pushes", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_priv_supervised", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "cat secret_notes.txt",
			Private:   true,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		if _, _, _, ok := e.s.askLadder(context.Background(), ix); ok {
			t.Fatal("askLadder routed a private permission to a supervisor")
		}
		done := e.raise(ix)
		waitFor(t, "private supervised permission shown", func() bool {
			return e.lastShown(ix.ID).ID == ix.ID
		})
		e.settle()

		if shown := e.lastShown(ix.ID); shown.Delegating {
			t.Fatalf("private supervised permission was marked delegating: %+v", shown)
		}
		if len(e.f.noticesTo("lead1")) != 0 || len(e.f.noticesTo("conv1")) != 0 {
			t.Fatalf("private supervised permission notified supervisor: lead1=%d conv1=%d", len(e.f.noticesTo("lead1")), len(e.f.noticesTo("conv1")))
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("private supervised permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("private supervised permission recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := true
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("private_six_class_outward_permission_still_pushes_classified", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_priv_outward", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "mail_send", OutwardWrite: true,
			Private:   true,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		waitFor(t, "private outward permission pushed", func() bool { return e.pushesOf(ix.ID) == 1 })
		waitFor(t, "private outward recorded as outbound_write", func() bool {
			return cardsToday(t, e.s)[cardOutboundWrite].N == 1
		})
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("private outward permission recorded category-0 bugs: %+v", tally.Bugs)
		}
		allow := false
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})
}

// Path 2: Already-escalated permissions preserve persisted escalation metadata (why_owner/level)
// across re-announcements and pending reminders; escalateCardWake in-app fallbacks stay app-only
// on re-announcement; and unpushed in-app cards never receive a pending reminder push.
func TestEscalatedPermissionPreservesMetadataAndInAppFallbackNeverPushes(t *testing.T) {
	t.Run("explicit_task_escalation_reannounce_after_restart_keeps_why_owner", func(t *testing.T) {
		st := newFleetMem()
		e := newRouteEnv(t, st, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_esc_reannounce", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git push --force",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		waitFor(t, "card routed to lead1", func() bool { return e.lastShown(ix.ID).Delegating })

		if _, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{
			"todo_id":   e.todo.ID,
			"reason":    "Rewrites shared history",
			"recommend": "Confirm before force-pushing",
			"why_owner": whyIrreversible,
		}); err != nil {
			t.Fatalf("ask_escalate: %v", err)
		}
		waitFor(t, "initial escalation push", func() bool { return e.pushesOf(ix.ID) == 1 })
		waitFor(t, "initial escalation recorded as ask_escalated_irreversible", func() bool {
			return cardsToday(t, e.s)[cardAskEscalatedIrreversible].N == 1
		})

		// Simulate manager restart before owner answers: fresh Service reading persisted escalated_asks.v1.
		restarted := New(Options{Hub: e.f, Store: func() Store { return st }, Logf: testLogf(t)})
		withSettings(t, e.f, restarted)
		setSettings(t, restarted, func(v *Settings) { v.Main, v.MachineID, v.Leaders = "conv1", "server", []string{"lead1"} })

		ix2 := ix
		ix2.CreatedAt = now.Add(time.Second)
		done2 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := restarted.waitInteraction(context.Background(), ix2)
			done2 <- r
		}()
		waitFor(t, "re-announced escalated card pushed", func() bool { return e.pushesOf(ix.ID) == 2 })
		waitFor(t, "re-announced escalation recorded as ask_escalated_irreversible", func() bool {
			return cardsToday(t, restarted)[cardAskEscalatedIrreversible].N == 2
		})
		e.settle()
		if tally := todayLedgerTally(t, restarted); tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
			t.Fatalf("re-announced escalated card produced category-0 bugs: %+v", tally.Bugs)
		}

		allow := false
		if err := restarted.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done2)
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("standalone_escalation_reannounce_keeps_why_owner_and_resolves_cleanly", func(t *testing.T) {
		st := newFleetMem()
		e := newRouteEnv(t, st, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_standalone_esc_reannounce", MachineID: "mac", SessionID: "standalone-agent",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "gh release create v1.0",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		e.noticeWith("conv1", "interaction_id="+ix.ID)

		if _, err := runJSON(t, e.s, "conv1", "ask_escalate", map[string]any{
			"interaction_id": ix.ID,
			"reason":         "Publishes a public release tag",
			"recommend":      "Confirm release notes",
			"why_owner":      whyVisible,
		}); err != nil {
			t.Fatalf("standalone ask_escalate: %v", err)
		}
		waitFor(t, "standalone escalation push", func() bool { return e.pushesOf(ix.ID) == 1 })
		waitFor(t, "standalone escalation recorded as outward", func() bool {
			return cardsToday(t, e.s)[cardAskEscalatedOutward].N == 1
		})

		// Simulate manager restart before answer: fresh Service reading persisted escalated_asks.v1.
		restarted := New(Options{Hub: e.f, Store: func() Store { return st }, Logf: testLogf(t)})
		withSettings(t, e.f, restarted)
		setSettings(t, restarted, func(v *Settings) { v.Main, v.MachineID, v.Leaders = "conv1", "server", []string{"lead1"} })

		ix2 := ix
		ix2.CreatedAt = now.Add(time.Second)
		done2 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := restarted.waitInteraction(context.Background(), ix2)
			done2 <- r
		}()
		waitFor(t, "re-announced standalone escalation pushed", func() bool { return e.pushesOf(ix.ID) == 2 })
		waitFor(t, "re-announced standalone escalation recorded as outward", func() bool {
			return cardsToday(t, restarted)[cardAskEscalatedOutward].N == 2
		})
		e.settle()
		if tally := todayLedgerTally(t, restarted); tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
			t.Fatalf("re-announced standalone escalated card produced category-0 bugs: %+v", tally.Bugs)
		}

		allow := true
		res := proto.Resolution{Allow: &allow}
		if err := restarted.resolve(ix.ID, res); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done2)
		restarted.escalatedResolved(context.Background(), ix2, res, "resolved")
		if restarted.wasEscalated(context.Background(), ix2) {
			t.Fatal("standalone escalation entry was not cleaned up on resolve")
		}
		if err := e.s.resolve(ix.ID, res); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("escalateCardWake_in_app_fallback_reannounce_never_pushes", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_wake_inapp", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "go test ./...",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan proto.Resolution, 1)
		go func() {
			r, _ := e.s.waitInteraction(ctx, ix)
			done <- r
		}()
		e.waitPendingID(ix.ID)
		waitFor(t, "card routed to lead1", func() bool { return e.lastShown(ix.ID).Delegating })

		e.s.fleet.mu.Lock()
		p := e.s.fleet.interactions[ix.ID]
		p.route.ladder = []string{"lead1"} // single rung so escalateCardWake falls back to in-app controls
		heldAt := p.route.held
		e.s.fleet.mu.Unlock()

		wake := cardWake{
			To: "lead1",
			Msg: relayMsg{
				Card:       ix.ID,
				CardRouted: true,
				At:         heldAt,
			},
		}
		if !e.s.escalateCardWake(context.Background(), "server", wake) {
			t.Fatal("escalateCardWake returned false")
		}
		if e.pushesOf(ix.ID) != 0 {
			t.Fatalf("escalateCardWake pushed %d times, want 0", e.pushesOf(ix.ID))
		}

		// Re-announce the same card (e.g., runtime resync): must stay app-only, 0 pushes.
		e.s.fleet.mu.Lock()
		delete(e.s.fleet.interactions, ix.ID)
		e.s.fleet.mu.Unlock()
		cancel()
		answerOf(t, done)

		ix2 := ix
		ix2.CreatedAt = now.Add(time.Second)
		done2 := e.raise(ix2)
		waitFor(t, "re-announced wake-fallback card shown", func() bool {
			return e.lastShown(ix.ID).CreatedAt.Equal(ix2.CreatedAt)
		})
		e.settle()
		if e.pushesOf(ix.ID) != 0 {
			t.Fatalf("re-announced in-app wake fallback pushed %d times, want 0", e.pushesOf(ix.ID))
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("in-app wake fallback recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := false
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done2)
	})

	t.Run("explicit_escalation_reminder_keeps_why_owner_and_unpushed_card_never_reminds", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			now := time.Now().UTC()

			// 1. An unpushed in-app-only card must never fire a pending reminder push.
			inApp := proto.Interaction{
				ID: "ix_inapp_no_remind", MachineID: "mac", SessionID: "s1",
				Kind: proto.IxPermission, ToolName: "Bash", Summary: "ls",
				CreatedAt: now, ExpiresAt: now.Add(2 * time.Hour),
			}
			ft.s.fleet.mu.Lock()
			ft.s.ixMapLocked()[inApp.ID] = &pending{ix: inApp, told: true, done: make(chan proto.Resolution, 1)}
			ft.s.fleet.mu.Unlock()
			ft.s.armPendingReminder(inApp)
			elapse(pendingReminderDelay + time.Second)
			if got := ft.pushesOf(assistantwire.NotifyInput, 1, 0); len(got) != 0 {
				t.Fatalf("unpushed in-app card fired %d reminder pushes, want 0", len(got))
			}

			// 2. An explicitly escalated card's reminder push keeps its escalation why_owner.
			escIx := proto.Interaction{
				ID: "ix_esc_remind", MachineID: "mac", SessionID: "s1",
				Kind: proto.IxPermission, ToolName: "Bash", Summary: "git push --force",
				CreatedAt: now, ExpiresAt: now.Add(2 * time.Hour),
			}
			ft.s.fleet.mu.Lock()
			ft.s.ixMapLocked()[escIx.ID] = &pending{
				ix:    escIx,
				route: &askRoute{todo: "todo_1", machine: "server", ladder: []string{"lead1"}, routedAt: now, since: now, held: now},
				done:  make(chan proto.Resolution, 1),
			}
			ft.s.fleet.mu.Unlock()
			ft.s.ringAsks("todo_1", []string{escIx.ID}, &proto.Delegate{Reason: "Rewrites shared history"}, escalation{
				level:    assistantwire.LevelP0,
				whyOwner: whyIrreversible,
			})
			synctest.Wait()
			if got := ft.pushesOf(assistantwire.NotifyInput, 1, 0); len(got) != 1 {
				t.Fatalf("initial escalated pushes = %d, want 1", len(got))
			}
			ft.s.armPendingReminder(escIx)
			elapse(pendingReminderDelay + time.Second)
			if got := ft.pushesOf(assistantwire.NotifyInput, 2, 0); len(got) != 2 {
				t.Fatalf("escalated card reminder pushes = %d, want 2 (initial + 1 reminder)", len(got))
			}
			synctest.Wait()
			tally := todayLedgerTally(t, ft.s)
			if tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
				t.Fatalf("escalated reminder recorded category-0 bugs: %+v", tally.Bugs)
			}
			if tally.BySource[cardCatIrreversible][cardAskEscalatedIrreversible] != 2 {
				t.Fatalf("escalated reminder tally = %+v, want ask_escalated_irreversible=2", tally)
			}
		})
	})
}

// Path 3: IxPermission with Elicitation != nil (without Secret/Fields) stamps DecisionInPerson
// at nodeInteraction and syncCodexInteractions ingress, counting as owner_in_person (category 6).
func TestPermissionWithElicitationClassifiedAsInPerson(t *testing.T) {
	elicit := &proto.Elicitation{Message: "Complete device sign-in"}
	if got := permissionDecisionClass(proto.Interaction{
		Kind: proto.IxPermission, ToolName: "mcp_auth", Elicitation: elicit,
	}); got != proto.DecisionInPerson {
		t.Fatalf("permissionDecisionClass(Elicitation) = %q, want %q", got, proto.DecisionInPerson)
	}

	e := newRouteEnv(t, nil, true)
	now := time.Now().UTC()

	nodeIx := proto.Interaction{
		ID: "ix_node_elicit_perm", MachineID: "mac", SessionID: "standalone-agent",
		Kind: proto.IxPermission, ToolName: "mcp_auth", Elicitation: elicit,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	done := make(chan proto.Resolution, 1)
	go func() {
		r, _ := e.s.nodeInteraction(context.Background(), nodeIx)
		done <- r
	}()
	waitFor(t, "node elicitation permission pushed", func() bool { return e.pushesOf(nodeIx.ID) == 1 })
	waitFor(t, "node elicitation permission recorded as owner_in_person", func() bool {
		return cardsToday(t, e.s)[cardOwnerInPerson].N == 1
	})

	codexIx := proto.Interaction{
		ID: "cx_elicit_perm", SessionID: "standalone-codex",
		Kind: proto.IxPermission, ToolName: "mcp_auth", Elicitation: elicit,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	params, _ := json.Marshal(map[string]any{"interactions": []proto.Interaction{codexIx}})
	e.s.syncCodexInteractions("mac", params)
	waitFor(t, "codex elicitation permission pushed", func() bool { return e.pushesOf(codexIx.ID) == 1 })
	waitFor(t, "codex elicitation permission recorded as owner_in_person", func() bool {
		return cardsToday(t, e.s)[cardOwnerInPerson].N == 2
	})
	e.settle()

	if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
		t.Fatalf("elicitation permission recorded category-0 bugs: %+v", tally.Bugs)
	}

	allow := false
	if err := e.s.resolve(nodeIx.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

// Path 4: Anti-spoofing in syncCodexInteractions (manager-owned fields stripped) and
// orcaOwnerItemCard (only IxQuestion, never IxPermission).
func TestCodexAndOrcaPermissionAntiSpoofing(t *testing.T) {
	t.Run("codex_strips_owner_proposal_and_manager_owned_fields", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		spoofed := proto.Interaction{
			ID: "cx_spoof_owner_prop", SessionID: "standalone-codex",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
			OwnerProposal:        true,
			ApprovalBatchID:      "batch_spoof",
			ApprovalItemID:       "item_spoof",
			NoExpiry:             true,
			OwnerApprovalPhrases: []string{"approve"},
			Delegating:           true,
			PushLevel:            assistantwire.LevelP0,
			NoHandBack:           true,
			CreatedAt:            now, ExpiresAt: now.Add(time.Hour),
		}
		params, _ := json.Marshal(map[string]any{"interactions": []proto.Interaction{spoofed}})
		e.s.syncCodexInteractions("mac", params)

		e.noticeWith("conv1", "interaction_id="+spoofed.ID)
		e.settle()

		shown := e.lastShown(spoofed.ID)
		if shown.OwnerProposal || shown.ApprovalBatchID != "" || shown.ApprovalItemID != "" ||
			shown.NoExpiry || len(shown.OwnerApprovalPhrases) != 0 || shown.PushLevel != "" || shown.NoHandBack {
			t.Fatalf("syncCodexInteractions left spoofed manager-owned fields intact: %+v", shown)
		}
		if !shown.Delegating {
			t.Fatalf("spoofed codex permission bypassed supervisor routing: %+v", shown)
		}
		if n := e.pushesOf(spoofed.ID); n != 0 {
			t.Fatalf("spoofed codex permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("spoofed codex permission recorded category-0 bugs: %+v", tally.Bugs)
		}
	})

	t.Run("orcaOwnerItemCard_only_matches_questions_not_permissions", func(t *testing.T) {
		if !orcaOwnerItemCard(proto.Interaction{ID: "orcaitem_q1", Kind: proto.IxQuestion}) {
			t.Fatal("orcaOwnerItemCard must still match IxQuestion with orcaitem_ prefix")
		}
		if orcaOwnerItemCard(proto.Interaction{ID: "orcaitem_p1", Kind: proto.IxPermission}) {
			t.Fatal("orcaOwnerItemCard matched IxPermission")
		}

		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "orcaitem_spoof_perm", MachineID: "mac", SessionID: "standalone-agent",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		e.noticeWith("conv1", "interaction_id="+ix.ID)
		e.settle()

		if !e.lastShown(ix.ID).Delegating {
			t.Fatalf("orcaitem_ permission bypassed supervisor routing: %+v", e.lastShown(ix.ID))
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("orcaitem_ permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("orcaitem_ permission recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := false
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})
}

// Path 5: Stale, already-claimed, already-told, or cancelled IxPermission cards must not fall
// through routeAsk or tell into an owner phone push.
func TestStaleClaimedOrToldPermissionDoesNotPush(t *testing.T) {
	t.Run("routeAsk_returns_true_and_announce_does_not_push_claimed_or_gone_card", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()

		// Claimed supervised permission.
		claimed := askPermission("ix_race_claimed", "worker-1")
		claimed.CreatedAt = now
		e.s.fleet.mu.Lock()
		e.s.ixMapLocked()[claimed.ID] = &pending{ix: claimed, claimed: true, done: make(chan proto.Resolution, 1)}
		e.s.fleet.mu.Unlock()
		if !e.s.routeAsk(claimed) {
			t.Fatal("routeAsk returned false for an already-claimed card")
		}
		e.s.announce(claimed)

		// Gone (cancelled) supervised permission.
		gone := askPermission("ix_race_gone", "worker-1")
		gone.CreatedAt = now
		if !e.s.routeAsk(gone) {
			t.Fatal("routeAsk returned false for a cancelled/missing supervised card")
		}
		e.s.announce(gone)

		e.settle()
		if e.pushesOf(claimed.ID) != 0 || e.pushesOf(gone.ID) != 0 {
			t.Fatalf("stale supervised permissions pushed: claimed=%d gone=%d", e.pushesOf(claimed.ID), e.pushesOf(gone.ID))
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("stale supervised permissions recorded category-0 bugs: %+v", tally.Bugs)
		}
	})

	t.Run("tell_ignores_registered_claimed_told_or_superseded_card", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()

		cases := []struct {
			name string
			ix   proto.Interaction
			live *pending
		}{
			{
				name: "claimed",
				ix:   proto.Interaction{ID: "ix_tell_claimed", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
				live: &pending{ix: proto.Interaction{ID: "ix_tell_claimed", CreatedAt: now}, claimed: true},
			},
			{
				name: "already_told",
				ix:   proto.Interaction{ID: "ix_tell_told", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
				live: &pending{ix: proto.Interaction{ID: "ix_tell_told", CreatedAt: now}, told: true},
			},
			{
				name: "superseded_created_at",
				ix:   proto.Interaction{ID: "ix_tell_old", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
				live: &pending{ix: proto.Interaction{ID: "ix_tell_old", CreatedAt: now.Add(time.Second)}},
			},
		}
		for _, tc := range cases {
			e.s.fleet.mu.Lock()
			e.s.ixMapLocked()[tc.ix.ID] = tc.live
			e.s.fleet.mu.Unlock()
			e.s.tell(tc.ix)
		}
		e.settle()
		for _, tc := range cases {
			if n := e.pushesOf(tc.ix.ID); n != 0 {
				t.Fatalf("tell(%s) pushed %d times, want 0", tc.name, n)
			}
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("tell on stale cards recorded category-0 bugs: %+v", tally.Bugs)
		}
	})
}

// Path 6: askTick empty-ladder fallback and quietNoticeRefused must never push internal or
// supervisor-routed IxPermission cards to the owner as agent_permission.
func TestAskTickEmptyLadderAndQuietNoticeRefusedDoNotPushInternalPermission(t *testing.T) {
	t.Run("askTick_empty_ladder_internal_permission_reroutes_without_push", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_empty_ladder", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		e.s.fleet.mu.Lock()
		e.s.ixMapLocked()[ix.ID] = &pending{
			ix:    ix,
			route: &askRoute{todo: e.todo.ID, machine: "server", ladder: nil, routedAt: now, since: now, held: now},
			done:  make(chan proto.Resolution, 1),
		}
		e.s.fleet.mu.Unlock()

		e.s.askTick(now.Add(time.Minute))
		e.noticeWith("lead1", "interaction_id="+ix.ID)
		e.settle()

		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("askTick empty-ladder internal permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("askTick empty-ladder recorded category-0 bugs: %+v", tally.Bugs)
		}
	})

	t.Run("quietNoticeRefused_skips_routed_and_reroutes_internal_permissions", func(t *testing.T) {
		e := newRouteEnv(t, nil, false)
		on := true
		setSettings(t, e.s, func(v *Settings) { v.MainTasksQuiet = &on })
		now := time.Now().UTC()

		// 1. Already supervisor-routed card referenced by msg.Card: must not push.
		routedIx := proto.Interaction{
			ID: "ix_quiet_routed", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git diff",
			Delegating: true,
			CreatedAt:  now, ExpiresAt: now.Add(time.Hour),
		}
		e.s.fleet.mu.Lock()
		e.s.ixMapLocked()[routedIx.ID] = &pending{
			ix:    routedIx,
			route: &askRoute{todo: e.todo.ID, machine: "server", ladder: []string{"conv1"}, routedAt: now, since: now, held: now},
			done:  make(chan proto.Resolution, 1),
		}
		e.s.fleet.mu.Unlock()
		e.s.quietNoticeRefused(context.Background(), relayMsg{From: e.todo.ID, State: "needs", Card: routedIx.ID})

		// 2. Unrouted internal permission found via newestTaskCard (empty msg.Card): must hand to reviewer, not push.
		internalIx := proto.Interaction{
			ID: "ix_quiet_internal", MachineID: "mac", SessionID: "worker-2",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "go vet ./...",
			CreatedAt: now.Add(time.Second), ExpiresAt: now.Add(time.Hour),
		}
		e.s.fleet.mu.Lock()
		e.s.ixMapLocked()[internalIx.ID] = &pending{ix: internalIx, done: make(chan proto.Resolution, 1)}
		e.s.fleet.mu.Unlock()
		e.s.quietNoticeRefused(context.Background(), relayMsg{From: e.todo.ID, State: "needs"})
		e.noticeWith("conv1", "interaction_id="+internalIx.ID)

		// 3. Genuine six-class outward permission on quiet task still pushes classified when notice refused.
		outwardIx := proto.Interaction{
			ID: "ix_quiet_outward", MachineID: "mac", SessionID: "worker-2",
			Kind: proto.IxPermission, ToolName: "mail_send", OutwardWrite: true,
			CreatedAt: now.Add(2 * time.Second), ExpiresAt: now.Add(time.Hour),
		}
		e.s.fleet.mu.Lock()
		e.s.ixMapLocked()[outwardIx.ID] = &pending{ix: outwardIx, done: make(chan proto.Resolution, 1)}
		e.s.fleet.mu.Unlock()
		e.s.quietNoticeRefused(context.Background(), relayMsg{From: e.todo.ID, State: "needs", Card: outwardIx.ID})
		waitFor(t, "quiet refused outward permission pushed", func() bool { return e.pushesOf(outwardIx.ID) == 1 })
		waitFor(t, "quiet refused outward recorded as outbound_write", func() bool {
			return cardsToday(t, e.s)[cardOutboundWrite].N == 1
		})
		e.settle()

		if e.pushesOf(routedIx.ID) != 0 || e.pushesOf(internalIx.ID) != 0 {
			t.Fatalf("quietNoticeRefused pushed internal/routed permissions: routed=%d internal=%d",
				e.pushesOf(routedIx.ID), e.pushesOf(internalIx.ID))
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("quietNoticeRefused recorded category-0 bugs: %+v", tally.Bugs)
		}
	})
}

// Path 7: nonOwnerCardTarget resolves an assistant conversation (supervisorAboveTask / Main)
// instead of a raw leaderRef for agentSupervised workers, and handNonOwnerCard closes
// self-targeted cards unanswered rather than falling through to an owner push.
func TestAgentSupervisedWorkerPermissionTargetAndSelfTargetNoOwnerPush(t *testing.T) {
	t.Run("agent_supervised_worker_resolves_assistant_supervisor_not_leader_ref", func(t *testing.T) {
		e := newRouteEnv(t, nil, false)
		ctx := context.Background()

		leaderTodo, err := e.s.createTodo(ctx, "Leader task", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.s.superviseTodo(ctx, leaderTodo.ID, "conv1", nil, 0); err != nil {
			t.Fatal(err)
		}
		if err := e.s.linkTodoAgentWithSource(ctx, leaderTodo.ID, "mac", "task-leader-1", "Leader", "/code/app", "claude", "", sourceLeader, ""); err != nil {
			t.Fatal(err)
		}
		workerTodo, err := e.s.createTodo(ctx, "Worker task", "", leaderRef("mac", "task-leader-1"), "")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.s.superviseTodo(ctx, workerTodo.ID, leaderRef("mac", "task-leader-1"), nil, 0); err != nil {
			t.Fatal(err)
		}
		if err := e.s.linkTodoAgent(ctx, workerTodo.ID, "mac", "sub-worker-1", "Worker", "/code/app", "claude"); err != nil {
			t.Fatal(err)
		}

		target, standalone := e.s.nonOwnerCardTarget(ctx, "mac", "sub-worker-1")
		if standalone {
			t.Fatal("agent-supervised worker reported standalone=true")
		}
		if target != "conv1" {
			t.Fatalf("nonOwnerCardTarget(agent-supervised worker) = %q, want conv1 (never raw leaderRef)", target)
		}

		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_agent_sup_worker_perm", MachineID: "mac", SessionID: "sub-worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "go test ./...",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		e.noticeWith("conv1", "interaction_id="+ix.ID)
		e.settle()

		if !e.lastShown(ix.ID).Delegating {
			t.Fatalf("agent-supervised worker permission was not routed: %+v", e.lastShown(ix.ID))
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("agent-supervised worker permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("agent-supervised worker permission recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := true
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("self_target_reviewer_closes_unanswered_without_owner_push", func(t *testing.T) {
		e := newRouteEnv(t, nil, false)
		// Configure Main without a BackgroundSupervisor and with no machine available to start one.
		e.settle()
		e.f.mu.Lock()
		e.f.hello.Assistant.MachineID = ""
		e.f.mu.Unlock()
		setSettings(t, e.s, func(v *Settings) {
			v.Main = "conv1"
			v.BackgroundSupervisor = ""
			v.MachineID = ""
		})
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_self_target_perm", MachineID: "server", SessionID: "conv1",
			Kind: proto.IxPermission, ToolName: "Read", Summary: "/tmp/file.txt",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := make(chan proto.Resolution, 1)
		go func() {
			r, _ := e.s.waitInteraction(context.Background(), ix)
			done <- r
		}()
		res := answerOf(t, done)
		e.settle()

		if !res.Dismiss || res.Reason != "internal_reviewer_unavailable" {
			t.Fatalf("self-targeted permission without reviewer resolved as %+v, want Dismiss(internal_reviewer_unavailable)", res)
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("self-targeted permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("self-targeted permission recorded category-0 bugs: %+v", tally.Bugs)
		}
	})
}
