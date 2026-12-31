package schedule

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Without run_key the tool binds the call to the latest scheduled prompt in the conversation and stages into that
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

// Omitting run_key with no scheduled prompt in the conversation cannot bind a run.
func TestScheduleStateSetOmitsKeyWithoutScheduledPrompt(t *testing.T) {
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	node.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "ordinary chat"})

	_, err := s.ToolScheduleStateSet(context.Background(), "server", "scheduled",
		[]byte(`{"text":"orphan"}`))
	if err == nil || !strings.Contains(err.Error(), "could not find the current scheduled run") {
		t.Fatalf("expected a bind failure, got %v", err)
	}
}
