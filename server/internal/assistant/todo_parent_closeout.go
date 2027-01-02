package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/wakemarks"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Deterministic parent to-do closeout wake (#13100).
// When every real part_of child of an open parent to-do (with no active Agent) reaches a terminal state (done,
// cancelled, or start_failed), emit one durable, idempotent parent_closeout wake to the parent's owning conversation
// (Main chat or Leader, never the background supervisor), reporting each child's actual outcome. Plain personal to-dos
// are never silently auto-completed.

func isOutsideDecisionTodo(id string) bool { return strings.HasPrefix(id, "todo_od_") }

// isPlainPersonalTodo reports whether t has no owning conversation, plan, or supervision ledger (made by hand).
func isPlainPersonalTodo(t todobook.Todo) bool {
	return strings.TrimSpace(t.Origin) == "" && strings.TrimSpace(t.PlanID) == "" && t.Supervision == nil
}

func parentCloseoutKey(parent todobook.Todo, children []todobook.Todo) string {
	return taskapp.ParentCloseoutKey(parent.ReopenedAt, len(children), func(i int) (string, bool, bool, *time.Time) {
		c := children[i]
		return c.ID, c.Cancelled(), c.StartError != "" && !c.FollowUpStartFailed(), c.ReopenedAt
	})
}

// childDeliveryPRs returns the deduplicated merged/delivery PR URLs for a child to-do.
func (s *Service) childDeliveryPRs(ctx context.Context, child todobook.Todo) ([]string, error) {
	delivery, err := s.todoDeliveryPRs(ctx, child)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, u := range append(s.observedMergedPRs(ctx, child, delivery), delivery...) {
		u = strings.TrimSpace(u)
		if k := taskapp.NormalizePRURL(u); k != "" && !seen[k] {
			seen[k] = true
			out = append(out, u)
		}
	}
	return out, nil
}

func parentCloseoutChildOutcome(c todobook.Todo) (string, string) {
	cancelNote := ""
	if c.Supervision != nil {
		for i := len(c.Supervision.Reviews) - 1; i >= 0; i-- {
			if r := c.Supervision.Reviews[i]; r.Verdict == todobook.ReviewCancelled && strings.TrimSpace(r.Note) != "" {
				cancelNote = r.Note
				break
			}
		}
	}
	startErr := c.StartError
	if c.FollowUpStartFailed() {
		startErr = ""
	}
	return taskapp.ParentCloseoutChildOutcome(c.Cancelled(), c.CancelledReason, c.DoneReason, cancelNote, startErr,
		prompts.ParentCloseoutOutcomeCancelled, prompts.ParentCloseoutOutcomeStartFailed, prompts.ParentCloseoutOutcomeDone)
}

func (s *Service) checkParentCloseoutReady(ctx context.Context, parent todobook.Todo) ([]todobook.Todo, []prompts.ParentCloseoutChild, bool, error) {
	openParent := parent.DoneAt == nil && !parent.Cancelled() && parent.StartError == "" &&
		!isAskTodo(parent.ID) && !isOutsideDecisionTodo(parent.ID) && !todobook.TodoHasActiveAgent(parent)
	children := s.realPartOfChildren(parent)
	if !taskapp.ParentCloseoutReady(openParent, len(children), func(i int) bool {
		c := children[i]
		return c.DoneAt == nil && !c.Cancelled() && c.StartError == "" || c.FollowUpStartFailed()
	}) {
		return nil, nil, false, nil
	}
	out := make([]prompts.ParentCloseoutChild, 0, len(children))
	for _, c := range children {
		prs, err := s.childDeliveryPRs(ctx, c)
		if err != nil {
			return nil, nil, false, err
		}
		outcome, summary := parentCloseoutChildOutcome(c)
		out = append(out, prompts.ParentCloseoutChild{
			ID: c.ID, Title: c.Title, PRs: prs, Outcome: outcome, Summary: summary,
		})
	}
	return children, out, true, nil
}

// realPartOfChildren returns parent's real children, excluding synthetic ask and outside-decision rows.
func (s *Service) realPartOfChildren(parent todobook.Todo) []todobook.Todo {
	return s.book().RealChildren(parent, func(id string) bool {
		return isAskTodo(id) || isOutsideDecisionTodo(id)
	})
}

func (s *Service) parentCloseoutSupervisor(ctx context.Context, cfg Settings, parent todobook.Todo, children []todobook.Todo) string {
	isLive := func(id string) bool {
		if id == "" || id == cfg.Main || id == cfg.BackgroundSupervisor || s.isLeaderRef(id) {
			return false
		}
		if s.supervisionRoleOf(ctx, id).IsLeader() {
			return true
		}
		if m := s.directionMachine(ctx, cfg, id); m != "" {
			if c, ok := s.session(ctx, m, id); ok && c.Assistant {
				return true
			}
		}
		return false
	}
	return taskapp.ResolveParentCloseoutSupervisor(parent.IsConcern(), cfg.Main, todobook.SupervisorOf(parent), parent.Origin, s.isLeaderRef, isLive, func() string {
		return taskapp.SharedChildLeader(len(children), func(i int) (string, string) {
			c, sup, orig := children[i], "", ""
			if s.supervisionRoleOf(ctx, todobook.SupervisorOf(c)).IsLeader() {
				sup = todobook.SupervisorOf(c)
			}
			if s.supervisionRoleOf(ctx, c.Origin).IsLeader() {
				orig = c.Origin
			}
			return sup, orig
		})
	})
}

// pendingConcernCloseout reports whether a pending signal carries the evidence being queued.
func (s *Service) pendingConcernCloseout(todoID string, covers func(supervisequeue.Signal) bool) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range b.pending {
		if g.Todo == todoID && covers(g) {
			return true
		}
	}
	return false
}

// parentCloseoutTold persists idempotent wake markers for delivered or durably queued supervisequeue.SigParentCloseout signals.
func (s *Service) parentCloseoutTold(ctx context.Context, list []supervisequeue.Signal) {
	var wakes []wakemarks.Delivered
	for _, g := range supervisequeue.WithoutDeliveries(list) {
		if g.Kind == supervisequeue.SigParentCloseout && g.Todo != "" && g.Key != "" {
			wakes = append(wakes, wakemarks.NewDelivered(g.Todo, g.Key, g.To))
		}
	}
	s.book().RememberParents(ctx, wakes)
}

// clearSentParentCloseout removes in-memory sent markers for supervisequeue.SigParentCloseout signals dropped before delivery.
func (s *Service) clearSentParentCloseout(list []supervisequeue.Signal) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range list {
		if g.Kind == supervisequeue.SigParentCloseout && b.sent[g.ID()] == g.Key {
			delete(b.sent, g.ID())
		}
	}
}

// resetParentCloseoutWake clears pending/sent in-memory parent_closeout signals, durable markers, and
// task-bound supervision dedup fingerprints when todoID (or a part_of child of a parent) is reopened.
func (s *Service) resetParentCloseoutWake(ctx context.Context, todoID string) {
	todoID = strings.TrimSpace(todoID)
	if todoID == "" {
		return
	}
	ids := []string{todoID}
	if t, ok := s.book().Now(todoID); ok && strings.TrimSpace(t.PartOf) != "" && t.PartOf != todoID {
		ids = append(ids, strings.TrimSpace(t.PartOf))
	}
	b := &s.supervise
	b.mu.Lock()
	for _, id := range ids {
		sigID := supervisequeue.Signal{Todo: id, Kind: supervisequeue.SigParentCloseout}.ID()
		delete(b.pending, sigID)
		delete(b.sent, sigID)
	}
	b.mu.Unlock()

	s.book().ResetParents(ctx, todoID, ids)

	for _, id := range ids {
		s.clearParentCloseoutDedup(ctx, id)
	}
}

// maybeEmitParentCloseout evaluates parent and, if all part_of children are terminal and not already woken for this
// child-outcome set, queues one supervisequeue.SigParentCloseout supervision signal for its owning conversation.
func (s *Service) maybeEmitParentCloseout(ctx context.Context, parent todobook.Todo) {
	children, _, ready, err := s.checkParentCloseoutReady(ctx, parent)
	if err != nil || !ready {
		return
	}
	key := parentCloseoutKey(parent, children)
	if recorded, err := s.book().ParentRecorded(ctx, parent.ID, key); err != nil || recorded {
		if err != nil {
			s.logf("parent_closeout: check wake marker for %s: %v", parent.ID, err)
		}
		return
	}
	cfg := s.settings(ctx)
	g := supervisequeue.Signal{Todo: parent.ID, Kind: supervisequeue.SigParentCloseout, Key: key, To: s.parentCloseoutSupervisor(ctx, cfg, parent, children)}
	if parent.IsConcern() {
		g.GenerationKey = concernGeneration(parent)
		if delivery, err := s.todoDeliveryPRs(ctx, parent); err == nil {
			for _, u := range delivery {
				if facts, ok := todobook.TodoObservedPRState(parent, u); ok && strings.EqualFold(facts.State, "merged") {
					g.MergedPRs = append(g.MergedPRs, u)
				}
			}
		}
	}
	if err := s.enqueueTodoWake(ctx, g); err != nil {
		s.logf("parent_closeout: queue wake for %s: %v", parent.ID, err)
	}
}

// evaluateParentCloseoutForChild checks the part_of parent of terminal childID.
func (s *Service) evaluateParentCloseoutForChild(ctx context.Context, childID string) {
	childID = strings.TrimSpace(childID)
	if childID == "" || isAskTodo(childID) || isOutsideDecisionTodo(childID) {
		return
	}
	// The same terminal transition may be the covering task of a covered-by relation (#31238): emit its look-back.
	s.evaluateCoveredByForTarget(ctx, childID)
	child, ok := s.book().Now(childID)
	if !ok || strings.TrimSpace(child.PartOf) == "" || child.PartOf == child.ID {
		return
	}
	if parent, ok := s.book().Now(child.PartOf); ok {
		s.maybeEmitParentCloseout(ctx, parent)
	}
}

// sweepParentCloseout reconciles open parent to-dos on startup / supervision sweeps so wakes lost before delivery
// are recovered while already-delivered wakes stay suppressed by their persisted markers.
func (s *Service) sweepParentCloseout(ctx context.Context) {
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	s.book().PruneParentWakes(ctx)
	parents := s.book().CloseoutParents(func(id string) bool {
		return isAskTodo(id) || isOutsideDecisionTodo(id)
	})
	for _, p := range parents {
		s.maybeEmitParentCloseout(ctx, p)
	}
}

// parentCloseoutDigestEntry builds and revalidates a supervisequeue.SigParentCloseout supervision entry at delivery time.
func (s *Service) parentCloseoutDigestEntry(ctx context.Context, g supervisequeue.Signal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.book().Now(g.Todo)
	if !ok || t.DoneAt != nil || len(g.MergedPRs) > 0 && !t.IsConcern() {
		return prompts.SuperviseEntry{}, false, false
	}
	children, promptChildren, ready, err := s.checkParentCloseoutReady(ctx, t)
	if err != nil {
		return prompts.SuperviseEntry{}, false, true
	}
	if !ready || parentCloseoutKey(t, children) != g.Key {
		return prompts.SuperviseEntry{}, false, false
	}
	var doneWhen []string
	if t.Supervision != nil {
		doneWhen = t.Supervision.DoneWhen
	}
	lang := answerLanguage(string(s.botLang(ctx)))
	if g.To == "" && t.Supervision != nil && s.isLeaderRef(t.Supervision.Supervisor) {
		lang = "English"
	}
	e := prompts.SuperviseEntry{
		ID: t.ID, Title: t.Title, Kind: supervisequeue.SigParentCloseout, DoneWhen: doneWhen,
		Link: todoLink(web, t.ID), Quiet: t.Quiet,
		ParentCloseout: prompts.RenderParentCloseoutWake(prompts.ParentCloseoutWake{
			Language: lang, Personal: isPlainPersonalTodo(t), Concern: t.IsConcern(),
			Children: promptChildren, MergedPRs: g.MergedPRs, Notes: clip(strings.TrimSpace(t.Notes), 1000),
		}),
	}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}
