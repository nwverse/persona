package source

import (
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/directionid"
	"github.com/nwverse/persona/server/internal/directionid/directionidadapt"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ExternalTodoOpen is the to-do state the external routing treats as live.
func ExternalTodoOpen(t todobook.Todo) bool { return t.DoneAt == nil && !t.Cancelled() }

// ExternalTargetBriefs describes the live to-dos and directions a routing lookup names, for the model that chooses
// where an external item belongs. A direction read that did not load is an error: the model must not choose from a
// partial picture.
func ExternalTargetBriefs(config w.ExternalRoutingConfiguration, todoNow func(string) (todobook.Todo, bool),
	records map[string]directionowner.Direction, directionsLoaded bool) (map[w.ExternalInboxTarget]w.ExternalCandidateBrief, error) {
	out := map[w.ExternalInboxTarget]w.ExternalCandidateBrief{}
	needDirections := slices.ContainsFunc(config.Lookup.Matches, func(m w.ExternalBindingMatch) bool {
		return m.TargetKind == w.ExternalTargetDirection
	})
	for _, m := range config.Lookup.Matches {
		if m.TargetKind != w.ExternalTargetTodo {
			continue
		}
		key := w.ExternalInboxTarget{ID: m.TargetID, Kind: m.TargetKind}
		if t, ok := todoNow(string(m.TargetID)); ok && ExternalTodoOpen(t) && !askround.IsAskTodo(t.ID) {
			out[key] = w.ExternalCandidateBrief{ExternalInboxTarget: key, Title: CleanText(t.Title, 120),
				Scope: CleanText(t.Notes, 180), Status: w.ExternalCandidateOpen}
		}
	}
	if !needDirections {
		return out, nil
	}
	if !directionsLoaded {
		return nil, errors.New("could not read external routing directions")
	}
	for _, m := range config.Lookup.Matches {
		if m.TargetKind != w.ExternalTargetDirection {
			continue
		}
		key := w.ExternalInboxTarget{ID: m.TargetID, Kind: m.TargetKind}
		if d, known := records[string(m.TargetID)]; known && d.EndedAt == nil {
			title := convpins.DirectionName(d.Name, "", d.Project)
			if title == "" && d.Told != nil {
				title = d.Told.Title
			}
			out[key] = w.ExternalCandidateBrief{ExternalInboxTarget: key, Title: CleanText(title, 120),
				Scope: CleanText(d.Notes, 180), Status: w.ExternalCandidateActive}
		}
	}
	return out, nil
}

// ExternalTodoActive decides whether a previous delivery still has a live destination in its to-do. A missing to-do
// keeps only an automatic, not-yet-delivered proposal; a closed one takes nothing more. Session delivery needs the
// named Agent still active and unstarted-in-error; relay and automatic deliveries stay with the to-do.
func ExternalTodoActive(prior w.ExternalInboxDelivery, t todobook.Todo, found bool) bool {
	if !found {
		return prior.AutoTodo && !prior.Delivered
	}
	if !ExternalTodoOpen(t) {
		return false
	}
	if prior.AutoTodo || prior.Method == "relay" || prior.Target != prior.Scope {
		return true
	}
	if prior.Method == "session" {
		// Missing inventory does not establish that a linked Agent stopped.
		return slices.ContainsFunc(t.Agents, func(a todobook.TodoAgent) bool {
			return a.Active() && a.StartError == "" && a.SessionID == prior.Session && a.MachineID == prior.Machine
		})
	}
	return prior.Method == "" || slices.ContainsFunc(t.Agents, func(a todobook.TodoAgent) bool {
		return a.Active() && a.StartError == ""
	})
}

// ExternalDirectionActive decides whether a direction destination can still receive an update.
func ExternalDirectionActive(prior w.ExternalInboxDelivery, d directionowner.Direction, found bool) bool {
	return found && (prior.Method == "" || prior.Method == "relay" || d.Outside != nil)
}

// ExternalDirectAgentAllowed says whether a direct send to the to-do's latest bound Agent may be tried for this
// route. A parked review keeps the supervisor first.
func ExternalDirectAgentAllowed(ref w.ExternalRef, route w.ExternalDeliveryRoute, t todobook.Todo, found bool) bool {
	parked := t.Supervision != nil && t.Supervision.State == todobook.ReviewParked
	return found && ExternalTodoOpen(t) && taskapp.DirectExternalAgent(ref, route, parked)
}

// ExternalRouteFacts collects the current records the supervisor choice reads. TaskSupervisorLive says the to-do's
// supervising conversation exists, is an Assistant and is hosted where the settings say. Direction and DirectionFound
// describe the direction the to-do resolves to (or the direction target itself), looked up by its current lead
// conversation; DirectionLead is that conversation ("" when the direction is ended or otherwise unleadable).
type ExternalRouteFacts struct {
	main               string
	todo               todobook.Todo
	todoFound          bool
	taskSupervisorLive bool
	direction          directionowner.Direction
	directionFound     bool
	directionLead      string
}

// NewExternalRouteFacts is the root's snapshot for one supervisor choice.
func NewExternalRouteFacts(main string, todo todobook.Todo, todoFound bool,
	taskSupervisorLive bool, direction directionowner.Direction, directionFound bool, directionLead string) ExternalRouteFacts {
	return ExternalRouteFacts{main: main, todo: todo, todoFound: todoFound,
		taskSupervisorLive: taskSupervisorLive, direction: direction, directionFound: directionFound,
		directionLead: directionLead}
}

// ExternalSupervisorID chooses the conversation that receives an update when no direct Agent did: the to-do's live
// supervisor, else its current direction lead, else the main conversation. proceed is false when a to-do target is gone
// or closed: the update stays a feed item. An outside direction does not host it. An empty id means the feed.
func ExternalSupervisorID(target w.ExternalInboxTarget, facts ExternalRouteFacts) (id string, proceed bool) {
	supervisor := facts.main
	if target.Kind == w.ExternalTargetTodo {
		if !facts.todoFound || !ExternalTodoOpen(facts.todo) {
			return "", false
		}
		if facts.todo.Supervision != nil && facts.todo.Supervision.Supervisor != "" && facts.taskSupervisorLive {
			supervisor = facts.todo.Supervision.Supervisor
		}
	}
	if facts.directionFound && facts.direction.EndedAt == nil && facts.direction.Outside == nil && facts.directionLead != "" {
		supervisor = facts.directionLead
	}
	return supervisor, true
}

// ExternalTodoTitle is the title a newly created to-do takes from the external item: its title, else its summary,
// clipped to max runes without an ellipsis.
func ExternalTodoTitle(work w.ExternalInboxWork, max int) string {
	text := work.Title
	if text == "" {
		text = work.Summary
	}
	return textfmt.ClipRunes(text, max)
}

// ExternalTodoCreate decides whether an external item should create its to-do once the row is known absent. A missing
// authorizing direction is an error; an item without a usable title is skipped. The root owns the actual create.
func ExternalTodoCreate(directionOK, hasTitle bool) (bool, error) {
	if !directionOK {
		return false, errors.New("the direction for an external to-do is unavailable")
	}
	return hasTitle, nil
}

// ExternalTodoOrigin is the conversation a created to-do belongs to: its authorizing direction's current lead,
// unless that is an outside direction (which has no local conversation).
func ExternalTodoOrigin(lead string, outside bool) string {
	if outside {
		return ""
	}
	return lead
}

// ExternalFeedConversation chooses the conversation a routed item's activity entry belongs to: the direction's
// current lead, or the to-do's origin, unless that is absent or a leader reference, in which case the main
// conversation. An ended or unleadable direction falls back to main.
func ExternalFeedConversation(target w.ExternalInboxTarget, todoOrigin string, leaderRef bool, main, directionLead string) string {
	if target.Kind != w.ExternalTargetTodo {
		if directionLead != "" {
			return directionLead
		}
		return main
	}
	if todoOrigin == "" || leaderRef {
		return main
	}
	return todoOrigin
}

// ResolveLead returns the current lead conversation for a bound direction id, or for a task: of the direction its
// supervising conversation taskLead leads, else of the one its stored label taskDirection names.
func ResolveLead(ids supervisionstore.Identities, target w.ExternalInboxTarget, taskDirection, taskLead string) (string, bool) {
	var fixed directionid.ID
	if target.Kind == w.ExternalTargetDirection {
		fixed = ids.StoredID(string(target.ID))
	} else if taskLead != "" {
		fixed = ids.Of(taskLead)
	} else {
		fixed = ids.StoredID(taskDirection)
	}
	if directionidadapt.Store(fixed).ID == "" {
		return "", false
	}
	return ids.Lead(fixed)
}

// KeyDirectionRecords re-keys direction records (keyed by lead conversation) by their stable id using ids.
// Records that cannot be mapped are omitted.
func KeyDirectionRecords(ids supervisionstore.Identities, records map[string]directionowner.Direction) map[string]directionowner.Direction {
	out := make(map[string]directionowner.Direction, len(records))
	for conversation, record := range records {
		key := directionidadapt.Store(ids.Of(conversation)).ID
		if key == "" {
			continue
		}
		// Only the conversation that currently leads the direction owns its brief: after a handover the old lead's
		// record resolves to the same fixed key and must not race the new lead's record in a map iteration.
		if lead, ok := ids.Lead(directionidadapt.Restore(directionidadapt.Record{ID: key})); ok && lead == conversation {
			out[key] = record
		}
	}
	return out
}

// RelayFrom is the durable relay message sender id: a to-do target sends from the to-do id (the relay notice
// contract), while a direction target sends from its current lead conversation.
func RelayFrom(target w.ExternalInboxTarget, session string) string {
	if target.Kind == w.ExternalTargetTodo {
		return string(target.ID)
	}
	return session
}

// ActivityConversation chooses the conversation that owns a routed item's activity entry: the to-do origin (or
// main for a leader reference), the original session for an already-tried direction delivery, otherwise the
// current direction lead with main as the fallback.
func ActivityConversation(target w.ExternalInboxTarget, todoOrigin string, leaderRef, tried bool, triedSession, main, lead string) string {
	if target.Kind == w.ExternalTargetTodo {
		todoMain := main
		if todoOrigin != "" && !leaderRef {
			todoMain = ""
		}
		return ExternalFeedConversation(target, todoOrigin, leaderRef, todoMain, "")
	}
	if tried && triedSession != "" {
		return triedSession
	}
	return ExternalFeedConversation(target, "", false, main, lead)
}
