package nodeproto_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestTodoCreationIDCapabilityAnnounced(t *testing.T) {
	if !slices.Contains(nodeproto.Announced, nodeproto.TodoCreationID) {
		t.Fatalf("nodeproto.Announced does not contain %q", nodeproto.TodoCreationID)
	}
	if slices.Contains(nodeproto.Required, nodeproto.TodoCreationID) {
		t.Fatalf("%q must be optional, not in nodeproto.Required", nodeproto.TodoCreationID)
	}
}
