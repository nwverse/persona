package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/manualreview"
	"github.com/nwverse/persona/server/internal/db"
)

func (s *Service) enforceReviewParentGate(ctx context.Context, caller string, tasks []PlanTask, starting bool) ([]string, error) {
	gate := manualreview.NewGate(s.store(), s.taskTodoForConversation, s.logf).WithParents(s.todo, func() []Todo { return s.todos.openWork(true) }, s.openTodoRepositories,
		func(ids []string) (map[string]bool, error) {
			verdicts, err := s.todoVerdictsReadFor(ctx, ids, nil, nil, func(p sceneuse.TrackPolicy) bool { return p.DeniesMainRead() })
			visible := map[string]bool{}
			for id, v := range verdicts {
				visible[id] = v == todoShown
			}
			return visible, err
		})
	batch := make([]manualreview.Task, len(tasks))
	for i := range tasks {
		t := &tasks[i]
		batch[i] = manualreview.NewTask(t.TaskType, t.ReviewScope, t.ReuseTodo, t.DirectionID).
			WithRequest(t.Title, t.Goal, t.Prompt, t.Context).
			WithReferences(t.Continues, t.DistinctFrom, t.Readonly).
			WithContext(t.PartOf, t.After, t.DoneWhen, t.AgentNotes).
			WithLaunch(t.Skipped, t.manualReview, t.RolePipeline != nil, func(author TodoAgent) {
				t.manualReview, t.Readonly, t.Capability, t.Permission = true, true, "readonly", ""
				t.Machine, t.Cwd = cmp.Or(t.Machine, author.MachineID), cmp.Or(t.Cwd, author.Cwd)
			})
	}
	return gate.Enforce(ctx, caller, batch, starting)
}

func (s *Service) reviewHost() manualreview.Host {
	return manualreview.NewHost(s.updateSupervisionGuarded, s.linkReviewer, s.signal)
}

func (s *Service) manualReviewer(ctx context.Context, machine, sid string) (manualreview.Ref, bool) {
	if s.ensureTodosLoaded(ctx) != nil || !s.isReviewer(machine, sid) {
		return manualreview.Ref{}, false
	}
	rows, _ := s.todos.linkedTodos(machine, sid, s.sameMachine)
	return manualreview.Find(rows, machine, sid)
}

func (s *Service) startManualReview(ctx context.Context, t *PlanTask) (err error) {
	ref := manualreview.NewRef(t.ReuseTodo, randomHex(12))
	return s.reviewHost().Start(ctx, ref, taskStartTimeout, taskFailTimeout, func(ctx context.Context, slotID string) error {
		t.Readonly, t.Capability = true, "readonly"
		r, _, fit, params, err := s.resolvePlanTask(ctx, t, nil, nil)
		if err != nil {
			return err
		}
		r = r.WithReadonlyMode("")
		mid := string(r.Machine)
		m, err := s.taskDevice(ctx, mid)
		if err != nil {
			return err
		}
		cwd := taskRunDir(*t)
		if err = s.checkReplacement(ctx, t, m, r, fit, cwd); err != nil {
			return err
		}
		if err = manualreview.LaunchParams(params, r, s.taskEntry(ctx, mid, fit), answerLanguage(s.hello(ctx).Locale), localTabName(t.Title), t.Prompt, t.Context, cwd, cmp.Or(t.WaitInputID, slotID), t.DoneWhen, t.BoundaryConstraints); err != nil {
			return err
		}
		parent, ok := s.todoNow(t.ReuseTodo)
		if !ok || parent.DoneAt != nil || parent.Supervision.RunningReview(slotID) == nil {
			return db.ErrTodoSupervisionChanged
		}
		started, err := s.startResolved(ctx, r, params, launchCustodyMeta{ParentKind: db.CustodyParentConversation, ParentSession: parent.Supervision.Supervisor, Origin: book.SourceReview, TodoID: t.ReuseTodo})
		if err != nil {
			return err
		}
		if started.StartError != "" {
			return fmt.Errorf("review start failed: %s", strings.TrimSpace(started.StartError))
		}

		return s.reviewHost().Bind(ctx, ref.WithSession(mid, started.SessionID), cwd, started.Agent)
	})
}
