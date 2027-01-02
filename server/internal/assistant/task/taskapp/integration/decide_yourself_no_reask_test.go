package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
)

func decideYourselfDecision(whyOwner, headline, reason string, opts []map[string]any) map[string]any {
	return map[string]any{
		"verdict":         "needs_user",
		"why_owner":       whyOwner,
		"headline":        headline,
		"reason":          reason,
		"prior_decision":  "none",
		"new_context":     "New rollout telemetry changed the risk profile for this step.",
		"recommend":       opts[0]["label"],
		"cost_of_waiting": "Holds the next rollout step.",
		"options":         opts,
	}
}

func answerYouDecide(t *testing.T, fx *dispositionFixture, todoID string) {
	t.Helper()
	askedAt, _, open := fx.readAsk(todoID)
	if !open || askedAt == "" {
		t.Fatalf("expected an open ask on %s before answering decide_yourself", todoID)
	}
	code, body := fx.httpJSON(http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]any{
		"asked_at": askedAt,
		"response": "decide_yourself",
	})
	if code != http.StatusOK {
		t.Fatalf("POST /accept decide_yourself = %d: %s", code, body)
	}
}

func TestYouDecideBlocksRewordedReversibleNeedsUserInSameRound(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.seedTodo(db.TodoRow{ID: "todo_rev", Title: "Rollout order", Origin: "conv1"}, &db.TodoSupervisionRow{
		TodoID: "todo_rev", Supervisor: "conv1", SupervisorSource: "manual", State: "pending_review",
		DoneWhen: []string{"Rollout complete"},
	})

	// 1. Ask a reversible decision (priority).
	first := decideYourselfDecision("priority", "Ship canary first?", "Should we start with canary or go straight to full rollout?", []map[string]any{
		{"label": "Canary first", "leads_to": "Limits blast radius to 10%"},
		{"label": "Full rollout", "leads_to": "Ships everywhere immediately"},
	})
	first["todo_id"] = "todo_rev"
	if res := fx.tool("conv1", "task_review", first); res.IsError {
		t.Fatalf("first reversible needs_user failed: %+v", res)
	}

	// 2. Owner answers "You decide".
	answerYouDecide(t, fx, "todo_rev")

	// 3. Reworded reversible decisions (different headline, reason, options, and reversible why_owner) must ALL be refused.
	for _, tc := range []struct {
		name     string
		whyOwner string
		headline string
		reason   string
	}{
		{"reworded priority", "priority", "Pick batch cadence?", "Would you prefer two waves or a single wave for the deployment?"},
		{"switched to acceptance", "acceptance", "Check layout spacing?", "Is the new card spacing acceptable before we merge?"},
		{"switched to only_owner_knows", "only_owner_knows", "Confirm target region?", "Which staging cluster should we use for the dry run?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retry := decideYourselfDecision(tc.whyOwner, tc.headline, tc.reason, []map[string]any{
				{"label": "Option Alpha", "leads_to": "Uses wave A first"},
				{"label": "Option Beta", "leads_to": "Uses wave B first"},
			})
			retry["todo_id"] = "todo_rev"
			res := fx.tool("conv1", "task_review", retry)
			if !res.IsError || !strings.Contains(res.Content[0].Text, "You decide") {
				t.Fatalf("%s should be refused after You decide in same round, got: %+v", tc.name, res)
			}
		})
	}

	// 4. A genuinely NEW irreversible question in the same round is evaluated by the NEW card's why_owner:
	// refused with 3 options, allowed with 2 options (plain approval).
	irrev3 := decideYourselfDecision("irreversible", "Delete legacy archive table?", "Deleting the legacy archive table frees 80 GB and cannot be undone.", []map[string]any{
		{"label": "Delete now", "leads_to": "Drops legacy rows permanently"},
		{"label": "Archive cold", "leads_to": "Moves rows to cold bucket"},
		{"label": "Keep table", "leads_to": "Leaves disk at 95%"},
	})
	irrev3["todo_id"] = "todo_rev"
	if res := fx.tool("conv1", "task_review", irrev3); !res.IsError || !strings.Contains(res.Content[0].Text, "exactly two options") {
		t.Fatalf("new irreversible 3-option decision should require 2 options, got: %+v", res)
	}

	irrev2 := decideYourselfDecision("irreversible", "Approve deleting legacy archive table?", "Deleting the legacy archive table cannot be undone.", []map[string]any{
		{"label": "Approve delete", "leads_to": "Drops legacy rows permanently and frees 80 GB"},
		{"label": "Keep table", "leads_to": "Keeps legacy rows; disk stays at 95%"},
	})
	irrev2["todo_id"] = "todo_rev"
	if res := fx.tool("conv1", "task_review", irrev2); res.IsError {
		t.Fatalf("new irreversible 2-option decision after reversible You decide must be allowed, got: %+v", res)
	}
}

func TestYouDecideOnIrreversibleBlocksReversibleAndKeepsTwoOptionConfirm(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.seedTodo(db.TodoRow{ID: "todo_irrev", Title: "Drop old table", Origin: "conv1"}, &db.TodoSupervisionRow{
		TodoID: "todo_irrev", Supervisor: "conv1", SupervisorSource: "manual", State: "pending_review",
		DoneWhen: []string{"Table decision handled"},
	})

	first := decideYourselfDecision("irreversible", "Drop old production table?", "Dropping the old production table cannot be undone.", []map[string]any{
		{"label": "Drop now", "leads_to": "Frees 40 GB permanently"},
		{"label": "Snapshot first", "leads_to": "Delays cleanup by 1 day"},
		{"label": "Keep table", "leads_to": "Disk fills in two weeks"},
	})
	first["todo_id"] = "todo_irrev"
	if res := fx.tool("conv1", "task_review", first); res.IsError {
		t.Fatalf("first irreversible needs_user failed: %+v", res)
	}
	answerYouDecide(t, fx, "todo_irrev")

	// Trying to ask a reversible question in the same round must be refused even though prev was irreversible.
	rev := decideYourselfDecision("priority", "Rename cleanup script?", "Should we rename the cleanup helper while we wait?", []map[string]any{
		{"label": "Rename", "leads_to": "Updates script name"},
		{"label": "Keep name", "leads_to": "No rename"},
	})
	rev["todo_id"] = "todo_irrev"
	if res := fx.tool("conv1", "task_review", rev); !res.IsError || !strings.Contains(res.Content[0].Text, "You decide") {
		t.Fatalf("reversible question after irreversible You decide should be refused, got: %+v", res)
	}

	// Restating as a 2-option plain irreversible approval is allowed.
	confirm := decideYourselfDecision("irreversible", "Approve dropping old production table?", "Dropping the old production table cannot be undone.", []map[string]any{
		{"label": "Approve drop", "leads_to": "Permanently deletes old rows and frees 40 GB"},
		{"label": "Do not drop", "leads_to": "Keeps old table; disk fills in two weeks"},
	})
	confirm["todo_id"] = "todo_irrev"
	if res := fx.tool("conv1", "task_review", confirm); res.IsError {
		t.Fatalf("2-option irreversible confirmation refused: %+v", res)
	}
}

func TestYouDecideLiftedByNewOwnerMessageOrNewRound(t *testing.T) {
	t.Run("new owner message in supervisor conversation lifts restriction", func(t *testing.T) {
		fx := newDispositionFixture(t)
		fx.seedTodo(db.TodoRow{ID: "todo_msg", Title: "Rollout plan", Origin: "conv1"}, &db.TodoSupervisionRow{
			TodoID: "todo_msg", Supervisor: "conv1", SupervisorSource: "manual", State: "pending_review",
			DoneWhen: []string{"Plan finalized"},
		})

		first := decideYourselfDecision("priority", "Start with region A?", "Choose rollout order.", []map[string]any{
			{"label": "Region A", "leads_to": "Starts in region A"},
			{"label": "Region B", "leads_to": "Starts in region B"},
		})
		first["todo_id"] = "todo_msg"
		if res := fx.tool("conv1", "task_review", first); res.IsError {
			t.Fatalf("first needs_user failed: %+v", res)
		}
		answerYouDecide(t, fx, "todo_msg")

		// Backdate OwnerResponseAt in the store and reload so the new owner message is strictly newer without sleeping.
		fx.store.mu.Lock()
		sup := fx.store.sups["todo_msg"]
		var reviews []map[string]any
		if err := json.Unmarshal(sup.Reviews, &reviews); err != nil {
			fx.store.mu.Unlock()
			t.Fatal(err)
		}
		reviews[len(reviews)-1]["owner_response_at"] = time.Now().UTC().Add(-time.Minute)
		sup.Reviews, _ = json.Marshal(reviews)
		fx.store.sups["todo_msg"] = sup
		fx.store.mu.Unlock()
		fx.s = newService(assistant.Options{
			Hub:   fx.hub,
			Store: func() assistant.Store { return fx.store },
			Logf:  func(string, ...any) {},
		})
		fx.s.UserSpokeMessage(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: "conv1"}, "Actually let me pick the schedule.", "msg-new-1", true)

		next := decideYourselfDecision("priority", "Pick afternoon or evening window?", "Owner asked to pick the rollout window.", []map[string]any{
			{"label": "Afternoon", "leads_to": "Runs at 14:00"},
			{"label": "Evening", "leads_to": "Runs at 20:00"},
		})
		next["todo_id"] = "todo_msg"
		if res := fx.tool("conv1", "task_review", next); res.IsError {
			t.Fatalf("new owner message should lift same-round You decide ban, got: %+v", res)
		}
	})

	t.Run("new review round after rework lifts restriction", func(t *testing.T) {
		fx := newDispositionFixture(t)
		fx.seedTodo(db.TodoRow{ID: "todo_round", Title: "Rollout plan", Origin: "conv1"}, &db.TodoSupervisionRow{
			TodoID: "todo_round", Supervisor: "conv1", SupervisorSource: "manual", State: "pending_review",
			DoneWhen: []string{"Plan finalized"},
		})

		first := decideYourselfDecision("priority", "Start with region A?", "Choose rollout order.", []map[string]any{
			{"label": "Region A", "leads_to": "Starts in region A"},
			{"label": "Region B", "leads_to": "Starts in region B"},
		})
		first["todo_id"] = "todo_round"
		if res := fx.tool("conv1", "task_review", first); res.IsError {
			t.Fatalf("first needs_user failed: %+v", res)
		}
		answerYouDecide(t, fx, "todo_round")

		// Start a new round via another review (rework) or reopen -> next round may ask again.
		fx.store.mu.Lock()
		sup := fx.store.sups["todo_round"]
		now := time.Now().UTC().Add(time.Second)
		sup.State = "pending_review"
		sup.PendingSince = &now
		fx.store.sups["todo_round"] = sup
		fx.store.mu.Unlock()

		// Fresh service reloads persisted ledger with the new round's PendingSince.
		fx2 := newService(assistant.Options{
			Hub:   fx.hub,
			Store: func() assistant.Store { return fx.store },
			Logf:  func(string, ...any) {},
		})
		fx.s = fx2

		next := decideYourselfDecision("priority", "Switch default timeout?", "Next round uncovered a separate timeout trade-off.", []map[string]any{
			{"label": "30s timeout", "leads_to": "Fails fast"},
			{"label": "120s timeout", "leads_to": "Tolerates slow queries"},
		})
		next["todo_id"] = "todo_round"
		if res := fx.tool("conv1", "task_review", next); res.IsError {
			t.Fatalf("new round should lift same-round You decide ban, got: %+v", res)
		}
	})
}
