package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The root's side of a conversation feed's pages and of what an extension's token is shown of it (feed_scope.go,
// feed_pagination.go): the route's 404 and the clear window tasks.go's route reads, the feed as the apps read it, and
// the narrow reads the two files take of the to-dos, the later asks, the routines, the settings and the feed kept
// without a database.

// errNoSuchConversation is the feed's 404 to an extension's token, as /sessions answers it for a chat it is not shown.
var errNoSuchConversation = i18n.Err("hub-deleted_sessions.unknown")

type feedClearWindow struct {
	at     *time.Time
	now    time.Time
	before bool
}

type feedClearWindowKey struct{}

func (s *Service) feedClearWindow(ctx context.Context, conversation string, before bool, now time.Time) (feedClearWindow, error) {
	window := feedClearWindow{now: now}
	st, ok := s.store().(logicalConversationStore)
	if !ok {
		return window, nil
	}
	c, err := st.LogicalConversation(ctx, s.settings(ctx).MachineID, conversation)
	if err == nil && c != nil && c.ClearFloorAt != nil {
		window.at, window.before = c.ClearFloorAt, before
	}
	return window, err
}

// pagedFeed is a page of the conversation's feed in the clear window tasks.go's route puts in ctx
// (feedClearWindowKey), else up to now (feedWindowPage).
func (s *Service) pagedFeed(ctx context.Context, conversation string, since time.Time, cursor string) ([]FeedItem, string, error) {
	window, ok := ctx.Value(feedClearWindowKey{}).(feedClearWindow)
	if !ok {
		window.now = decisionNow()
	}
	return s.feedWindowPage(ctx, conversation, since, cursor, window.now, window.at, window.before)
}

// shownFeed is items as the apps read them: task notices and plan snapshots worked out, message cards settled and
// filed, archived cards left out.
func (s *Service) shownFeed(ctx context.Context, conversation string, items []FeedItem) []FeedItem {
	for i, item := range items {
		items[i] = s.presentFeedItem(ctx, readTaskNotice(item), nil)
	}
	s.settleCards(ctx, items)
	s.fileCards(ctx, items)
	return s.logicalHistory().FilterArchivedFeed(ctx, conversation, items)
}

// extensionFeed is what of a feed's items and of the plans they name an extension's token is shown
// (extensionFeedOf), the plans as tasks.go keeps them.
func (s *Service) extensionFeed(ctx context.Context, items []FeedItem, plans map[string]*TaskPlan) ([]FeedItem, map[string]*TaskPlan, func(TaskCard) bool) {
	return extensionFeedOf(s, ctx, items, plans, planScope)
}

// planScope is what an extension's scope reads of a plan (extensionFeedOf): its tasks' to-dos and directories, in
// its order; false for no plan.
func planScope(p *TaskPlan) (todos, dirs []string, ok bool) {
	if p == nil {
		return nil, nil, false
	}
	for _, t := range p.Tasks {
		todos, dirs = append(todos, t.TodoID), append(dirs, t.Cwd)
	}
	return todos, dirs, true
}

// feedMachineAllowed says whether the settings allow machine for conversation id's space (spaceMachineAllowed).
func (s *Service) feedMachineAllowed(ctx context.Context, machine, id string) bool {
	return s.spaceMachineAllowed(ctx, s.settings(ctx), machine, id)
}

// feedTodosHidden is which of the to-dos ids an extension's token is not shown (todosHidden).
func (s *Service) feedTodosHidden(ctx context.Context, ids []string) map[string]bool {
	return s.todosHidden(ctx, ids, nil)
}

// feedSessionTodos is, for each Agent session in want (machine, session), the to-dos it works on, read once from the
// to-dos in memory.
func (s *Service) feedSessionTodos(want map[[2]string]bool) map[[2]string][]string {
	held := map[[2]string][]string{}
	s.todos.mu.RLock()
	for id, t := range s.todos.todos {
		for _, a := range t.Agents {
			ref := [2]string{a.MachineID, a.SessionID}
			if want[ref] {
				held[ref] = append(held[ref], id)
			}
		}
	}
	s.todos.mu.RUnlock()
	return held
}

// feedLaterTodos is the to-do each ask put off for later was made for, by the ask's id; false when the later asks
// cannot be read.
func (s *Service) feedLaterTodos(ctx context.Context) (map[string]string, bool) {
	todos := map[string]string{}
	b := &s.later
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.loadLaterLocked(ctx); err != nil {
		return todos, false
	}
	for _, a := range b.asks {
		if a.ID != "" && a.TodoID != "" {
			todos[a.ID] = a.TodoID
		}
	}
	return todos, true
}

// feedRoutineSessions is each routine's conversation, by the routine's id; false while the schedule cannot be read.
func (s *Service) feedRoutineSessions(ctx context.Context) (map[string]string, bool) {
	sessions := map[string]string{}
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return sessions, false
	}
	for _, t := range sc.Tasks {
		sessions[t.ID] = t.SessionID
	}
	sc.Mu.Unlock()
	return sessions, true
}

// feedKept is the cards of the conversation's feed kept without a database that keep takes, in the feed's order.
// keep runs under the feed's lock with each card, the last change of the plan its ref names (nil: no plan) and
// whether that plan is open.
func (s *Service) feedKept(conversation string, keep func(it FeedItem, planAt *time.Time, planOpen bool) bool) []FeedItem {
	var items []FeedItem
	s.tasks.mu.Lock()
	for _, it := range s.tasks.feed[conversation] {
		var at *time.Time
		open := false
		if p := s.tasks.plans[it.Ref]; p != nil {
			updated := p.UpdatedAt
			at, open = &updated, p.State == planOpen
		}
		if keep(it, at, open) {
			items = append(items, it)
		}
	}
	s.tasks.mu.Unlock()
	return items
}

// feedTodoOpen says whether to-do id is in memory and not done.
func (s *Service) feedTodoOpen(id string) bool {
	todo, ok := s.todoNow(id)
	return ok && todo.DoneAt == nil
}
