package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
)

// A just-closed task may still have its Agent. Keep immediate follow-ups on that conversation while it remains linked.
const dispatchRecentClose = 15 * time.Minute

func (s *Service) similarDispatch(ctx context.Context, task PlanTask, request *BriefRequest, todos []Todo) (Todo, bool) {
	proposed := clip(task.Title, 160) + "\n" + clip(task.Goal, 400) + "\n" + clip(stripContext(task.Prompt), 1200)
	if request != nil {
		proposed += "\n" + clip(request.Text, 400)
	}
	now := time.Now()
	byID := make(map[string]Todo, len(todos))
	var raw []dispatchmatch.SimilarityCandidate
	for _, todo := range todos {
		if todo.Cancelled() || todo.DoneAt != nil && now.Sub(*todo.DoneAt) > dispatchRecentClose || !slices.ContainsFunc(todo.Agents, func(agent TodoAgent) bool {
			return agent.DismissedAt == nil && (agent.active() || todo.DoneAt != nil) && agent.SessionID != ""
		}) {
			continue
		}
		brief, _ := s.briefOfTodo(todo.ID)
		byID[todo.ID] = todo
		raw = append(raw, dispatchmatch.NewSimilarityCandidate(
			todo.ID,
			clip(todo.Title, 160)+"\n"+clip(brief.Goal, 400),
			clip(stripContext(todo.Notes), 900),
		))
	}
	candidates := dispatchmatch.RankSimilarityCandidates(proposed, raw)
	if len(candidates) == 0 {
		return Todo{}, false
	}
	start := time.Now()
	resolveCtx, resolveCancel := context.WithTimeout(ctx, dispatchmatch.SimilarityTimeout)
	model, cfg, err := s.models().ResolvePurposeClient(resolveCtx, "inbox.judge", "dispatch_reuse")
	resolveCancel()
	if err != nil {
		s.logf("dispatch reuse: similarity check unavailable: %v", err)
		return Todo{}, false
	}
	judgeCtx, cancel := context.WithDeadline(ctx, start.Add(dispatchmatch.SimilarityBudget(cfg.RunLauncher)))
	defer cancel()
	matchedID, matched, err := dispatchmatch.JudgeSimilarity(judgeCtx, model, proposed, candidates)
	if err != nil {
		s.logf("dispatch reuse: similarity check unavailable: %v", err)
		return Todo{}, false
	}
	if !matched {
		return Todo{}, false
	}
	return byID[matchedID], true
}
