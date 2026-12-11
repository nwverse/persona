package fleetinventory_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTodoLinkedChildrenOnlyCountsChildrenOfTheSameOrigin(t *testing.T) {
	child := proto.Session{
		SessionID: "worker", State: proto.StateWorking,
		Todo:      &proto.TodoRef{ID: "todo-1"},
		Hierarchy: &proto.SessionHierarchy{FoldedUnder: "conv"},
	}
	got := fleetinventory.TodoLinkedChildren([]proto.Session{child}, map[string]string{"todo-1": "conv"})
	if got["conv"].Working != 1 {
		t.Fatalf("same-origin child = %+v, want one working", got)
	}
	other := fleetinventory.TodoLinkedChildren([]proto.Session{child}, map[string]string{"todo-1": "other-conv"})
	if len(other) != 0 {
		t.Fatalf("child of another origin counted: %+v", other)
	}
}
