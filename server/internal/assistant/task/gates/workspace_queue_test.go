package gates_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func TestShouldQueueExistingWorkspaceDefaults(t *testing.T) {
	existing := assistantwire.WorkspaceModeExisting
	for _, tc := range []struct {
		name      string
		gate      string
		mode      string
		queue     bool
		inferred  bool
		todoID    string
		ownerID   string
		wantQueue bool
	}{
		{"explicit occupied by another task", "", existing, false, false, "todo-a", "todo-b", true},
		{"explicit occupant is self", "", existing, false, false, "todo-a", "todo-a", false},
		{"explicit occupant unknown", "", existing, false, false, "todo-a", "", false},
		{"inferred checkout is not default-queued", "", existing, false, true, "todo-a", "todo-b", false},
		{"explicit queue opt-in keeps inferred queued", "", existing, true, true, "todo-a", "todo-b", true},
		{"prerequisite gate waits its own queue", "req-1", existing, false, false, "todo-a", "todo-b", false},
		{"new workspace mode", "", assistantwire.WorkspaceModeNew, false, false, "todo-a", "todo-b", false},
		{"no workspace", "", "", false, false, "todo-a", "todo-b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := gates.ShouldQueueExistingWorkspace(tc.gate, tc.mode, tc.queue, tc.inferred, tc.todoID, tc.ownerID); got != tc.wantQueue {
				t.Fatalf("ShouldQueueExistingWorkspace = %v, want %v", got, tc.wantQueue)
			}
		})
	}
}

// The default queue decision is a gate: explicit existing + a different identified occupant queues; every other
// combination returns the occupied location without mounting another queue.
func TestRapidShouldQueueExistingWorkspace(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		mode := rapid.OneOf(rapid.SampledFrom([]string{
			assistantwire.WorkspaceModeExisting,
			assistantwire.WorkspaceModeNew,
			assistantwire.WorkspaceModeNone,
			"",
		})).Draw(t, "mode")
		queue := rapid.Bool().Draw(t, "queue")
		inferred := rapid.Bool().Draw(t, "inferred")
		gate := rapid.Bool().Draw(t, "gate")
		ownerSelf := rapid.Bool().Draw(t, "owner_self")
		ownerEmpty := rapid.Bool().Draw(t, "owner_empty")
		gateID := map[bool]string{true: "req-1", false: ""}[gate]
		owner := "todo-b"
		if ownerSelf {
			owner = "todo-a"
		}
		if ownerEmpty {
			owner = ""
		}
		want := mode == assistantwire.WorkspaceModeExisting && !gate && (!inferred || queue) && owner != "" && owner != "todo-a"
		if got := gates.ShouldQueueExistingWorkspace(gateID, mode, queue, inferred, "todo-a", owner); got != want {
			t.Fatalf("mode=%q queue=%v inferred=%v gate=%v owner=%q got=%v want=%v",
				mode, queue, inferred, gate, owner, got, want)
		}
	})
}
