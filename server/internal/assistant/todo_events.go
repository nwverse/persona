package assistant

import (
	"context"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	todoevents "github.com/nwverse/persona/server/internal/assistant/todo/events"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// todoEventPublisher is optional for in-process embedders. Production's BusHub publishes these two typed events; they
// never enter the public ws.broadcast path.
type todoEventPublisher interface {
	TodoEvent(event string, params any) error
}

func (b *BusHub) TodoEvent(event string, params any) error { return b.notifyHub(event, params) }

func (s *Service) todoEventsOn() bool {
	_, ok := s.currentHub().(todoEventPublisher)
	return ok
}

type todoEventsHost struct {
	s *Service
}

var _ todoevents.Host = todoEventsHost{}

func (h todoEventsHost) RunContext() context.Context { return h.s.runCtx() }

func (h todoEventsHost) Logf(format string, args ...any) {
	if h.s.logf != nil {
		h.s.logf(format, args...)
	}
}

func (h todoEventsHost) After(d time.Duration, f func()) { h.s.tposts.later(d, f) }

func (h todoEventsHost) Enabled() bool {
	_, ok := h.s.currentHub().(todoEventPublisher)
	return ok
}

func (h todoEventsHost) Publish(event string, params any) error {
	publisher, ok := h.s.currentHub().(todoEventPublisher)
	if !ok {
		return nil
	}
	return publisher.TodoEvent(event, params)
}

func (h todoEventsHost) EnsureLoaded(ctx context.Context) error { return h.s.ensureTodosLoaded(ctx) }

func (h todoEventsHost) Visibility(ctx context.Context, ids []string, gone map[string]todobook.Todo) (hidden, untold map[string]bool) {
	verdicts := h.s.todoVerdicts(ctx, ids, gone, nil)
	hidden = make(map[string]bool)
	untold = make(map[string]bool)
	for id, verdict := range verdicts {
		switch verdict {
		case todoHidden:
			hidden[id] = true
		case todoUntold:
			untold[id] = true
		}
	}
	return hidden, untold
}

func (h todoEventsHost) LeaderVisibility(ctx context.Context, r assistantwire.LeaderReportEvent) (hidden, untold bool) {
	if r.Todo != "" {
		if err := h.s.ensureTodosLoaded(ctx); err != nil {
			return false, true
		}
		switch h.s.todoVerdicts(ctx, []string{r.Todo}, nil, nil)[r.Todo] {
		case todoHidden:
			return true, false
		case todoUntold:
			untold = true
		}
	}
	if r.Leader != "" {
		if d := h.s.directions().Of(r.Leader); d != nil && d.Outside != nil {
			if d.Outside.MachineID != "" && d.Outside.SessionID != "" {
				sids := map[string]bool{d.Outside.SessionID: true}
				list, err := h.s.todoRunSessions(ctx, d.Outside.MachineID, sids)
				found := false
				if err == nil {
					for _, c := range list {
						if c.SessionID == d.Outside.SessionID {
							found = true
							if h.s.trackPolicy(ctx, runSpace(c)).HidesFromExtensions() {
								return true, false
							}
							break
						}
					}
				}
				if !found {
					untold = true
				}
			}
			return false, untold
		}
		bad := h.s.unshownConversations(ctx, []string{r.Leader})
		if isHidden, isUnshown := bad[r.Leader]; isUnshown {
			if isHidden {
				return true, false
			}
			h.s.spaceBackfillWant([]string{r.Leader})
			untold = true
		}
	}
	return false, untold
}

func (h todoEventsHost) Redact(params any) any { return h.s.toldEvent(params) }

func (h todoEventsHost) TellDeleted(ctx context.Context, ids []string) error {
	return h.s.book().TellDeleted(ctx, h.s.store(), ids)
}

// recoverHeldTodoWork restores held extension events and held outcome lines saved by the manager before this one
// (#12216) and schedules their retries. Outcome recovery runs first and keeps its existing lock/order ownership.
func (s *Service) recoverHeldTodoWork(ctx context.Context) {
	s.recoverHeldOutcomeLines(ctx)
	if !s.todoEventsOn() {
		return
	}
	s.tevents.RecoverNotices(ctx)
	if s.tevents.HasChangedHeld(ctx) {
		if err := s.ensureTodosLoaded(ctx); err != nil {
			s.logf("todos: load for held todo.changed: %v", err)
		}
		s.tevents.ArmRecoveredChanged()
	}
}
