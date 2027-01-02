package assistant

import (
	"context"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/proto"
)

func todoItemType(raw string) (string, error) { return tododir.ItemType(raw) }

// todoSessionActive reports whether session c is currently running/live (not offline, interrupted, or stopped).
func todoSessionActive(c proto.Session) bool {
	if c.Status == proto.StatusOffline || c.Status == proto.StatusInterrupted || c.State == proto.StateOffline {
		return false
	}
	return c.ReadOnlyReason != "stopped" && !stoppedAgent(c)
}

// todoHasActiveAgents reports whether completing t would stop or close any still-running linked Agent (#15758).
// Released and dismissed agents do not count. If a machine with an unreleased linked agent cannot be reached,
// this conservatively returns true so the owner is still asked to confirm.
func (s *Service) todoHasActiveAgents(ctx context.Context, t todobook.Todo) bool {
	want := map[string]map[string]bool{}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		if want[a.MachineID] == nil {
			want[a.MachineID] = map[string]bool{}
		}
		want[a.MachineID][a.SessionID] = true
	}
	if len(want) == 0 {
		return false
	}
	for machine, ids := range want {
		sessions, err := s.todoRunSessions(ctx, machine, ids)
		if err != nil {
			return true
		}
		for _, c := range sessions {
			if todoSessionActive(c) {
				return true
			}
		}
	}
	return false
}
