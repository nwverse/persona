package fleetinventory

import "github.com/nwverse/persona/server/internal/proto"

// TodoLinkedChildren counts child rows that are already represented by an origin todo of the conversation they fold
// under. The caller subtracts these from SessionChildren before adding the todo totals, so a dispatched agent with
// both a ParentSessionID and an Origin todo is counted once rather than twice. todoOrigins maps todo id to the
// conversation that opened it.
func TodoLinkedChildren(sessions []proto.Session, todoOrigins map[string]string) map[string]proto.SessionChildren {
	out := map[string]proto.SessionChildren{}
	for _, child := range sessions {
		if child.Todo == nil || child.Todo.ID == "" {
			continue
		}
		parent := child.FoldedUnder()
		if parent == "" {
			parent = child.ParentSessionID
		}
		if parent == "" || todoOrigins[child.Todo.ID] != parent {
			continue
		}
		counts := out[parent]
		switch {
		case child.State == proto.StateNeedsYou || child.PendingInteractions > 0:
			counts.NeedsYou++
		case child.State == proto.StateWorking || child.BackgroundWorking:
			counts.Working++
		default:
			continue
		}
		out[parent] = counts
	}
	return out
}
