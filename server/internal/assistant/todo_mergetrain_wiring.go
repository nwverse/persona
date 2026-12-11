package assistant

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/todo/mergetrain"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// mergeTrainTask is an open to-do with an observed PR, as the merge train reads it (the root's mergeTrainTodo answers
// it).
type mergeTrainTask interface {
	ID() string
	// Entries are the to-do's open PRs as merge train entries, less those whose PR key excluded holds.
	Entries(excluded map[string]bool) []mergetrain.Entry
}

func (s *Service) projectMergeTrain(ctx context.Context) (mergetrain.Snapshot, error) {
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return mergetrain.Snapshot{}, err
	}

	todos := s.mergeTrainTasks()

	ids := make([]string, 0, len(todos))
	for _, todo := range todos {
		ids = append(ids, todo.ID())
	}
	exclusions, err := s.mergeTrainPRExclusions(ctx, ids)
	if err != nil {
		return mergetrain.Snapshot{}, err
	}
	var entries []mergetrain.Entry
	for _, todo := range todos {
		entries = append(entries, todo.Entries(exclusions[todo.ID()])...)
	}
	return mergetrain.Project(entries), nil
}

func mergeTrainItemView(e mergetrain.Entry, pos int) assistantwire.MergeTrainQueueItem {
	policy := assistantwire.MergeTrainHumanReviewRequired
	if e.Approved {
		policy = assistantwire.MergeTrainApproved
	}
	return assistantwire.MergeTrainQueueItem{
		TodoID:    assistantwire.TaskID(e.TodoID),
		PRNumber:  e.PRNumber,
		PRURL:     e.PRURL,
		State:     assistantwire.MergeTrainState(e.State),
		Policy:    policy,
		Approved:  e.Approved,
		Position:  pos,
		Conflicts: e.Conflicts,
		HeadOID:   assistantwire.MergeTrainHeadOID(e.HeadOID),
		CheckedAt: e.CheckedAt,
	}
}

func buildMergeTrainSnapshotResponse(snap mergetrain.Snapshot, hidden map[string]bool) assistantwire.MergeTrainSnapshot {
	resp := assistantwire.MergeTrainSnapshot{
		Repos:  make([]assistantwire.MergeTrainRepoQueue, 0, len(snap.Repos)),
		ByTodo: make(map[assistantwire.TaskID]assistantwire.MergeTrainTodoBadge),
	}
	addBadge := func(todoID assistantwire.TaskID, next assistantwire.MergeTrainTodoBadge) {
		current, exists := resp.ByTodo[todoID]
		if !exists || next.Position < current.Position {
			resp.ByTodo[todoID] = next
		}
	}
	for _, rs := range snap.Repos {
		rv := assistantwire.MergeTrainRepoQueue{
			RepoKey: rs.RepoKey,
			Queue:   make([]assistantwire.MergeTrainQueueItem, 0, len(rs.Queue)),
		}
		if rs.Head != nil && !hidden[rs.Head.TodoID] {
			item := mergeTrainItemView(*rs.Head, 1)
			rv.Head = &item
			addBadge(item.TodoID, assistantwire.MergeTrainTodoBadge{
				RepoKey:  rs.RepoKey,
				Position: 1,
				State:    item.State,
			})
		}
		basePos := 1
		if rs.Head != nil {
			basePos = 2
		}
		for i, e := range rs.Queue {
			if hidden[e.TodoID] {
				continue
			}
			pos := basePos + i
			aheadURL := ""
			if i == 0 {
				if rs.Head != nil && !hidden[rs.Head.TodoID] {
					aheadURL = rs.Head.PRURL
				}
			} else if !hidden[rs.Queue[i-1].TodoID] {
				aheadURL = rs.Queue[i-1].PRURL
			}
			item := mergeTrainItemView(e, pos)
			rv.Queue = append(rv.Queue, item)
			addBadge(item.TodoID, assistantwire.MergeTrainTodoBadge{
				RepoKey:    rs.RepoKey,
				Position:   pos,
				AheadPRURL: aheadURL,
				State:      item.State,
			})
		}
		if rv.Head != nil || len(rv.Queue) > 0 {
			resp.Repos = append(resp.Repos, rv)
		}
	}
	return resp
}

// todoMergeTrainRoutes serves the legacy queue view using observed forge facts.
func (s *Service) todoMergeTrainRoutes() {
	s.handle("GET /api/v1/todos/mergetrain", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		snap, err := s.projectMergeTrain(ctx)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		var hidden map[string]bool
		if r.Header.Get(RoleHeader) == roleExtension {
			if err := s.ensureTodosLoaded(ctx); err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
				return
			}
			var ids []string
			for _, rs := range snap.Repos {
				if rs.Head != nil {
					ids = append(ids, rs.Head.TodoID)
				}
				for _, e := range rs.Queue {
					ids = append(ids, e.TodoID)
				}
			}
			if len(ids) > 0 {
				hidden = s.todosHidden(ctx, ids, nil)
			}
		}
		apierr.WriteJSON(w, buildMergeTrainSnapshotResponse(snap, hidden))
	})
}
