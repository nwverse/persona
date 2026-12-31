package assistant

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
)

// The display preference is applied directly and carries a restore call with the previous value, so the
// decision history can undo the change without an owner approval card.
func TestSetHideDispatchedAgentsIsDirectAndReversible(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newTestService(t, n)
	ctx := context.Background()
	prefs := h.agentPrefs()

	before, err := prefs.ReadDisplay(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := !before.HideDispatchedAgents

	raw, _ := json.Marshal(next)
	change, err := h.setHideDispatchedAgents(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	if change == nil || change.apply == nil {
		t.Fatal("expected an applicable change")
	}
	if change.reversible == nil {
		t.Fatal("the change must record reversal arguments")
	}
	var restore struct {
		Action string `json:"action"`
		Key    string `json:"key"`
		Value  bool   `json:"value"`
	}
	if err := json.Unmarshal(change.reversible.restoreArgs, &restore); err != nil {
		t.Fatalf("restore args: %v (%s)", err, change.reversible.restoreArgs)
	}
	if restore.Action != "set" || restore.Key != settings.HideDispatchedAgentsKey || restore.Value != before.HideDispatchedAgents {
		t.Fatalf("restore args = %+v, want previous value %v", restore, before.HideDispatchedAgents)
	}
	if _, err := change.apply(ctx); err != nil {
		t.Fatalf("apply: %v", err)
	}
	after, err := prefs.ReadDisplay(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.HideDispatchedAgents != false {
		t.Fatalf("value after apply = %v, want false", after.HideDispatchedAgents)
	}

	// Applying the same value again is a no-op and needs no reversal record.
	same, err := h.setHideDispatchedAgents(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	if same.reversible != nil {
		t.Fatal("an unchanged setting must not carry reversal state")
	}
}
