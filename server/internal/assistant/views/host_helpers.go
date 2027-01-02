package views

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/sdk/go/wire"
)

// WithAssistantID wires the manager-id reader (Service.id) so AssistantID leaves Host.
// A nil reader defaults to "" (built-in assistant).
func WithAssistantID(fn func() string) Option {
	return func(c *Component) { c.assistantIDFn = fn }
}

// WithPageRoutines wires the page-routine collaborator (pageroutine.Component with request-scoped capture).
func WithPageRoutines(fn func() PageRoutines) Option {
	return func(c *Component) { c.pageRoutinesFn = fn }
}

// WithSchedule wires the narrow schedule collaborator for watch-page manual refresh (*schedule.Component).
func WithSchedule(fn func() ScheduleRefresh) Option {
	return func(c *Component) { c.scheduleFn = fn }
}

// WithTimelineModels wires the narrow models collaborator for the timeline importance judge (*models.Component).
func WithTimelineModels(fn func() TimelineModels) Option {
	return func(c *Component) { c.timelineModelsFn = fn }
}

// WithTimelineHistory wires the durable conversation history store reader (durablehistory.Component.DB).
func WithTimelineHistory(fn func(context.Context) TimelineHistoryStore) Option {
	return func(c *Component) { c.timelineHistoryFn = fn }
}

// WithModuleCardAction wires the module-owned card-action dispatcher (Health and owner-words progress).
func WithModuleCardAction(fn ModuleCardActionHandler) Option {
	return func(c *Component) { c.moduleCardActionFn = fn }
}

func (c *Component) assistantID() string {
	if c.assistantIDFn != nil {
		return c.assistantIDFn()
	}
	return ""
}

func (c *Component) pageRoutines() PageRoutines {
	if c.pageRoutinesFn == nil {
		panic("views.Component: nil PageRoutines collaborator")
	}
	pr := c.pageRoutinesFn()
	if pr == nil {
		panic("views.Component: nil PageRoutines collaborator")
	}
	return pr
}

func (c *Component) schedule() ScheduleRefresh {
	if c.scheduleFn == nil {
		panic("views.Component: nil ScheduleRefresh collaborator")
	}
	return c.scheduleFn()
}

func (c *Component) timelineModels() TimelineModels {
	if c.timelineModelsFn == nil {
		panic("views.Component: nil TimelineModels collaborator")
	}
	return c.timelineModelsFn()
}

func (c *Component) timelineHistory(ctx context.Context) TimelineHistoryStore {
	if c.timelineHistoryFn == nil {
		return nil
	}
	return c.timelineHistoryFn(ctx)
}

func (c *Component) handleModuleCardAction(w http.ResponseWriter, r *http.Request, st ViewActionStore, conversation, key string, in wire.ViewActionInput) bool {
	if c.moduleCardActionFn == nil {
		return false
	}
	return c.moduleCardActionFn(w, r, st, conversation, key, in)
}
