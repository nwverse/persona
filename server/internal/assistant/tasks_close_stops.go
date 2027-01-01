package assistant

import (
	"context"
	"time"

	agentarchive "github.com/nwverse/persona/server/internal/assistant/agent/archive"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
)

const taskCloseStopsKey = "assistant.completed_task_stops"

type taskCloseStopBook = idleclose.StopBook

func (a doneTaskAgent) stopKey() string {
	return a.todo + "/" + archiveread.RuntimeListID(a.machine, a.session)
}

func sameTaskCompletion(a, b time.Time) bool { return idleclose.SameTaskCompletion(a, b) }

func (s *Service) loadTaskCloseStops(ctx context.Context) error {
	b := &s.taskCloseStops
	if b.Loaded() {
		return nil
	}
	completions := map[string]time.Time{}
	if st := s.store(); st != nil {
		ctx, cancel := context.WithTimeout(ctx, agentarchive.Timeout)
		defer cancel()
		if _, err := st.Setting(ctx, taskCloseStopsKey, &completions); err != nil {
			return err
		}
		// The archive also carries confirmed stops from before this setting existed.
		if err := s.archives().EnsureLoaded(ctx); err != nil {
			return err
		}
	}
	b.SetLoaded(completions)
	return nil
}

func (s *Service) saveTaskCloseStops(ctx context.Context) {
	b := &s.taskCloseStops
	if !b.Dirty() {
		return
	}
	if s.tasks.judging.LogErr(s.tasks.judging.DetachPut(ctx, agentarchive.Timeout, s.store(), taskCloseStopsKey, b.Completions()), s.logf, "completed task agents: save stop evidence: %v") != nil {
		return // retry on the next pass
	}
	b.ClearDirty()
}
