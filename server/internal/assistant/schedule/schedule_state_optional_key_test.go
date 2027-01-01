package schedule

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Without run_key the tool binds the call to the scheduled prompt that opened the current turn and stages into that
// run's draft.
func TestScheduleStateSetOmitsRunKeyAndBindsCurrentRun(t *testing.T) {
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	key := s.OpenTaskStateDraft()
	node.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(key, "")})

	res, err := s.ToolScheduleStateSet(context.Background(), "server", "scheduled",
		[]byte(`{"text":"bound without a key"}`))
	if err != nil {
		t.Fatalf("omitted run_key should bind the current run: %v", err)
	}
	if !strings.Contains(res, "not yet saved") {
		t.Fatalf("unexpected result: %q", res)
	}
	if got := scheduledDraftText(t, s, key); got != "bound without a key" {
		t.Fatalf("state staged under the bound key %q, got %q", key, got)
	}
}

// Timing (#51797 rework): the old round is still running when the next scheduled prompt is queued. A call without
// run_key belongs to the old round and must bind the opening prompt of its turn, not the queued newer prompt.
func TestScheduleStateSetOmitsKeyBindsOpeningPromptIgnoringQueued(t *testing.T) {
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	oldKey := s.OpenTaskStateDraft()
	newKey := strings.Repeat("c", 32)
	node.setItems(
		proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(oldKey, "")},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: "working on it"},
		// The next occurrence's prompt is queued behind the running turn; it has not started a round.
		proto.Item{Role: "user", Kind: proto.KindText, Queued: true, Text: hubRunPrompt(newKey, "")},
	)

	res, err := s.ToolScheduleStateSet(context.Background(), "server", "scheduled",
		[]byte(`{"text":"old round state"}`))
	if err != nil {
		t.Fatalf("omitted run_key should bind the opening (old) run while a newer prompt is queued: %v", err)
	}
	if !strings.Contains(res, "not yet saved") {
		t.Fatalf("unexpected result: %q", res)
	}
	if got := scheduledDraftText(t, s, oldKey); got != "old round state" {
		t.Fatalf("state staged under the opening key %q, got %q", oldKey, got)
	}
	if _, exists := s.sched.StateDrafts[newKey]; exists {
		t.Fatal("the queued newer prompt opened a draft")
	}

	// A supplied key keeps the #8913/#9043 check against the latest scheduled prompt, queued or not. The rework
	// moves only the omitted-key binding to the opening prompt.
	_, err = s.ToolScheduleStateSet(context.Background(), "server", "scheduled",
		stateSetArgs(oldKey, "old round explicit"))
	if err == nil || !strings.Contains(err.Error(), "latest scheduled prompt") {
		t.Fatalf("an explicit old key must still be checked against the latest prompt: %v", err)
	}
}

// Once the newer prompt is delivered (no longer queued), the old key is rejected as superseded and the newer run binds.
func TestScheduleStateSetQueuedPromptBecomesCurrentAfterDelivery(t *testing.T) {
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	oldKey := s.OpenTaskStateDraft()
	newKey := s.OpenTaskStateDraft()
	node.setItems(
		proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(oldKey, "")},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: "old turn"},
		proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(newKey, "")},
	)

	_, err := s.ToolScheduleStateSet(context.Background(), "server", "scheduled", stateSetArgs(oldKey, "late"))
	if err == nil || !strings.Contains(err.Error(), "latest scheduled prompt") {
		t.Fatalf("delivered newer prompt must supersede the old key: %v", err)
	}

	res, err := s.ToolScheduleStateSet(context.Background(), "server", "scheduled",
		[]byte(`{"text":"new round"}`))
	if err != nil {
		t.Fatalf("omitted key should bind the delivered opening prompt: %v", err)
	}
	if !strings.Contains(res, "not yet saved") {
		t.Fatalf("unexpected result: %q", res)
	}
	if got := scheduledDraftText(t, s, newKey); got != "new round" {
		t.Fatalf("state staged under the new key %q, got %q", newKey, got)
	}
}

// A supplied key that does not match the latest scheduled prompt is still rejected, including a late call from a
// superseded older run.
func TestScheduleStateSetSuppliedKeyStillChecked(t *testing.T) {
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	newKey := s.OpenTaskStateDraft()
	oldKey := strings.Repeat("a", 32)
	node.setItems(
		proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(oldKey, "")},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: "done"},
		proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(newKey, "")},
	)

	// The old run's key, late: rejected even though its prompt is in history.
	_, err := s.ToolScheduleStateSet(context.Background(), "server", "scheduled", stateSetArgs(oldKey, "late"))
	if err == nil || !strings.Contains(err.Error(), "latest scheduled prompt") {
		t.Fatalf("late old key must be rejected: %v", err)
	}
	if _, exists := s.sched.StateDrafts[oldKey]; exists {
		t.Fatal("the rejected old key opened a draft")
	}

	// A typo key is rejected the same way.
	wrong := strings.Repeat("b", 32)
	_, err = s.ToolScheduleStateSet(context.Background(), "server", "scheduled", stateSetArgs(wrong, "x"))
	if err == nil || !strings.Contains(err.Error(), "latest scheduled prompt") {
		t.Fatalf("wrong key must be rejected: %v", err)
	}

	// The current key still works.
	res, err := s.ToolScheduleStateSet(context.Background(), "server", "scheduled", stateSetArgs(newKey, "current"))
	if err != nil || !strings.Contains(res, "not yet saved") {
		t.Fatalf("current key accepted: %q %v", res, err)
	}
	if got := scheduledDraftText(t, s, newKey); got != "current" {
		t.Fatalf("draft text = %q", got)
	}
}

// Omitting run_key when the turn's opening prompt is not a scheduled prompt cannot identify a run: the call is
// refused with an explanation (never bound to an older scheduled prompt).
func TestScheduleStateSetOmitsKeyWithoutScheduledPrompt(t *testing.T) {
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	key := s.OpenTaskStateDraft()
	node.setItems(
		proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(key, "")},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: "earlier round"},
		proto.Item{Role: "user", Kind: proto.KindText, Text: "ordinary owner message"},
	)

	_, err := s.ToolScheduleStateSet(context.Background(), "server", "scheduled",
		[]byte(`{"text":"orphan"}`))
	if err == nil || !strings.Contains(err.Error(), "could not identify the scheduled run that opened this turn") {
		t.Fatalf("expected an opening-turn bind failure, got %v", err)
	}
	if got := scheduledDraftText(t, s, key); got != "" {
		t.Fatalf("an indistinguishable call wrote the older draft: %q", got)
	}
}
